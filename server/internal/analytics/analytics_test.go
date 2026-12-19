package analytics

import (
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestStudentHashAndGradePrefix(t *testing.T) {
	sum := md5.Sum([]byte("2024123456" + "salt-x"))
	want := hex.EncodeToString(sum[:])
	if got := StudentHash("2024123456", "salt-x"); got != want {
		t.Fatalf("StudentHash = %q, want %q", got, want)
	}
	if got := GradePrefix("2024123456"); got != "2024" {
		t.Fatalf("GradePrefix = %q, want 2024", got)
	}
	if got := GradePrefix("abcd1234"); got != "" {
		t.Fatalf("GradePrefix non-digit = %q, want empty", got)
	}
}

func TestReporterFiltersPlatformsAndSignsRequest(t *testing.T) {
	var mu sync.Mutex
	var received []wirePayload
	var lastSig, lastTS, lastNonce, lastAuth string
	var lastBody []byte

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var p wirePayload
		_ = json.Unmarshal(b, &p)
		mu.Lock()
		received = append(received, p)
		lastSig = r.Header.Get("X-LoveACE-Signature")
		lastTS = r.Header.Get("X-LoveACE-Timestamp")
		lastNonce = r.Header.Get("X-LoveACE-Nonce")
		lastAuth = r.Header.Get("Authorization")
		lastBody = b
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	rep := New(Config{
		URL:           srv.URL,
		APIKey:        "k-test",
		SigningSecret: "s-test",
		HashSalt:      "salt-test",
	})
	// Ignored platforms
	rep.Emit(Event{DeviceID: "d1", Platform: "android", Name: "login_success", Account: "20240001"})
	rep.Emit(Event{DeviceID: "d2", Platform: "ios", Name: "login_success", Account: "20240001"})
	rep.Emit(Event{DeviceID: "d3", Platform: "qq", Name: "login_success", Account: "20240001"})
	// Allowed platforms
	rep.Emit(Event{DeviceID: "d4", Platform: "miniprogram", Name: "login_success", Account: "20240001", At: time.Now().UTC()})
	rep.Emit(Event{DeviceID: "d5", Platform: "web", Name: "session_reconnect_success", Account: "20240001", At: time.Now().UTC()})
	rep.Close()

	mu.Lock()
	defer mu.Unlock()
	if len(received) != 2 {
		t.Fatalf("received = %d, want 2 (%+v)", len(received), received)
	}
	if received[0].Platform != "miniprogram" || received[0].ClientID != "go-dev:d4" {
		t.Fatalf("first event = %+v", received[0])
	}
	if received[0].StudentHash == nil || *received[0].StudentHash != StudentHash("20240001", "salt-test") {
		t.Fatalf("student_hash wrong: %v", received[0].StudentHash)
	}
	if received[0].GradePrefix == nil || *received[0].GradePrefix != "2024" {
		t.Fatalf("grade_prefix wrong: %v", received[0].GradePrefix)
	}
	// Non-login_success should not attach grade_prefix.
	if received[1].Platform != "web" || received[1].GradePrefix != nil {
		t.Fatalf("second event = %+v", received[1])
	}
	if lastAuth != "Bearer k-test" {
		t.Fatalf("auth header = %q", lastAuth)
	}
	sum := sha256.Sum256(lastBody)
	mac := hmac.New(sha256.New, []byte("s-test"))
	_, _ = mac.Write([]byte(lastTS + "." + lastNonce + "." + hex.EncodeToString(sum[:])))
	wantSig := hex.EncodeToString(mac.Sum(nil))
	if lastSig != wantSig {
		t.Fatalf("signature mismatch: got %q want %q", lastSig, wantSig)
	}
}
