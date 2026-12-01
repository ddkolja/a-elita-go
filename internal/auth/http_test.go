package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func timeNow() time.Time { return time.Now() }

func handlers(st *StubStore) Handlers {
	s, _ := newSvc(st)
	return Handlers{
		Svc: s, LegacySecret: LegacySecret(testToken),
		BotUsername: func(context.Context) string { return "aelita_bot" },
		SystemName:  func(context.Context) string { return "A-Elita" },
	}
}

func TestLoginPage(t *testing.T) {
	h := handlers(NewStubStore())
	mux := http.NewServeMux()
	h.Routes(mux)

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/login", nil))
	body := w.Body.String()
	if w.Code != http.StatusOK || !strings.Contains(body, `data-telegram-login="aelita_bot"`) || !strings.Contains(body, "<h1>A-Elita</h1>") {
		t.Fatalf("%d", w.Code)
	}
	if strings.Contains(body, "__BOT__") || strings.Contains(body, "__ERR__") || strings.Contains(body, "%%") {
		t.Fatal("unreplaced placeholder")
	}
	for e, want := range map[string]string{"bad": "Не удалось проверить вход", "denied": "не имеет доступа"} {
		w = httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/login?e="+e, nil))
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("e=%s: message missing", e)
		}
	}
	h.BotUsername = func(context.Context) string { return "" }
	mux = http.NewServeMux()
	h.Routes(mux)
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/login", nil))
	if !strings.Contains(w.Body.String(), "недоступен") {
		t.Fatal("no bot username: must show unavailable message")
	}
}

func TestAuthTelegram_FullCycle(t *testing.T) {
	st := NewStubStore()
	user42(st)
	h := handlers(st)
	mux := http.NewServeMux()
	h.Routes(mux)

	v := tg(t, 42, "m")
	r := httptest.NewRequest(http.MethodGet, "/auth/telegram?"+v.Encode(), nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" {
		t.Fatalf("%d %q", w.Code, w.Header().Get("Location"))
	}
	var goTok, legacy string
	for _, c := range w.Result().Cookies() {
		if !c.HttpOnly {
			t.Errorf("%s: must be HttpOnly", c.Name)
		}
		switch c.Name {
		case CookieName:
			goTok = c.Value
		case LegacyCookieName:
			legacy = c.Value
		}
	}
	if goTok == "" || legacy == "" {
		t.Fatalf("cookies: %v", w.Result().Cookies())
	}
	if uid := VerifyLegacySession(legacy, LegacySecret(testToken), timeNow()); uid != 42 {
		t.Fatalf("legacy cookie must verify for Python: uid=%d", uid)
	}
	if p, _, err := h.Svc.Authenticate(context.Background(), goTok); err != nil || p.TgID != 42 {
		t.Fatalf("go session: %+v %v", p, err)
	}

	// logout: обе куки удалены, сессия отозвана
	w = httptest.NewRecorder()
	r = httptest.NewRequest(http.MethodGet, "/logout", nil)
	r.AddCookie(&http.Cookie{Name: CookieName, Value: goTok})
	mux.ServeHTTP(w, r)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" {
		t.Fatalf("logout: %d", w.Code)
	}
	deleted := map[string]bool{}
	for _, c := range w.Result().Cookies() {
		deleted[c.Name] = c.MaxAge < 0
	}
	if !deleted[CookieName] || !deleted[LegacyCookieName] {
		t.Fatalf("cookies not deleted: %v", w.Result().Cookies())
	}
	if _, _, err := h.Svc.Authenticate(context.Background(), goTok); err == nil {
		t.Fatal("session must be revoked after logout")
	}
}

func TestAuthTelegram_BadHashRedirects(t *testing.T) {
	st := NewStubStore()
	h := handlers(st)
	mux := http.NewServeMux()
	h.Routes(mux)
	v := tg(t, 42, "m")
	v.Set("hash", "deadbeef")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/auth/telegram?"+v.Encode(), nil))
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login?e=bad" {
		t.Fatalf("%d %q", w.Code, w.Header().Get("Location"))
	}
	if len(w.Result().Cookies()) != 0 {
		t.Fatal("no cookies on failed login")
	}
	// выключенный пользователь → denied
	st.Users[9] = &User{ID: 9, TgID: intp(9), Name: "off", Role: "manager", Enabled: false}
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/auth/telegram?"+tg(t, 9, "off").Encode(), nil))
	if w.Header().Get("Location") != "/login?e=denied" {
		t.Fatalf("location %q", w.Header().Get("Location"))
	}
}
