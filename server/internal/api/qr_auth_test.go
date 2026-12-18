package api

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"

	"github.com/Sibuxiangx/loveace-go/core/transport"
)

// qrTestServer builds a server with a test-controlled clock and a router that
// mounts the QR endpoints plus /v1/me (Router() does not wire QR yet).
func qrTestServer(t *testing.T, tr *transport.MockTransport, tweak func(*Server)) (*Server, http.Handler, *time.Time) {
	t.Helper()
	srv, _ := newGroupTestServer(t, tr, "")
	srv.deps.Cfg.QRSignSeed = ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize))
	srv.deps.Cfg.QRSignKeyID = "v1"
	clock := time.Now().UTC()
	srv.now = func() time.Time { return clock }
	if tweak != nil {
		tweak(srv)
	}
	r := chi.NewRouter()
	api := humachi.New(r, huma.DefaultConfig("LoveACE test", "0.1.0"))
	srv.registerMe(api)
	srv.registerQRAuth(r)
	return srv, r, &clock
}

func qrCall(t *testing.T, h http.Handler, method, path string, body any) (int, map[string]any) {
	t.Helper()
	res, raw := doJSON(t, h, method, path, "", body)
	return res.StatusCode, asMap(t, raw)
}

func qrStart(t *testing.T, h http.Handler) map[string]any {
	t.Helper()
	code, out := qrCall(t, h, http.MethodPost, "/v1/auth/qr/sessions", map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("create session = %d %v", code, out)
	}
	for _, k := range []string{"session_id", "poll_secret", "challenge_id", "qr_uri"} {
		if s, _ := out[k].(string); s == "" {
			t.Fatalf("create response missing %s: %v", k, out)
		}
	}
	if out["expires_in"] != float64(180) || out["interval"] != float64(3) {
		t.Fatalf("create response pacing wrong: %v", out)
	}
	return out
}

func qrVerifyURI(t *testing.T, uri string, pub ed25519.PublicKey) map[string]string {
	t.Helper()
	u, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("parse qr_uri: %v", err)
	}
	if u.Scheme != "loveace" || u.Host != "auth" || u.Path != "/qr" {
		t.Fatalf("qr_uri shape = %s", uri)
	}
	q := u.Query()
	out := map[string]string{}
	for _, k := range []string{"v", "c", "k", "e", "kid", "s"} {
		out[k] = q.Get(k)
	}
	if out["v"] != "1" {
		t.Fatalf("qr_uri version = %q", out["v"])
	}
	msg := "loveace-qr-v1\n" + out["c"] + "\n" + out["k"] + "\n" + out["e"] + "\n" + out["kid"]
	sig, err := base64.RawURLEncoding.DecodeString(out["s"])
	if err != nil {
		t.Fatalf("decode signature: %v", err)
	}
	if !ed25519.Verify(pub, []byte(msg), sig) {
		t.Fatalf("qr_uri signature does not verify")
	}
	return out
}

func qrTransport(t *testing.T) *transport.MockTransport {
	t.Helper()
	modulus, exponent := rsaFixture(t)
	authBody := "<auth><TwfID>t1</TwfID><RSA_ENCRYPT_KEY>" + modulus +
		"</RSA_ENCRYPT_KEY><RSA_ENCRYPT_EXP>" + exponent +
		"</RSA_ENCRYPT_EXP><CSRF_RAND_CODE>c1</CSRF_RAND_CODE><RndImg>1</RndImg></auth>"
	casPage := `<html><form action="/cas/login" method="post">
		<input type="hidden" name="lt" value="LT-1"/>
		<input type="hidden" name="execution" value="E-1"/></form></html>`
	return transport.NewMockTransport().
		OnRequest(transport.Get, "/por/login_auth.csp", transport.NewResponse(200, []byte(authBody))).
		OnRequest(transport.Post, "/por/login_psw.csp", transport.NewResponse(200, []byte("<Result>1</Result>"))).
		OnRequest(transport.Get, "j_spring_cas_security_check?ticket=", transport.NewResponse(200, []byte("<html>jwc</html>"))).
		OnRequest(transport.Get, "cas/login?service=http%3a%2f%2fapi.dekt", transport.NewResponse(302, []byte("moved")).
			WithHeader("Location", "http://api-dekt-ac-acxk-net.vpn2.aufe.edu.cn:8118/User/Index/CoreLoginCallback?isCASGateway=true&register?ticket=ST-PROBE")).
		OnRequest(transport.Get, "cas/login", transport.NewResponse(200, []byte(casPage))).
		OnRequest(transport.Post, "cas/login", transport.NewResponse(302, []byte("moved")).
			WithHeader("Location", "http://jwcxk2-aufe-edu-cn.vpn2.aufe.edu.cn:8118/j_spring_cas_security_check?ticket=ST1"))
}

