package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func srv(t *testing.T, body string) string {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(s.Close)
	return s.URL
}

// Вектор: Python hmac.new(secret, b"12345.1900000000", sha256).hexdigest(),
// secret = sha256(b"session:" + token) — admin.py:784/832, config.py:54.
func TestLegacyCookie_MatchesPythonVector(t *testing.T) {
	secret := LegacySecret(testToken)
	now := time.Unix(1900000000, 0).Add(-LegacyTTL) // чтобы exp = 1900000000
	got := SignLegacySession(12345, secret, now)
	want := "12345.1900000000.0263c35f6461d89b87dc96a77650928957785ce80c1c2ebef9e064ffaa04b6b1"
	if got != want {
		t.Fatalf("cookie mismatch:\n got %s\nwant %s", got, want)
	}
	if uid := VerifyLegacySession(want, secret, time.Unix(1_800_000_000, 0)); uid != 12345 {
		t.Fatalf("verify: uid=%d", uid)
	}
	if uid := VerifyLegacySession(want, secret, time.Unix(1_900_000_001, 0)); uid != 0 {
		t.Fatalf("expired: uid=%d", uid)
	}
	if uid := VerifyLegacySession("12345.1900000000.deadbeef", secret, time.Unix(1_800_000_000, 0)); uid != 0 {
		t.Fatalf("bad sig: uid=%d", uid)
	}
	for _, bad := range []string{"", "1.2", "a.b.c", "1.2.3.4", "x.1900000000.00"} {
		if uid := VerifyLegacySession(bad, secret, time.Now()); uid != 0 {
			t.Fatalf("%q: uid=%d", bad, uid)
		}
	}
}
