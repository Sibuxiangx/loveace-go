package api

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Sibuxiangx/loveace-go/server/internal/gate"
	"github.com/Sibuxiangx/loveace-go/server/internal/store"
	"github.com/Sibuxiangx/loveace-go/server/internal/vault"
)

// Cross-device QR encrypted OAuth-style login.
//
// The desktop/web client creates a QR session and shows a signed QR URI
// carrying an ephemeral X25519 public key. The mobile app verifies the
// Ed25519 signature, encrypts the school credentials to the ephemeral key
// (HKDF-SHA256 + AES-256-GCM, AAD binds the challenge id) and approves the
// session. The polling client then redeems the session for device tokens.
const (
	qrSessionTTL    = 3 * time.Minute
	qrPollInterval  = 3 // seconds between polls
	qrMaxAttempts   = 5 // failed credential attempts per session
	qrSkewTolerance = 5 * time.Minute

	qrDefaultClientName = "彩带小工具 | 智能排课"
	qrDefaultPlatform   = "web"
)

// registerQRAuth wires the QR login endpoints. The router is the chi router
// directly (not huma) so these handlers control their own JSON shapes, as the
// device grant endpoints do.
func (s *Server) registerQRAuth(r chi.Router) {
	r.Post("/v1/auth/qr/sessions", s.qrCreateSession)
	r.Post("/v1/auth/qr/token", s.qrPollToken)
	r.Post("/v1/auth/qr/approve", s.qrApprove)
	r.Post("/v1/auth/qr/approve-session", s.qrApproveSession)
	r.Post("/v1/auth/qr/challenges/{id}/solution", s.qrSolveChallenge)
	r.Get("/v1/auth/qr/public-key", s.qrPublicKey)
}

// isQRLoginRatePath reports whether a POST spends the per-IP login budget.
func isQRLoginRatePath(p string) bool {
	switch p {
	case "/v1/auth/qr/sessions", "/v1/auth/qr/approve":
		return true
	}
	return strings.HasPrefix(p, "/v1/auth/qr/challenges/") && strings.HasSuffix(p, "/solution")
}

type qrCreateBody struct {
	ClientName string `json:"client_name"`
	Platform   string `json:"platform"`
}

