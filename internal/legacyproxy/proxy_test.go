package legacyproxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNewRejectsRelative(t *testing.T) {
	if _, err := New("127.0.0.1:8137"); err == nil {
		t.Fatal("relative target: want error")
	}
}

func TestProxyForwardsHeadersAndBody(t *testing.T) {
	var gotCookie, gotSig, gotBody, gotPath string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCookie, gotSig, gotPath = r.Header.Get("Cookie"), r.Header.Get("X-Avito-Messenger-Signature"), r.URL.RequestURI()
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write([]byte(`{"from":"python"}`))
	}))
	defer up.Close()

	p, err := New(up.URL)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/trades?x=1", strings.NewReader(`{"a":1}`))
	req.Header.Set("Cookie", "session=abc")
	req.Header.Set("X-Avito-Messenger-Signature", "sig123")
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req)

	if gotCookie != "session=abc" || gotSig != "sig123" || gotBody != `{"a":1}` {
		t.Fatalf("upstream got cookie=%q sig=%q body=%q", gotCookie, gotSig, gotBody)
	}
	if gotPath != "/api/trades?x=1" {
		t.Fatalf("path = %q", gotPath)
	}
	if rec.Code != http.StatusTeapot || strings.TrimSpace(rec.Body.String()) != `{"from":"python"}` {
		t.Fatalf("resp = %d %s", rec.Code, rec.Body.String())
	}
}

func TestProxyUpstreamDownGives502JSON(t *testing.T) {
	up := httptest.NewServer(http.NotFoundHandler())
	url := up.URL
	up.Close() // порт закрыт
	p, _ := New(url)
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/login", nil))
	if rec.Code != http.StatusBadGateway || strings.TrimSpace(rec.Body.String()) != `{"error":"legacy upstream unavailable"}` {
		t.Fatalf("resp = %d %s", rec.Code, rec.Body.String())
	}
}