type qrEncOpts struct {
	account  string
	password string
	gateway  string
	ts       int64
	wrongAAD bool
}

func qrSealApprove(t *testing.T, challengeID, kB64 string, o qrEncOpts) map[string]any {
	t.Helper()
	serverPubBytes, err := base64.RawURLEncoding.DecodeString(kB64)
	if err != nil {
		t.Fatalf("decode server eph pub: %v", err)
	}
	serverPub, err := ecdh.X25519().NewPublicKey(serverPubBytes)
	if err != nil {
		t.Fatalf("server eph pub: %v", err)
	}
	clientPriv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	shared, err := clientPriv.ECDH(serverPub)
	if err != nil {
		t.Fatal(err)
	}
	key := hkdfSHA256(shared, []byte(challengeID), []byte("loveace-qr-cred-v1"), 32)
	plain, err := json.Marshal(map[string]any{
		"account":          o.account,
		"password":         o.password,
		"gateway_password": o.gateway,
		"ts":               o.ts,
		"nonce":            "n1",
	})
	if err != nil {
		t.Fatal(err)
	}
	iv := make([]byte, 12)
	if _, err := rand.Read(iv); err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	aad := "loveace-qr-v1:" + challengeID
	if o.wrongAAD {
		aad = "loveace-qr-v1:wrong"
	}
	ct := gcm.Seal(nil, iv, plain, []byte(aad))
	return map[string]any{
		"challenge_id":   challengeID,
		"client_eph_pub": base64.RawURLEncoding.EncodeToString(clientPriv.PublicKey().Bytes()),
		"iv":             base64.RawURLEncoding.EncodeToString(iv),
		"ciphertext":     base64.RawURLEncoding.EncodeToString(ct),
	}
}

func qrPoll(t *testing.T, h http.Handler, s map[string]any, secret string) (int, map[string]any) {
	t.Helper()
	if secret == "" {
		secret, _ = s["poll_secret"].(string)
	}
	return qrCall(t, h, http.MethodPost, "/v1/auth/qr/token", map[string]any{
		"session_id":  s["session_id"],
		"poll_secret": secret,
	})
}

func TestQRHappyPath(t *testing.T) {
	tr := successTransport(t)
	_, h, clock := qrTestServer(t, tr, nil)
	s := qrStart(t, h)

	// Public key endpoint matches the signing key and verifies the URI.
	code, pk := qrCall(t, h, http.MethodGet, "/v1/auth/qr/public-key", nil)
	if code != http.StatusOK || pk["kid"] != "v1" || pk["alg"] != "Ed25519" {
		t.Fatalf("public-key = %d %v", code, pk)
	}
	pubBytes, err := base64.RawURLEncoding.DecodeString(pk["public_key"].(string))
	if err != nil || len(pubBytes) != ed25519.PublicKeySize {
		t.Fatalf("public_key malformed: %v %v", err, pk)
	}
	q := qrVerifyURI(t, s["qr_uri"].(string), ed25519.PublicKey(pubBytes))
	if q["c"] != s["challenge_id"] {
		t.Fatalf("qr_uri challenge %q != %q", q["c"], s["challenge_id"])
	}

	// Pending poll answers authorization_pending.
	code, out := qrPoll(t, h, s, "")
	if code != http.StatusBadRequest || out["error"] != "authorization_pending" {
		t.Fatalf("pending poll = %d %v", code, out)
	}
	// Wrong poll secret is invalid_grant.
	code, out = qrPoll(t, h, s, "not-the-secret")
	if code != http.StatusBadRequest || out["error"] != "invalid_grant" {
		t.Fatalf("wrong secret poll = %d %v", code, out)
	}

	approveBody := qrSealApprove(t, q["c"], q["k"], qrEncOpts{
		account: "20000003", password: "Passw0rd!123", ts: clock.Unix(),
	})
	code, out = qrCall(t, h, http.MethodPost, "/v1/auth/qr/approve", approveBody)
	if code != http.StatusOK || out["status"] != "approved" || out["account_masked"] != "20***03" {
		t.Fatalf("approve = %d %v", code, out)
	}

	// Double approve is rejected.
	code, out = qrCall(t, h, http.MethodPost, "/v1/auth/qr/approve", approveBody)
	if code != http.StatusConflict || out["code"] != "qr.already_used" {
		t.Fatalf("double approve = %d %v", code, out)
	}

	// Poll the approved session for tokens.
	code, out = qrPoll(t, h, s, "")
	if code != http.StatusOK {
		t.Fatalf("poll = %d %v", code, out)
	}
	access, _ := out["access_token"].(string)
	if access == "" || out["refresh_token"] == "" || out["token_type"] != "Bearer" {
		t.Fatalf("token pair malformed: %v", out)
	}

	// The access token authenticates /v1/me.
	meRes, rawMe := doJSON(t, h, http.MethodGet, "/v1/me", access, nil)
	if meRes.StatusCode != http.StatusOK {
		t.Fatalf("me = %d %v", meRes.StatusCode, rawMe)
	}
	if asMap(t, rawMe)["account_masked"] != "20***03" {
		t.Fatalf("me body = %v", rawMe)
	}

	// Double consume is invalid_grant.
	code, out = qrPoll(t, h, s, "")
	if code != http.StatusBadRequest || out["error"] != "invalid_grant" {
		t.Fatalf("double consume = %d %v", code, out)
	}
}

