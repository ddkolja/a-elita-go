package auth

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/ddkolja/a-elita-go/web"
)

// Handlers — HTTP-слой входа: admin.py:1291-1401 (login, auth/telegram, logout).
// HTML-каркас панели (`/`, `/{section}`) пока отдаёт Python — Go ставит ему куку-мост.
type Handlers struct {
	Svc          *Service
	LegacySecret []byte
	BotUsername  func(ctx context.Context) string // main.py:55 getMe; "" — вход недоступен
	SystemName   func(ctx context.Context) string // setting system_name, default "CRM"
	SecureCookie bool
	OIDC         *OIDCProvider // вход через auth.dieza.net; nil — выключен
	OIDCOnly     bool          // /login сразу уходит на вход через DIEZA (без Telegram)
}

// Routes регистрирует маршруты в mux.
func (h Handlers) Routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /login", h.loginPage)
	mux.HandleFunc("GET /auth/telegram", h.authTelegram)
	mux.HandleFunc("GET /logout", h.logout)
	if h.OIDC != nil {
		mux.HandleFunc("GET /auth/oidc/begin", h.oidcBegin)
		mux.HandleFunc("GET /auth/oidc/callback", h.oidcCallback)
		mux.HandleFunc("GET /auth/oidc/link", h.oidcLink)
	}
}

