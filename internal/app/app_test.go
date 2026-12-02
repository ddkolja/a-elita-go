package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ddkolja/a-elita-go/internal/auth"
	"github.com/ddkolja/a-elita-go/internal/config"
)

func TestHandlerReadyWithoutDBIs503(t *testing.T) {
	h := Handler(config.Config{LegacyAddr: "http://127.0.0.1:1"}, Deps{})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ready", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("/ready without pool = %d", rec.Code)
	}
}

func TestHandlerUnknownPathGoesToLegacy(t *testing.T) {
	// Python «упал»: ожидаем 502 JSON от прокси, а не 404 от Go.
	h := Handler(config.Config{LegacyAddr: "http://127.0.0.1:1"}, Deps{})
	for _, p := range []string{"/login", "/api/trades", "/health"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "legacy upstream unavailable") {
			t.Fatalf("%s: %d %s", p, rec.Code, rec.Body.String())
		}
	}
	if rec := httptest.NewRecorder(); rec.Header().Get("X-Request-Id") != "" {
		t.Fatal("unreachable")
	}
}

func TestHandlerSetsRequestID(t *testing.T) {
	h := Handler(config.Config{LegacyAddr: "http://127.0.0.1:1"}, Deps{})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ready", nil))
	if len(rec.Header().Get("X-Request-Id")) != 32 {
		t.Fatalf("X-Request-Id = %q", rec.Header().Get("X-Request-Id"))
	}
}

func TestHandlerLoginRoutesWhenStorePresent(t *testing.T) {
	st := auth.NewStubStore()
	h := Handler(config.Config{LegacyAddr: "http://127.0.0.1:1", TelegramToken: "1:T"}, Deps{Store: st, BotUsername: "bot"})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/login", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `data-telegram-login="bot"`) {
		t.Fatalf("/login with store: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/logout", nil))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("/logout: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/trades", nil)) // не перенесён → прокси → 502
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("unported route must go to legacy: %d", rec.Code)
	}
}

func TestParseTgIDs(t *testing.T) {
	got := ParseTgIDs(" 1, 23 ,,x,456")
	if len(got) != 3 || got[0] != 1 || got[1] != 23 || got[2] != 456 {
		t.Fatalf("%v", got)
	}
}