// qrCreateSession creates a pending QR login session and returns the signed
// QR URI the desktop client displays.
func (s *Server) qrCreateSession(w http.ResponseWriter, r *http.Request) {
	var in qrCreateBody
	if err := decodeDeviceBody(r, &in); err != nil && !errors.Is(err, io.EOF) {
		writeDeviceErr(w, newProblem(http.StatusUnprocessableEntity, "invalid_argument", "请求格式无效"))
		return
	}
	clientName := strings.TrimSpace(in.ClientName)
	if clientName == "" {
		clientName = qrDefaultClientName
	}
	platform := strings.TrimSpace(in.Platform)
	if platform == "" {
		platform = qrDefaultPlatform
	}
	if len([]rune(clientName)) > 64 || len([]rune(platform)) > 32 {
		writeDeviceErr(w, newProblem(http.StatusUnprocessableEntity, "invalid_argument", "客户端信息过长"))
		return
	}
	if len(s.deps.Cfg.QRSignSeed) != ed25519.PrivateKeySize {
		writeDeviceErr(w, newProblem(http.StatusInternalServerError, "internal", "服务器内部错误"))
		return
	}

	sessionID := store.NewID()
	challengeBytes := make([]byte, 16)
	if _, err := rand.Read(challengeBytes); err != nil {
		writeDeviceErr(w, err)
		return
	}
	challengeID := hex.EncodeToString(challengeBytes)
	pollSecret, err := randomToken(32)
	if err != nil {
		writeDeviceErr(w, err)
		return
	}
	ephPriv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		writeDeviceErr(w, err)
		return
	}
	sealed, err := s.deps.Vault.Encrypt("qr-eph:"+sessionID, ephPriv.Bytes())
	if err != nil {
		writeDeviceErr(w, err)
		return
	}

	now := s.now()
	expiresAt := now.Add(qrSessionTTL)
	ctx := r.Context()
	g := store.QRAuthSession{
		ID:              sessionID,
		ChallengeIDHash: qrChallengeHash(s.deps.Pepper, challengeID),
		PollSecretHash:  sha256Hex(pollSecret),
		ClientName:      clientName,
		Platform:        platform,
		SealedEphPriv:   sealed,
		Status:          store.QRSessionPending,
		ExpiresAt:       expiresAt,
		CreatedAt:       now,
	}
	if err := s.deps.Store.CreateQRAuthSession(ctx, g); err != nil {
		writeDeviceErr(w, mapErr(err))
		return
	}
	_ = s.deps.Store.PurgeQRAuthSessions(ctx, now.Add(-time.Hour))

	kid := s.deps.Cfg.QRSignKeyID
	if kid == "" {
		kid = "v1"
	}
	kB64 := base64.RawURLEncoding.EncodeToString(ephPriv.PublicKey().Bytes())
	exp := strconv.FormatInt(expiresAt.Unix(), 10)
	msg := "loveace-qr-v1\n" + challengeID + "\n" + kB64 + "\n" + exp + "\n" + kid
	sig := ed25519.Sign(s.deps.Cfg.QRSignSeed, []byte(msg))
	sB64 := base64.RawURLEncoding.EncodeToString(sig)
	qrURI := "loveace://auth/qr?v=1&c=" + challengeID + "&k=" + kB64 + "&e=" + exp + "&kid=" + kid + "&s=" + sB64

	writeDeviceJSON(w, http.StatusOK, map[string]any{
		"session_id":   sessionID,
		"poll_secret":  pollSecret,
		"challenge_id": challengeID,
		"qr_uri":       qrURI,
		"expires_in":   int(qrSessionTTL / time.Second),
		"interval":     qrPollInterval,
	})
}

// qrPublicKey publishes the signing public key for diagnostics and tests.
func (s *Server) qrPublicKey(w http.ResponseWriter, _ *http.Request) {
	if len(s.deps.Cfg.QRSignSeed) != ed25519.PrivateKeySize {
		writeDeviceErr(w, newProblem(http.StatusInternalServerError, "internal", "服务器内部错误"))
		return
	}
	kid := s.deps.Cfg.QRSignKeyID
	if kid == "" {
		kid = "v1"
	}
	pub := s.deps.Cfg.QRSignSeed.Public().(ed25519.PublicKey)
	writeDeviceJSON(w, http.StatusOK, map[string]string{
		"kid":        kid,
		"alg":        "Ed25519",
		"public_key": base64.RawURLEncoding.EncodeToString(pub),
	})
}

type qrApproveBody struct {
	ChallengeID  string `json:"challenge_id"`
	ClientEphPub string `json:"client_eph_pub"`
	IV           string `json:"iv"`
	Ciphertext   string `json:"ciphertext"`
}

type qrCredPayload struct {
	Account         string `json:"account"`
	Password        string `json:"password"`
	GatewayPassword string `json:"gateway_password"`
	Ts              int64  `json:"ts"`
	Nonce           string `json:"nonce"`
}

