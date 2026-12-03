package auth

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/ddkolja/a-elita-go/internal/httpx"
)

type ctxKey struct{}

// FromContext — принципал, положенный middleware.
func FromContext(ctx context.Context) (*Principal, bool) {
	p, ok := ctx.Value(ctxKey{}).(*Principal)
	return p, ok
}

// ContextWithPrincipal — принципал в контексте без сессии (тесты доменов, служебные вызовы).
func ContextWithPrincipal(ctx context.Context, p *Principal) context.Context {
	return withPrincipal(ctx, p)
}

// withPrincipal — для тестов и обработчиков, получающих принципала иным путём.
func withPrincipal(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, ctxKey{}, p)
}

// Middleware — guard для Go-маршрутов: cookie `ael_session` или `Authorization: Bearer`,
// Origin-проверка мутирующих методов (SEC-4), sliding-продление куки.
type Middleware struct {
	Svc          *Service
	PublicURL    string
	SecureCookie bool
}

// Require закрывает цепочку deny-by-default: без валидной сессии — 401 JSON.
func (m Middleware) Require(next http.Handler) http.Handler {
	return m.require(next, func(w http.ResponseWriter, r *http.Request) {
		httpx.Error(w, r, http.StatusUnauthorized, "Требуется вход")
	})
}

// RequirePage — как Require для HTML-страниц: без сессии браузер уходит на /login (303),
// parity с require_auth страниц Python; API-клиенты без сессии получают 401 JSON как раньше.
func (m Middleware) RequirePage(next http.Handler) http.Handler {
	return m.require(next, func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept"), "text/html") {
			httpx.Error(w, r, http.StatusUnauthorized, "Требуется вход")
			return
		}
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	})
}

func (m Middleware) require(next http.Handler, unauthorized http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !m.checkOrigin(w, r) {
			return
		}
		tok := ""
		if c, err := r.Cookie(CookieName); err == nil {
			tok = c.Value
		}
		if tok == "" {
			// Легаси-кука Python: вошедшие через Telegram-виджет до переключения на Go не имеют ael_session.
			if c, err := r.Cookie(LegacyCookieName); err == nil {
				tok = c.Value
			}
		}
		if tok == "" {
			if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
				tok = strings.TrimSpace(h[7:])
			}
		}
		p, extended, err := m.Svc.Authenticate(r.Context(), tok)
		if err != nil {
			unauthorized(w, r)
			return
		}
		if extended && r.Method == http.MethodGet {
			setCookie(w, CookieName, tok, SessionTTL, m.SecureCookie)
		}
		next.ServeHTTP(w, r.WithContext(withPrincipal(r.Context(), p)))
	})
}

// checkOrigin — для POST/PUT/PATCH/DELETE: Origin, если задан, обязан совпадать с PUBLIC_URL.
func (m Middleware) checkOrigin(w http.ResponseWriter, r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	o := r.Header.Get("Origin")
	if o == "" || strings.TrimRight(o, "/") == m.PublicURL {
		return true
	}
	httpx.Error(w, r, http.StatusForbidden, "origin mismatch")
	return false
}

func setCookie(w http.ResponseWriter, name, val string, ttl time.Duration, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: val, Path: "/", MaxAge: int(ttl / time.Second),
		HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode,
	})
}

func delCookie(w http.ResponseWriter, name string) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: "/", MaxAge: -1, HttpOnly: true})
}