func TestQRTamperedSignatureRejected(t *testing.T) {
	_, h, _ := qrTestServer(t, successTransport(t), nil)
	s := qrStart(t, h)
	uri := s["qr_uri"].(string)
	u, err := url.Parse(uri)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	pub := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize)).Public().(ed25519.PublicKey)
	verify := func(q url.Values) bool {
		msg := "loveace-qr-v1\n" + q.Get("c") + "\n" + q.Get("k") + "\n" + q.Get("e") + "\n" + q.Get("kid")
		sig, _ := base64.RawURLEncoding.DecodeString(q.Get("s"))
		return ed25519.Verify(pub, []byte(msg), sig)
	}
	if !verify(q) {
		t.Fatal("fresh qr_uri must verify")
	}
	// Flip the signature bytes.
	sig, _ := base64.RawURLEncoding.DecodeString(q.Get("s"))
	sig[0] ^= 0xff
	q.Set("s", base64.RawURLEncoding.EncodeToString(sig))
	if verify(q) {
		t.Fatal("tampered signature must not verify")
	}
	// Tamper the expiry parameter with the original signature.
	q = u.Query()
	e := q.Get("e")
	q.Set("e", e+"0")
	if verify(q) {
		t.Fatal("tampered expiry must not verify")
	}
}

func TestQRApproveRejections(t *testing.T) {
	_, h, clock := qrTestServer(t, successTransport(t), nil)

	// Wrong AAD fails decryption and resets the session so a valid attempt works.
	s := qrStart(t, h)
	challenge := s["challenge_id"].(string)
	q := qrVerifyURI(t, s["qr_uri"].(string), ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize)).Public().(ed25519.PublicKey))
	code, out := qrCall(t, h, http.MethodPost, "/v1/auth/qr/approve",
		qrSealApprove(t, challenge, q["k"], qrEncOpts{account: "20000003", password: "Passw0rd!123", ts: clock.Unix(), wrongAAD: true}))
	if code != http.StatusUnprocessableEntity || out["code"] != "qr.decrypt_failed" {
		t.Fatalf("wrong AAD = %d %v", code, out)
	}
	// Timestamp skew is rejected and resets.
	code, out = qrCall(t, h, http.MethodPost, "/v1/auth/qr/approve",
		qrSealApprove(t, challenge, q["k"], qrEncOpts{account: "20000003", password: "Passw0rd!123", ts: clock.Unix() - 301}))
	if code != http.StatusUnprocessableEntity || out["code"] != "qr.timestamp_skew" {
		t.Fatalf("skew = %d %v", code, out)
	}
	// Malformed client public key.
	bad := qrSealApprove(t, challenge, q["k"], qrEncOpts{account: "20000003", password: "Passw0rd!123", ts: clock.Unix()})
	bad["client_eph_pub"] = base64.RawURLEncoding.EncodeToString([]byte("short"))
	code, out = qrCall(t, h, http.MethodPost, "/v1/auth/qr/approve", bad)
	if code != http.StatusUnprocessableEntity || out["code"] != "qr.invalid_payload" {
		t.Fatalf("bad client pub = %d %v", code, out)
	}
	// The session is still pending and a valid payload approves.
	code, out = qrCall(t, h, http.MethodPost, "/v1/auth/qr/approve",
		qrSealApprove(t, challenge, q["k"], qrEncOpts{
			account: "20000003", password: "Passw0rd!123", ts: clock.Unix(),
		}))
	if code != http.StatusOK || out["status"] != "approved" {
		t.Fatalf("valid approve after rejections = %d %v", code, out)
	}

	// Expired session.
	s2 := qrStart(t, h)
	q2 := qrVerifyURI(t, s2["qr_uri"].(string), ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize)).Public().(ed25519.PublicKey))
	*clock = clock.Add(qrSessionTTL)
	code, out = qrCall(t, h, http.MethodPost, "/v1/auth/qr/approve",
		qrSealApprove(t, q2["c"], q2["k"], qrEncOpts{account: "20000003", password: "Passw0rd!123", ts: clock.Unix()}))
	if code != http.StatusGone || out["code"] != "qr.expired" {
		t.Fatalf("expired approve = %d %v", code, out)
	}
	code, out = qrPoll(t, h, s2, "")
	if code != http.StatusBadRequest || out["error"] != "expired_token" {
		t.Fatalf("expired poll = %d %v", code, out)
	}
}