// qrApprove decrypts the client's credential envelope and verifies the login
// against the school (or the review account). On a CAPTCHA it returns the
// school problem with challenge_id; the client finishes with qrSolveChallenge.
func (s *Server) qrApprove(w http.ResponseWriter, r *http.Request) {
	var in qrApproveBody
	if err := decodeDeviceBody(r, &in); err != nil {
		writeDeviceErr(w, newProblem(http.StatusUnprocessableEntity, "invalid_argument", "请求格式无效"))
		return
	}
	ctx := r.Context()
	g, err := s.deps.Store.GetQRAuthSessionByChallengeHash(ctx, qrChallengeHash(s.deps.Pepper, in.ChallengeID))
	if errors.Is(err, store.ErrNotFound) {
		writeDeviceErr(w, newProblem(http.StatusNotFound, "qr.not_found", "二维码已失效，请重新生成"))
		return
	}
	if err != nil {
		writeDeviceErr(w, mapErr(err))
		return
	}
	now := s.now()
	switch {
	case !now.Before(g.ExpiresAt):
		writeDeviceErr(w, newProblem(http.StatusGone, "qr.expired", "二维码已过期，请重新生成"))
		return
	case g.Attempts >= qrMaxAttempts:
		writeDeviceErr(w, newProblem(http.StatusTooManyRequests, "qr.too_many_attempts", "尝试次数过多，请重新生成二维码"))
		return
	case g.Status != store.QRSessionPending:
		writeDeviceErr(w, newProblem(http.StatusConflict, "qr.already_used", "该二维码已被使用"))
		return
	}
	claimed, err := s.deps.Store.ClaimQRAuthSessionForVerify(ctx, g.ID)
	if err != nil {
		writeDeviceErr(w, mapErr(err))
		return
	}
	if !claimed {
		writeDeviceErr(w, newProblem(http.StatusConflict, "qr.already_used", "该二维码已被使用"))
		return
	}
	reset := func() {
		_ = s.deps.Store.ResetQRAuthSessionPending(ctx, g.ID)
	}

	ephPrivBytes, err := s.deps.Vault.Decrypt("qr-eph:"+g.ID, g.SealedEphPriv)
	if err != nil {
		reset()
		writeDeviceErr(w, newProblem(http.StatusConflict, "qr.invalid_state", "二维码状态无效，请重新生成"))
		return
	}
	clientPubBytes, err := base64.RawURLEncoding.DecodeString(in.ClientEphPub)
	if err != nil || len(clientPubBytes) != 32 {
		reset()
		writeDeviceErr(w, newProblem(http.StatusUnprocessableEntity, "qr.invalid_payload", "加密参数无效"))
		return
	}
	ephPriv, err := ecdh.X25519().NewPrivateKey(ephPrivBytes)
	if err != nil {
		reset()
		writeDeviceErr(w, newProblem(http.StatusUnprocessableEntity, "qr.invalid_payload", "加密参数无效"))
		return
	}
	clientPub, err := ecdh.X25519().NewPublicKey(clientPubBytes)
	if err != nil {
		reset()
		writeDeviceErr(w, newProblem(http.StatusUnprocessableEntity, "qr.invalid_payload", "加密参数无效"))
		return
	}
	shared, err := ephPriv.ECDH(clientPub)
	if err != nil {
		reset()
		writeDeviceErr(w, newProblem(http.StatusUnprocessableEntity, "qr.invalid_payload", "加密参数无效"))
		return
	}
	key := hkdfSHA256(shared, []byte(in.ChallengeID), []byte("loveace-qr-cred-v1"), 32)
	iv, err := base64.RawURLEncoding.DecodeString(in.IV)
	if err != nil || len(iv) != 12 {
		reset()
		writeDeviceErr(w, newProblem(http.StatusUnprocessableEntity, "qr.invalid_payload", "加密参数无效"))
		return
	}
	ct, err := base64.RawURLEncoding.DecodeString(in.Ciphertext)
	if err != nil {
		reset()
		writeDeviceErr(w, newProblem(http.StatusUnprocessableEntity, "qr.invalid_payload", "加密参数无效"))
		return
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		reset()
		writeDeviceErr(w, newProblem(http.StatusUnprocessableEntity, "qr.invalid_payload", "加密参数无效"))
		return
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		reset()
		writeDeviceErr(w, newProblem(http.StatusUnprocessableEntity, "qr.invalid_payload", "加密参数无效"))
		return
	}
	plain, err := gcm.Open(nil, iv, ct, []byte("loveace-qr-v1:"+in.ChallengeID))
	if err != nil {
		reset()
		writeDeviceErr(w, newProblem(http.StatusUnprocessableEntity, "qr.decrypt_failed", "无法解密登录信息"))
		return
	}
	var payload qrCredPayload
	if err := json.Unmarshal(plain, &payload); err != nil {
		reset()
		writeDeviceErr(w, newProblem(http.StatusUnprocessableEntity, "qr.invalid_payload", "登录信息格式无效"))
		return
	}
	skew := int64(qrSkewTolerance / time.Second)
	if payload.Ts != 0 && (now.Unix()-payload.Ts > skew || payload.Ts-now.Unix() > skew) {
		reset()
		writeDeviceErr(w, newProblem(http.StatusUnprocessableEntity, "qr.timestamp_skew", "二维码请求时间戳超出允许范围"))
		return
	}

	account := trimAccount(payload.Account)
	if s.reviewer.matches(account) {
		if !s.reviewer.checkPassword(payload.Password) {
			_, _ = s.deps.Store.IncrementQRAuthAttempts(ctx, g.ID)
			reset()
			writeDeviceErr(w, newProblem(http.StatusUnauthorized, "school.credentials_invalid", "账号或密码错误"))
			return
		}
		u, _, err := s.deps.Store.GetOrCreateUser(ctx, s.reviewer.hash)
		if err != nil {
			reset()
			writeDeviceErr(w, mapErr(err))
			return
		}
		if err := s.deps.Store.SetCredentialState(ctx, u.ID, store.CredValid); err != nil {
			reset()
			writeDeviceErr(w, mapErr(err))
			return
		}
		if !s.approveQRSession(ctx, w, g.ID, u.ID, account) {
			return
		}
		return
	}

	v, err := s.verifyLogin(ctx, payload.Account, payload.Password, payload.GatewayPassword, g.ClientName, g.Platform)
	if err != nil {
		var p *Problem
		if errors.As(err, &p) {
			if p.ChallengeID != "" {
				reset()
				s.deviceChallenges.put(p.ChallengeID, g.ID)
				writeDeviceErr(w, err)
				return
			}
			if p.Code == "school.credentials_invalid" {
				_, _ = s.deps.Store.IncrementQRAuthAttempts(ctx, g.ID)
			}
		}
		reset()
		writeDeviceErr(w, err)
		return
	}
	if v.sess != nil {
		if err := s.storeCredentials(ctx, v.userID, v.account, v.password, v.gwPass, v.fp); err != nil {
			reset()
			writeDeviceErr(w, err)
			return
		}
	}
	s.approveQRSession(ctx, w, g.ID, v.userID, v.account)
}

