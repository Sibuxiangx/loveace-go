// Package analytics sends optional, asynchronous server-side telemetry events
// for miniprogram and web sessions to the self-hosted analytics-server over the
// internal network. Everything is best-effort and non-blocking: a slow or down
// analytics endpoint never impacts login or business requests.
package analytics

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultQueueSize = 512
	defaultTimeout   = 3 * time.Second
	defaultAppVer    = "go-backend"
)

// AllowedPlatform reports whether platform should be forwarded to analytics-server.
// Only miniprogram and web are reported from the Go backend.
func AllowedPlatform(platform string) bool {
	p := strings.TrimSpace(strings.ToLower(platform))
	return p == "miniprogram" || p == "web"
}

// StudentHash computes the exact same cross-platform pseudonymous identifier
// used by the Android/iOS/Desktop clients: lowercase hex MD5(account + salt).
func StudentHash(account, salt string) string {
	acct := strings.TrimSpace(account)
	if acct == "" || salt == "" {
		return ""
	}
	sum := md5.Sum([]byte(acct + salt))
	return hex.EncodeToString(sum[:])
}

// GradePrefix extracts a 4-digit enrollment year prefix from an account number.
func GradePrefix(account string) string {
	acct := strings.TrimSpace(account)
	if len(acct) < 4 {
		return ""
	}
	p := acct[:4]
	for i := 0; i < 4; i++ {
		if p[i] < '0' || p[i] > '9' {
			return ""
		}
	}
	return p
}

// Event describes one backend-observed session event.
type Event struct {
	DeviceID   string
	Platform   string
	AppVersion string
	Account    string
	Name       string
	At         time.Time
	Reason     string
}

type Config struct {
	URL           string
	APIKey        string
	SigningSecret string
	HashSalt      string
}

type Reporter struct {
	endpoint      string
	apiKey        string
	signingSecret string
	hashSalt      string
	client        *http.Client
	ch            chan Event
	wg            sync.WaitGroup
	once          sync.Once
	closed        chan struct{}
}

// New returns nil when analytics reporting is not configured.
func New(cfg Config) *Reporter {
	base := strings.TrimRight(strings.TrimSpace(cfg.URL), "/")
	if base == "" || cfg.APIKey == "" || cfg.SigningSecret == "" {
		return nil
	}
	r := &Reporter{
		endpoint:      base + "/v1/events",
		apiKey:        cfg.APIKey,
		signingSecret: cfg.SigningSecret,
		hashSalt:      cfg.HashSalt,
		client:        &http.Client{Timeout: defaultTimeout},
		ch:            make(chan Event, defaultQueueSize),
		closed:        make(chan struct{}),
	}
	r.wg.Add(1)
	go r.loop()
	return r
}

// Emit enqueues an event without blocking. Safe to call on a nil Reporter.
func (r *Reporter) Emit(ev Event) {
	if r == nil || !AllowedPlatform(ev.Platform) || ev.DeviceID == "" || ev.Name == "" {
		return
	}
	select {
	case <-r.closed:
		return
	default:
	}
	select {
	case r.ch <- ev:
	default:
		// Drop silently when backpressured; telemetry must never stall traffic.
	}
}

// Close stops accepting new events and waits briefly for queued events to flush.
func (r *Reporter) Close() {
	if r == nil {
		return
	}
	r.once.Do(func() {
		close(r.closed)
		close(r.ch)
	})
	done := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
}

func (r *Reporter) loop() {
	defer r.wg.Done()
	for ev := range r.ch {
		if err := r.send(ev); err != nil {
			log.Printf("loveaced: analytics send %s (%s) failed: %v", ev.Name, ev.Platform, err)
		}
	}
}

type wireEvent struct {
	Name       string            `json:"name"`
	Time       string            `json:"time"`
	Properties map[string]string `json:"properties,omitempty"`
}

type wirePayload struct {
	ClientID    string      `json:"client_id"`
	Platform    string      `json:"platform"`
	AppVersion  string      `json:"app_version"`
	GradePrefix *string     `json:"grade_prefix,omitempty"`
	StudentHash *string     `json:"student_hash,omitempty"`
	Events      []wireEvent `json:"events"`
}

func (r *Reporter) send(ev Event) error {
	at := ev.At
	if at.IsZero() {
		at = time.Now().UTC()
	}
	appVer := strings.TrimSpace(ev.AppVersion)
	if appVer == "" {
		appVer = defaultAppVer
	}
	payload := wirePayload{
		ClientID:   "go-dev:" + ev.DeviceID,
		Platform:   strings.TrimSpace(strings.ToLower(ev.Platform)),
		AppVersion: appVer,
		Events: []wireEvent{{
			Name: ev.Name,
			Time: at.UTC().Format(time.RFC3339),
		}},
	}
	if ev.Reason != "" {
		payload.Events[0].Properties = map[string]string{"reason": ev.Reason}
	}
	if ev.Account != "" && r.hashSalt != "" {
		if sh := StudentHash(ev.Account, r.hashSalt); sh != "" {
			payload.StudentHash = &sh
		}
		if ev.Name == "login_success" {
			if gp := GradePrefix(ev.Account); gp != "" {
				payload.GradePrefix = &gp
			}
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	nonceBytes := make([]byte, 16)
	_, _ = rand.Read(nonceBytes)
	nonce := hex.EncodeToString(nonceBytes)
	bodySum := sha256.Sum256(body)
	mac := hmac.New(sha256.New, []byte(r.signingSecret))
	_, _ = mac.Write([]byte(ts + "." + nonce + "." + hex.EncodeToString(bodySum[:])))
	sig := hex.EncodeToString(mac.Sum(nil))

	ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+r.apiKey)
	req.Header.Set("X-LoveACE-Timestamp", ts)
	req.Header.Set("X-LoveACE-Nonce", nonce)
	req.Header.Set("X-LoveACE-Signature", sig)

	resp, err := r.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return nil
}