func TestQRInvalidCredentialsAttempts(t *testing.T) {
	tr := invalidIdentityTransport(t)
	_, h, clock := qrTestServer(t, tr, nil)
	s := qrStart(t, h)
	q := qrVerifyURI(t, s["qr_uri"].(string), ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize)).Public().(ed25519.PublicKey))
	for i := 0; i < qrMaxAttempts; i++ {
		code, out := qrCall(t, h, http.MethodPost, "/v1/auth/qr/approve",
			qrSealApprove(t, q["c"], q["k"], qrEncOpts{
				account: "20000003", password: "WrongPass!123", ts: clock.Unix(),
			}))
		if code != http.StatusUnauthorized || out["code"] != "school.credentials_invalid" {
			t.Fatalf("attempt %d = %d %v", i, code, out)
		}
	}
	code, out := qrCall(t, h, http.MethodPost, "/v1/auth/qr/approve",
		qrSealApprove(t, q["c"], q["k"], qrEncOpts{
			account: "20000003", password: "WrongPass!123", ts: clock.Unix(),
		}))
	if code != http.StatusTooManyRequests || out["code"] != "qr.too_many_attempts" {
		t.Fatalf("after max attempts = %d %v", code, out)
	}
	if n := countRecorded(tr, "/por/login_psw.csp"); n != 1 {
		t.Fatalf("gateway credential submits = %d, want 1 (rejection cache)", n)
	}
}

func TestQRCaptchaChallengeFlow(t *testing.T) {
	tr := qrTransport(t)
	_, h, clock := qrTestServer(t, tr, nil)
	s := qrStart(t, h)
	q := qrVerifyURI(t, s["qr_uri"].(string), ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize)).Public().(ed25519.PublicKey))
	code, out := qrCall(t, h, http.MethodPost, "/v1/auth/qr/approve",
		qrSealApprove(t, q["c"], q["k"], qrEncOpts{account: "20000003", password: "Passw0rd!123", ts: clock.Unix()}))
	if code != http.StatusConflict || out["code"] != "school.captcha_required" {
		t.Fatalf("approve captcha = %d %v", code, out)
	}
	captchaID, _ := out["challenge_id"].(string)
	if captchaID == "" {
		t.Fatalf("captcha response missing challenge_id: %v", out)
	}

	// Unknown captcha challenge is rejected.
	code, out = qrCall(t, h, http.MethodPost, "/v1/auth/qr/challenges/not-issued/solution", map[string]any{
		"challenge_id": s["challenge_id"], "code": "ab12",
	})
	if code != http.StatusNotFound || out["code"] != "qr.challenge_unknown" {
		t.Fatalf("unknown captcha = %d %v", code, out)
	}

	code, out = qrCall(t, h, http.MethodPost, "/v1/auth/qr/challenges/"+captchaID+"/solution", map[string]any{
		"challenge_id": s["challenge_id"], "code": "ab12",
	})
	if code != http.StatusOK || out["status"] != "approved" || out["account_masked"] != "20***03" {
		t.Fatalf("solve = %d %v", code, out)
	}
	code, out = qrPoll(t, h, s, "")
	if code != http.StatusOK {
		t.Fatalf("poll after solve = %d %v", code, out)
	}
	if tok, _ := out["access_token"].(string); tok == "" {
		t.Fatalf("token missing after solve: %v", out)
	}
}