// approveQRSession binds a verified identity to the QR session and answers
// the approving device.
func (s *Server) approveQRSession(ctx context.Context, w http.ResponseWriter, id, userID, account string) bool {
	return s.approveQRSessionMasked(ctx, w, id, userID, gate.MaskedAccount(account))
}

func (s *Server) approveQRSessionMasked(ctx context.Context, w http.ResponseWriter, id, userID, accountMasked string) bool {
	now := s.now()
	ok, err := s.deps.Store.ApproveQRAuthSession(ctx, id, userID, now)
	if err != nil {
		writeDeviceErr(w, mapErr(err))
		return false
	}
	if !ok {
		writeDeviceErr(w, newProblem(http.StatusConflict, "qr.already_used", "该二维码已被使用"))
		return false
	}
	_ = s.deps.Store.AppendAudit(ctx, store.AuditEvent{
		At: now, UserID: userID, Event: "qr.approved",
	})
	writeDeviceJSON(w, http.StatusOK, map[string]any{
		"status":         "approved",
		"account_masked": accountMasked,
	})
	return true
}

type qrApproveSessionBody struct {
	ChallengeID string `json:"challenge_id"`
	QRURI       string `json:"qr_uri"`
	EphPub      string `json:"eph_pub"`
	Exp         string `json:"exp"`
	Kid         string `json:"kid"`
	Sig         string `json:"sig"`
}

