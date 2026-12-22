// Package app собирает HTTP-обработчики приложения.
package app

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ddkolja/a-elita-go/internal/auth"
	"github.com/ddkolja/a-elita-go/internal/config"
	"github.com/ddkolja/a-elita-go/internal/httpx"
	"github.com/ddkolja/a-elita-go/internal/legacyproxy"
	"github.com/ddkolja/a-elita-go/internal/library"
)

// Deps — внешние зависимости обработчиков. В тестах Store и Pool могут быть nil
// (тогда auth-маршруты не регистрируются, всё уходит в прокси; /ready отвечает 503).
type Deps struct {
	Pool        *pgxpool.Pool
	Store       auth.Store
	Notifier    auth.Notifier
	BotUsername string // getMe при старте; "" — страница входа покажет «недоступен» (admin.py:1293)
}

// Handler возвращает корневой http.Handler: Go-маршруты + прокси на Python.
func Handler(cfg config.Config, d Deps) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /ready", func(w http.ResponseWriter, r *http.Request) {
		if d.Pool == nil {
			httpx.Error(w, r, http.StatusServiceUnavailable, "database unavailable")
			return
		}
		if err := d.Pool.Ping(r.Context()); err != nil {
			httpx.Error(w, r, http.StatusServiceUnavailable, "database unavailable")
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	if d.Store != nil {
		svc := auth.New(d.Store, d.Notifier, auth.Options{
			BotToken: cfg.TelegramToken, AllowedTgIDs: ParseTgIDs(cfg.AllowedTgIDs), AdminPasswordHash: cfg.AdminPasswordHash,
			OIDCSignup: cfg.OIDCSignup,
		})
		store := d.Store
		authHandlers := auth.Handlers{
			Svc: svc, LegacySecret: auth.LegacySecret(cfg.TelegramToken), SecureCookie: true,
			BotUsername: func(context.Context) string { return d.BotUsername },
			SystemName: func(ctx context.Context) string {
				v, err := store.SettingGet(ctx, "system_name", "CRM")
				if err != nil {
					return "CRM"
				}
				return v
			},
		}
		// Вход через auth.dieza.net (OIDC, публичный клиент + PKCE): нужны issuer и client_id;
		// redirect_uri по умолчанию — <PUBLIC_URL>/auth/oidc/callback.
		if cfg.OIDCIssuer != "" && cfg.OIDCClientID != "" {
			redirect := cfg.OIDCRedirectURI
			if redirect == "" {
				redirect = strings.TrimRight(cfg.PublicURL, "/") + "/auth/oidc/callback"
			}
			authHandlers.OIDC = auth.NewOIDCProvider(auth.OIDCConfig{
				Issuer: cfg.OIDCIssuer, ClientID: cfg.OIDCClientID, RedirectURI: redirect,
			})
			authHandlers.OIDCOnly = cfg.OIDCOnly
		}
		authHandlers.Routes(mux)
	}
	if d.Pool != nil && d.Store != nil {
		// Фаза 4.13: библиотека документов — Go (API `/api/library/*` + страницы `/documents`, `/library*`);
		// эти пути больше не доходят до прокси на Python. Ответы помечены `X-Handler: go`.
		if mw, ok := AuthMiddleware(cfg, d); ok {
			lib := library.Deps{Pool: d.Pool, Uploads: cfg.UploadsDir}
			lib.Routes(mux, mw)
			lib.Pages(mux, mw)
		}
	}

	// /health, HTML-каркас панели и всё неперенесённое — Python (тело /health содержит
	// состояние бота, Ф5; `/` и разделы отдаёт Python, пока Go не начнёт собирать страницу).
	legacy, err := legacyproxy.New(cfg.LegacyAddr)
	if err != nil {
		panic(err) // ошибка конфигурации, ловится тестами
	}
	mux.Handle("/", legacy)

	return httpx.Chain(mux, httpx.Recover, httpx.RequestIDMW, httpx.Logging)
}

// ParseTgIDs — "1, 23,456" → []int64 (ALLOWED_TG_IDS как в config.py:63).
func ParseTgIDs(raw string) []int64 {
	var out []int64
	for _, p := range strings.Split(raw, ",") {
		if p = strings.TrimSpace(p); p == "" {
			continue
		}
		if n, err := strconv.ParseInt(p, 10, 64); err == nil {
			out = append(out, n)
		}
	}
	return out
}

// AuthMiddleware — guard для будущих Go API-маршрутов (SEC-4 Origin-проверка внутри).
func AuthMiddleware(cfg config.Config, d Deps) (auth.Middleware, bool) {
	if d.Store == nil {
		return auth.Middleware{}, false
	}
	return auth.Middleware{Svc: auth.New(d.Store, d.Notifier, auth.Options{BotToken: cfg.TelegramToken}), PublicURL: cfg.PublicURL, SecureCookie: true}, true
}
