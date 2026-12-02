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
}

// Routes регистрирует маршруты в mux.
func (h Handlers) Routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /login", h.loginPage)
	mux.HandleFunc("GET /auth/telegram", h.authTelegram)
	mux.HandleFunc("GET /logout", h.logout)
}

func (h Handlers) loginPage(w http.ResponseWriter, r *http.Request) {
	errBox := ""
	switch {
	case h.BotUsername(r.Context()) == "":
		errBox = `<div class="err">Вход через Telegram сейчас недоступен. Перезапусти сервис.</div>`
	case r.URL.Query().Get("e") == "denied":
		errBox = `<div class="err">Этот Telegram-аккаунт не имеет доступа.</div>`
	case r.URL.Query().Get("e") != "":
		errBox = `<div class="err">Не удалось проверить вход. Попробуй ещё раз.</div>`
	}
	s, err := web.Render("login.html", map[string]string{
		"__BOT__": h.BotUsername(r.Context()), "__ERR__": errBox, "%%BRAND%%": h.SystemName(r.Context()),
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