// qrApproveSession approves a pending QR login session using the caller's
// existing authenticated Bearer session (used by clients such as the WeChat
// mini program that do not store plaintext school passwords).
func (s *Server) qrApproveSession(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	claims, err := s.authenticate(ctx, r.Header.Get("Authorization"))
	if err != nil {
		writeDeviceErr(w, err)
		return
	}
	var in qrApproveSessionBody
	if err := decodeDeviceBody(r, &in); err != nil {
		writeDeviceErr(w, newProblem(http.StatusUnprocessableEntity, "invalid_argument", "请求格式无效"))
		return
	}

	challengeID := strings.TrimSpace(in.ChallengeID)
	ephPub := strings.TrimSpace(in.EphPub)
	expStr := strings.TrimSpace(in.Exp)
	kid := strings.TrimSpace(in.Kid)
	sigB64 := strings.TrimSpace(in.Sig)

	if uri := strings.TrimSpace(in.QRURI); uri != "" {
		u, perr := url.Parse(uri)
		if perr != nil || u.Scheme != "loveace" || u.Host != "auth" || u.Path != "/qr" {
			writeDeviceErr(w, newProblem(http.StatusUnprocessableEntity, "qr.invalid_payload", "二维码内容无效"))
			return
		}
		q := u.Query()
		if q.Get("v") != "1" {
			writeDeviceErr(w, newProblem(http.StatusUnprocessableEntity, "qr.invalid_payload", "二维码版本不受支持"))
			return
		}
		uc := strings.TrimSpace(q.Get("c"))
		if challengeID != "" && uc != "" && challengeID != uc {
			writeDeviceErr(w, newProblem(http.StatusUnprocessableEntity, "qr.invalid_payload", "二维码参数不匹配"))
			return
		}
		if challengeID == "" {
			challengeID = uc
		}
		if ephPub == "" {
			ephPub = strings.TrimSpace(q.Get("k"))
		}
		if expStr == "" {
			expStr = strings.TrimSpace(q.Get("e"))
		}
		if kid == "" {
			kid = strings.TrimSpace(q.Get("kid"))
		}
		if sigB64 == "" {
			sigB64 = strings.TrimSpace(q.Get("s"))
		}
	}

	if challengeID == "" {
		writeDeviceErr(w, newProblem(http.StatusUnprocessableEntity, "qr.invalid_payload", "缺少二维码会话标识"))
		return
	}

	now := s.now()
	// When signature fields are supplied, verify against the server's own Ed25519 key.
	if sigB64 != "" || ephPub != "" || expStr != "" || kid != "" {
		if len(s.deps.Cfg.QRSignSeed) != ed25519.PrivateKeySize {
			writeDeviceErr(w, newProblem(http.StatusInternalServerError, "internal", "服务器内部错误"))
			return
		}
		if sigB64 == "" || ephPub == "" || expStr == "" || kid == "" {
			writeDeviceErr(w, newProblem(http.StatusUnprocessableEntity, "qr.invalid_payload", "二维码签名参数不完整"))
			return
		}
		serverKid := s.deps.Cfg.QRSignKeyID
		if serverKid == "" {
			serverKid = "v1"
		}
		if kid != serverKid {
			writeDeviceErr(w, newProblem(http.StatusUnprocessableEntity, "qr.invalid_signature", "二维码签名无效"))
			return
		}
		expUnix, perr := strconv.ParseInt(expStr, 10, 64)
		if perr != nil {
			writeDeviceErr(w, newProblem(http.StatusUnprocessableEntity, "qr.invalid_payload", "二维码过期时间无效"))
			return
		}
		if now.Unix() > expUnix {
			writeDeviceErr(w, newProblem(http.StatusGone, "qr.expired", "二维码已过期，请重新生成"))
			return
		}
		sig, derr := base64.RawURLEncoding.DecodeString(sigB64)
		if derr != nil || len(sig) != ed25519.SignatureSize {
			writeDeviceErr(w, newProblem(http.StatusUnprocessableEntity, "qr.invalid_signature", "二维码签名无效"))
			return
		}
		msg := "loveace-qr-v1\n" + challengeID + "\n" + ephPub + "\n" + expStr + "\n" + kid
		pub := s.deps.Cfg.QRSignSeed.Public().(ed25519.PublicKey)
		if !ed25519.Verify(pub, []byte(msg), sig) {
			writeDeviceErr(w, newProblem(http.StatusUnprocessableEntity, "qr.invalid_signature", "二维码签名无效"))
			return
		}
	}

	g, err := s.deps.Store.GetQRAuthSessionByChallengeHash(ctx, qrChallengeHash(s.deps.Pepper, challengeID))
	if errors.Is(err, store.ErrNotFound) {
		writeDeviceErr(w, newProblem(http.StatusNotFound, "qr.not_found", "二维码已失效，请重新生成"))
		return
	}
	if err != nil {
		writeDeviceErr(w, mapErr(err))
		return
	}
	switch {
	case !now.Before(g.ExpiresAt):
		writeDeviceErr(w, newProblem(http.StatusGone, "qr.expired", "二维码已过期，请重新生成"))
		return
	case g.Status != store.QRSessionPending:
		writeDeviceErr(w, newProblem(http.StatusConflict, "qr.already_used", "该二维码已被使用"))
		return
	}
	claimed, err := s.deps.Store.ClaimQRAuthSessionForVerify(ctx, g.ID)
	if err != nil {
		writeDeviceErr(w, mapErr(err))
		return
	}
	if !claimed {
		writeDeviceErr(w, newProblem(http.StatusConflict, "qr.already_used", "该二维码已被使用"))
		return
	}
	masked := s.maskedAccount(ctx, claims.UserID)
	if !s.approveQRSessionMasked(ctx, w, g.ID, claims.UserID, masked) {
		_ = s.deps.Store.ResetQRAuthSessionPending(ctx, g.ID)
	}
}