func TestQRReviewAccountSkipsSchool(t *testing.T) {
	tr := successTransport(t)
	srv, h, clock := qrTestServer(t, tr, func(srv *Server) {
		srv.deps.Cfg.ReviewAccount = "review"
		srv.deps.Cfg.ReviewPassword = "review-pass-123"
		srv.reviewer = newReviewAccount(srv.deps)
	})
	_ = srv
	s := qrStart(t, h)
	q := qrVerifyURI(t, s["qr_uri"].(string), ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize)).Public().(ed25519.PublicKey))
	code, out := qrCall(t, h, http.MethodPost, "/v1/auth/qr/approve",
		qrSealApprove(t, q["c"], q["k"], qrEncOpts{
			account: "review", password: "review-pass-123", ts: clock.Unix(),
		}))
	if code != http.StatusOK || out["status"] != "approved" {
		t.Fatalf("review approve = %d %v", code, out)
	}
	if masked, _ := out["account_masked"].(string); masked == "" || strings.Contains(masked, "review") {
		t.Fatalf("review account_masked = %v", out["account_masked"])
	}
	if n := len(tr.Recorded()); n != 0 {
		t.Fatalf("review approve touched the school: %d requests", n)
	}
	code, out = qrPoll(t, h, s, "")
	if code != http.StatusOK || out["access_token"] == "" {
		t.Fatalf("review poll = %d %v", code, out)
	}
}

func TestQRApproveSessionWithBearerToken(t *testing.T) {
	tr := qrTransport(t)
	srv, h, clock := qrTestServer(t, tr, func(srv *Server) {
		srv.deps.Cfg.ReviewAccount = "review"
		srv.deps.Cfg.ReviewPassword = "review-pass-123"
		srv.reviewer = newReviewAccount(srv.deps)
	})
	_ = clock
	// Create a logged-in user directly via auth/sessions? Simpler: create via store + token pair.
	ctx := t.Context()
	u, _, err := srv.deps.Store.GetOrCreateUser(ctx, srv.reviewer.hash)
	if err != nil {
		t.Fatalf("user: %v", err)
	}
	dev, err := srv.deps.Store.CreateDevice(ctx, u.ID, "小程序测试", "miniprogram")
	if err != nil {
		t.Fatalf("device: %v", err)
	}
	pair, err := srv.newTokenPair(ctx, u.ID, dev.ID, srv.now())
	if err != nil {
		t.Fatalf("tokens: %v", err)
	}

	// Unauthenticated request fails 401.
	s := qrStart(t, h)
	res, raw := doJSON(t, h, http.MethodPost, "/v1/auth/qr/approve-session", "", map[string]any{
		"qr_uri": s["qr_uri"],
	})
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth status = %d body=%v", res.StatusCode, raw)
	}

	// Tampered signature fails 422.
	badURI := strings.Replace(s["qr_uri"].(string), "&s=", "&s=AAAA", 1)
	res, raw = doJSON(t, h, http.MethodPost, "/v1/auth/qr/approve-session", pair.AccessToken, map[string]any{
		"qr_uri": badURI,
	})
	if res.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("tampered sig status = %d body=%v", res.StatusCode, raw)
	}

	// Valid qr_uri approves and lets the web client poll tokens.
	res, raw = doJSON(t, h, http.MethodPost, "/v1/auth/qr/approve-session", pair.AccessToken, map[string]any{
		"qr_uri": s["qr_uri"],
	})
	out := asMap(t, raw)
	if res.StatusCode != http.StatusOK || out["status"] != "approved" {
		t.Fatalf("approve-session = %d %v", res.StatusCode, out)
	}

	// Reusing the same QR returns 409 already_used.
	res, raw = doJSON(t, h, http.MethodPost, "/v1/auth/qr/approve-session", pair.AccessToken, map[string]any{
		"qr_uri": s["qr_uri"],
	})
	if res.StatusCode != http.StatusConflict {
		t.Fatalf("reuse status = %d body=%v", res.StatusCode, raw)
	}

	// Web client polls and receives a valid token pair.
	code, polled := qrPoll(t, h, s, "")
	if code != http.StatusOK || polled["access_token"] == "" {
		t.Fatalf("poll after approve-session = %d %v", code, polled)
	}

	// Expired QR returns 410.
	s2 := qrStart(t, h)
	*clock = clock.Add(4 * time.Minute)
	res, raw = doJSON(t, h, http.MethodPost, "/v1/auth/qr/approve-session", pair.AccessToken, map[string]any{
		"challenge_id": s2["challenge_id"],
	})
	if res.StatusCode != http.StatusGone {
		t.Fatalf("expired status = %d body=%v", res.StatusCode, raw)
	}
}