func (h Handlers) loginPage(w http.ResponseWriter, r *http.Request) {
	if h.OIDCOnly && h.OIDC != nil && r.URL.Query().Get("e") == "" {
		http.Redirect(w, r, "/auth/oidc/begin", http.StatusSeeOther)
		return
	}
	errBox := ""
	switch {
	case h.BotUsername(r.Context()) == "":
		errBox = `<div class="err">Вход через Telegram сейчас недоступен. Перезапусти сервис.</div>`
	case r.URL.Query().Get("e") == "denied":
		errBox = `<div class="err">Этот аккаунт не имеет доступа.</div>`
	case r.URL.Query().Get("e") == "nolink":
		errBox = `<div class="err">Этот DIEZA-аккаунт ещё не привязан к CRM. Войди через Telegram и открой <a href="/auth/oidc/link">/auth/oidc/link</a>, чтобы привязать его.</div>`
	case r.URL.Query().Get("e") == "taken":
		errBox = `<div class="err">Этот DIEZA-аккаунт уже привязан к другому пользователю CRM.</div>`
	case r.URL.Query().Get("e") == "oidc":
		errBox = `<div class="err">Не удалось войти через DIEZA.NET. Попробуй ещё раз.</div>`
	case r.URL.Query().Get("e") != "":
		errBox = `<div class="err">Не удалось проверить вход. Попробуй ещё раз.</div>`
	}
	oidcHTML := ""
	if h.OIDC != nil {
		oidcHTML = `<a class="btn-dieza" href="/auth/oidc/begin">Войти через DIEZA.NET</a><div class="sep"><span>или</span></div>`
	}
	s, err := web.Render("login.html", map[string]string{
		"__BOT__": h.BotUsername(r.Context()), "__ERR__": errBox, "%%BRAND%%": h.SystemName(r.Context()), "__OIDC__": oidcHTML,
	})
	if err != nil {
		http.Error(w, "login page unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(s))
}

func (h Handlers) authTelegram(w http.ResponseWriter, r *http.Request) {
	p, tok, err := h.Svc.Login(r.Context(), r.URL.Query())
	switch {
	case err == nil:
	case errors.Is(err, ErrDenied):
		http.Redirect(w, r, "/login?e=denied", http.StatusSeeOther)
		return
	default:
		slog.WarnContext(r.Context(), "telegram login failed", "err", err)
		http.Redirect(w, r, "/login?e=bad", http.StatusSeeOther)
		return
	}
	slog.InfoContext(r.Context(), "login", "tg_id", p.TgID, "role", p.Role)
	setCookie(w, CookieName, tok, SessionTTL, h.SecureCookie)
	// Кука-мост для Python (admin.py:1330): тот же формат, 180 суток.
	setCookie(w, LegacyCookieName, SignLegacySession(p.TgID, h.LegacySecret, time.Now()), LegacyTTL, h.SecureCookie)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (h Handlers) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(CookieName); err == nil {
		if err := h.Svc.Logout(r.Context(), c.Value); err != nil {
			slog.WarnContext(r.Context(), "logout", "err", err)
		}
	}
	delCookie(w, CookieName)
	delCookie(w, LegacyCookieName)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// oidcLink — привязка DIEZA-аккаунта к текущему пользователю CRM (нужна кука сессии).
func (h Handlers) oidcLink(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/auth/oidc/begin?link=1", http.StatusSeeOther)
}

// oidcBegin — начало OIDC-входа через auth.dieza.net: state/nonce/PKCE-verifier
// кладутся в подписанную куку, браузер уходит на authorize провайдера.
// ?link=1 — привязка DIEZA-аккаунта к уже вошедшему пользователю CRM.
func (h Handlers) oidcBegin(w http.ResponseWriter, r *http.Request) {
	state, err := randomURLToken(24)
	if err != nil {
		slog.WarnContext(r.Context(), "oidc begin", "err", err)
		http.Redirect(w, r, "/login?e=oidc", http.StatusSeeOther)
		return
	}
	nonce, err := randomURLToken(24)
	if err != nil {
		slog.WarnContext(r.Context(), "oidc begin", "err", err)
		http.Redirect(w, r, "/login?e=oidc", http.StatusSeeOther)
		return
	}
	verifier, err := randomURLToken(32)
	if err != nil {
		slog.WarnContext(r.Context(), "oidc begin", "err", err)
		http.Redirect(w, r, "/login?e=oidc", http.StatusSeeOther)
		return
	}
	st := oidcState{State: state, Nonce: nonce, Verifier: verifier, Exp: time.Now().Add(OIDCStateTTL).Unix()}
	if r.URL.Query().Get("link") == "1" {
		if c, err := r.Cookie(CookieName); err == nil {
			if p, _, err := h.Svc.Authenticate(r.Context(), c.Value); err == nil && p != nil && p.TgID != 0 {
				st.Link, st.TgID = true, p.TgID
			}
		}
		if !st.Link {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
	}
	u, err := h.OIDC.AuthURL(r.Context(), state, nonce, verifier)
	if err != nil {
		slog.WarnContext(r.Context(), "oidc begin", "err", err)
		http.Redirect(w, r, "/login?e=oidc", http.StatusSeeOther)
		return
	}
	cv, err := encodeOIDCState(st, h.LegacySecret)
	if err != nil {
		slog.WarnContext(r.Context(), "oidc state encode", "err", err)
		http.Redirect(w, r, "/login?e=oidc", http.StatusSeeOther)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: OIDCStateCookieName, Value: cv, Path: "/auth", MaxAge: int(OIDCStateTTL.Seconds()),
		HttpOnly: true, Secure: h.SecureCookie, SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, u, http.StatusSeeOther)
}

func clearOIDCState(w http.ResponseWriter, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name: OIDCStateCookieName, Value: "", Path: "/auth", MaxAge: -1,
		HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode,
	})
}

// oidcCallback — возврат от auth.dieza.net: проверка state-куки, обмен кода (PKCE),
// проверка id_token; привязка (link) или вход по уже привязанной identity.
func (h Handlers) oidcCallback(w http.ResponseWriter, r *http.Request) {
	ck, err := r.Cookie(OIDCStateCookieName)
	if err != nil {
		http.Redirect(w, r, "/login?e=oidc", http.StatusSeeOther)
		return
	}
	clearOIDCState(w, h.SecureCookie)
	st, err := decodeOIDCState(ck.Value, h.LegacySecret, time.Now())
	if err != nil {
		slog.WarnContext(r.Context(), "oidc callback state", "err", err)
		http.Redirect(w, r, "/login?e=oidc", http.StatusSeeOther)
		return
	}
	q := r.URL.Query()
	if q.Get("error") != "" || q.Get("code") == "" || q.Get("state") != st.State {
		slog.WarnContext(r.Context(), "oidc callback denied", "err", q.Get("error"), "state_ok", q.Get("state") == st.State)
		http.Redirect(w, r, "/login?e=oidc", http.StatusSeeOther)
		return
	}
	raw, err := h.OIDC.Exchange(r.Context(), q.Get("code"), st.Verifier)
	if err != nil {
		slog.WarnContext(r.Context(), "oidc exchange", "err", err)
		http.Redirect(w, r, "/login?e=oidc", http.StatusSeeOther)
		return
	}
	claims, err := h.OIDC.VerifyIDToken(r.Context(), raw, st.Nonce)
	if err != nil {
		slog.WarnContext(r.Context(), "oidc id_token", "err", err)
		http.Redirect(w, r, "/login?e=oidc", http.StatusSeeOther)
		return
	}
	if st.Link {
		if err := h.Svc.LinkOIDC(r.Context(), st.TgID, claims); err != nil {
			if errors.Is(err, ErrIdentityTaken) {
				http.Redirect(w, r, "/login?e=taken", http.StatusSeeOther)
				return
			}
			slog.WarnContext(r.Context(), "oidc link", "err", err)
			http.Redirect(w, r, "/login?e=oidc", http.StatusSeeOther)
			return
		}
		slog.InfoContext(r.Context(), "oidc link", "tg_id", st.TgID, "sub", claims.Subject)
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	p, tok, err := h.Svc.LoginOIDC(r.Context(), claims)
	switch {
	case err == nil:
	case errors.Is(err, ErrNotLinked):
		http.Redirect(w, r, "/login?e=nolink", http.StatusSeeOther)
		return
	case errors.Is(err, ErrDenied):
		http.Redirect(w, r, "/login?e=denied", http.StatusSeeOther)
		return
	default:
		slog.WarnContext(r.Context(), "oidc login", "err", err)
		http.Redirect(w, r, "/login?e=oidc", http.StatusSeeOther)
		return
	}
	slog.InfoContext(r.Context(), "login via oidc", "tg_id", p.TgID, "role", p.Role, "sub", claims.Subject)
	setCookie(w, CookieName, tok, SessionTTL, h.SecureCookie)
	setCookie(w, LegacyCookieName, SignLegacySession(p.TgID, h.LegacySecret, time.Now()), LegacyTTL, h.SecureCookie)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}