type qrSolveBody struct {
	ChallengeID string `json:"challenge_id"`
	Code        string `json:"code"`
}

// qrSolveChallenge completes a CAPTCHA raised by qrApprove and approves the
// QR session that asked for it. The path {id} is the school CAPTCHA challenge
// id; body.challenge_id is the QR login challenge id.
func (s *Server) qrSolveChallenge(w http.ResponseWriter, r *http.Request) {
	challengeID := chi.URLParam(r, "id")
	var in qrSolveBody
	if err := decodeDeviceBody(r, &in); err != nil || strings.TrimSpace(in.Code) == "" {
		writeDeviceErr(w, newProblem(http.StatusUnprocessableEntity, "invalid_argument", "验证码不能为空"))
		return
	}
	ctx := r.Context()
	now := s.now()
	g, err := s.deps.Store.GetQRAuthSessionByChallengeHash(ctx, qrChallengeHash(s.deps.Pepper, in.ChallengeID))
	if errors.Is(err, store.ErrNotFound) {
		writeDeviceErr(w, newProblem(http.StatusNotFound, "qr.not_found", "二维码已失效，请重新生成"))
		return
	}
	if err != nil {
		writeDeviceErr(w, mapErr(err))
		return
	}
	switch {
	case !now.Before(g.ExpiresAt):
		writeDeviceErr(w, newProblem(http.StatusGone, "qr.expired", "二维码已过期，请重新生成"))
		return
	case g.Attempts >= qrMaxAttempts:
		writeDeviceErr(w, newProblem(http.StatusTooManyRequests, "qr.too_many_attempts", "尝试次数过多，请重新生成二维码"))
		return
	case g.Status != store.QRSessionPending:
		writeDeviceErr(w, newProblem(http.StatusConflict, "qr.already_used", "该二维码已被使用"))
		return
	}
	if owner, ok := s.deviceChallenges.grantFor(challengeID); !ok || owner != g.ID {
		writeDeviceErr(w, newProblem(http.StatusNotFound, "qr.challenge_unknown", "验证码已过期，请重新取图"))
		return
	}
	params, err := s.deps.School.ChallengeParams(challengeID)
	if err != nil {
		writeDeviceErr(w, mapErr(err))
		return
	}
	if _, err := s.deps.School.SolveChallenge(ctx, challengeID, in.Code); err != nil {
		writeDeviceErr(w, mapErr(err))
		return
	}
	s.deviceChallenges.forget(challengeID)
	fp := vault.Fingerprint(s.deps.Pepper, params.Account, params.Password)
	if err := s.storeCredentials(ctx, params.UserID, params.Account, params.Password, params.GwPass, fp); err != nil {
		writeDeviceErr(w, err)
		return
	}
	s.approveQRSession(ctx, w, g.ID, params.UserID, params.Account)
}

