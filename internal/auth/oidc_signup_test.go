package auth

import (
	"context"
	"net/http"
	"net/url"
	"testing"
)

// Первый вход незнакомого DIEZA-аккаунта с OIDC_SIGNUP создаёт пользователя CRM,
// повторный вход попадает в него же.
func TestOIDCSignupCreatesUserThenLogsIn(t *testing.T) {
	e := newOIDCEnv(t)
	e.svc.opts.OIDCSignup = true
	// окружение заводит владельца как Users[1] без сдвига счётчика заглушки
	e.store.NextID = 2
	before := len(e.store.Users)

	state, nonce, _, sc := e.beginOIDC(t, "")
	e.f.nonce = nonce
	e.f.sub = "sub-signup"
	rec := doReq(e.mux, http.MethodGet, "/auth/oidc/callback?code=good&state="+url.QueryEscape(state), sc)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("signup login: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if len(e.store.Users) != before+1 {
		t.Fatalf("пользователь не создан: было %d стало %d", before, len(e.store.Users))
	}
	sc2 := cookieOf(rec, CookieName)
	if sc2 == nil {
		t.Fatal("нет cookie сессии")
	}
	p, _, err := e.svc.Authenticate(context.Background(), sc2.Value)
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	if p.TgID >= -9_000_000_000_000_000 || p.TgID <= -10_000_000_000_000_000 {
		t.Fatalf("служебный tg_id вне диапазона: %d", p.TgID)
	}
	if p.Role != "manager" {
		t.Fatalf("роль нового пользователя: %q, нужен manager", p.Role)
	}
	firstTg := p.TgID

	// Второй вход с тем же subject: тот же пользователь, новых строк нет.
	state, nonce, _, sc = e.beginOIDC(t, "")
	e.f.nonce = nonce
	rec = doReq(e.mux, http.MethodGet, "/auth/oidc/callback?code=good&state="+url.QueryEscape(state), sc)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("repeat login: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if len(e.store.Users) != before+1 {
		t.Fatalf("повторный вход создал пользователя: %d", len(e.store.Users))
	}
	p2, _, err := e.svc.Authenticate(context.Background(), cookieOf(rec, CookieName).Value)
	if err != nil || p2.TgID != firstTg {
		t.Fatalf("повторный вход: tg=%v err=%v, ожидали %d", p2, err, firstTg)
	}
}

// Без OIDC_SIGNUP незнакомец по-прежнему получает nolink и пользователь не создаётся.
func TestOIDCSignupOffKeepsNotLinked(t *testing.T) {
	e := newOIDCEnv(t)
	before := len(e.store.Users)
	state, nonce, _, sc := e.beginOIDC(t, "")
	e.f.nonce = nonce
	e.f.sub = "sub-stranger"
	rec := doReq(e.mux, http.MethodGet, "/auth/oidc/callback?code=good&state="+url.QueryEscape(state), sc)
	if rec.Header().Get("Location") != "/login?e=nolink" {
		t.Fatalf("ожидали nolink: %q", rec.Header().Get("Location"))
	}
	if len(e.store.Users) != before {
		t.Fatal("пользователь создан без OIDC_SIGNUP")
	}
}

// OIDC_ONLY: /login сразу уходит на вход через DIEZA, виджет Telegram не показывается.
func TestLoginPageOIDCOnlyRedirectsToDieza(t *testing.T) {
	e := newOIDCEnv(t)
	e.h.OIDCOnly = true
	mux := http.NewServeMux()
	e.h.Routes(mux)
	rec := doReq(mux, http.MethodGet, "/login")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/auth/oidc/begin" {
		t.Fatalf("OIDC_ONLY /login: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	// ошибка входа остаётся на странице, чтобы её было видно
	rec = doReq(mux, http.MethodGet, "/login?e=oidc")
	if rec.Code != http.StatusOK {
		t.Fatalf("страница ошибки: %d", rec.Code)
	}
}