type qrPollBody struct {
	SessionID  string `json:"session_id"`
	PollSecret string `json:"poll_secret"`
}

// qrPollToken exchanges an approved QR session for a device token pair.
// Pending sessions answer the RFC 8628 authorization_pending error shape.
func (s *Server) qrPollToken(w http.ResponseWriter, r *http.Request) {
	var in qrPollBody
	if err := decodeDeviceBody(r, &in); err != nil {
		deviceOAuthError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	ctx := r.Context()
	g, err := s.deps.Store.GetQRAuthSessionByID(ctx, in.SessionID)
	if errors.Is(err, store.ErrNotFound) {
		deviceOAuthError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	if err != nil {
		deviceOAuthError(w, http.StatusInternalServerError, "server_error")
		return
	}
	if subtle.ConstantTimeCompare([]byte(sha256Hex(in.PollSecret)), []byte(g.PollSecretHash)) != 1 {
		deviceOAuthError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	now := s.now()
	if !now.Before(g.ExpiresAt) {
		deviceOAuthError(w, http.StatusBadRequest, "expired_token")
		return
	}
	if g.Status == store.QRSessionConsumed {
		deviceOAuthError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	if g.Status != store.QRSessionApproved {
		deviceOAuthError(w, http.StatusBadRequest, "authorization_pending")
		return
	}
	consumed, err := s.deps.Store.ConsumeQRAuthSession(ctx, g.ID)
	if err != nil || !consumed {
		deviceOAuthError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	if s.reviewed(ctx, g.UserID) {
		// The review account has no school session to attach.
		device, derr := s.deps.Store.CreateDevice(ctx, g.UserID, g.ClientName, g.Platform)
		if derr != nil {
			deviceOAuthError(w, http.StatusInternalServerError, "server_error")
			return
		}
		pair, terr := s.newTokenPair(ctx, g.UserID, device.ID, now)
		if terr != nil {
			deviceOAuthError(w, http.StatusInternalServerError, "server_error")
			return
		}
		pair.User = s.userView(ctx, g.UserID)
		if s.reviewer != nil {
			pair.User.AccountMasked = gate.MaskedAccount(s.reviewer.id)
		}
		_ = s.deps.Store.AppendAudit(ctx, store.AuditEvent{
			At: now, UserID: g.UserID, DeviceID: device.ID, Event: "login.qr_review",
		})
		writeDeviceJSON(w, http.StatusOK, pair)
		return
	}
	pair, err := s.issueDeviceTokens(ctx, g.UserID, g.ClientName, g.Platform, now)
	if err != nil {
		deviceOAuthError(w, http.StatusBadRequest, "expired_token")
		return
	}
	writeDeviceJSON(w, http.StatusOK, pair)
}

func qrChallengeHash(pepper []byte, challengeID string) string {
	mac := hmac.New(sha256.New, pepper)
	mac.Write([]byte("qr-chal:" + challengeID))
	return hex.EncodeToString(mac.Sum(nil))
}

// hkdfSHA256 implements RFC 5869 HKDF with SHA-256.
func hkdfSHA256(secret, salt, info []byte, n int) []byte {
	if len(salt) == 0 {
		salt = make([]byte, sha256.Size)
	}
	extract := hmac.New(sha256.New, salt)
	extract.Write(secret)
	prk := extract.Sum(nil)
	var out, t []byte
	for i := byte(1); len(out) < n; i++ {
		m := hmac.New(sha256.New, prk)
		m.Write(t)
		m.Write(info)
		m.Write([]byte{i})
		t = m.Sum(nil)
		out = append(out, t...)
	}
	return out[:n]
}
