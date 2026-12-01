// Package app собирает HTTP-обработчики приложения.
package app

import (
	"net/http"

	"github.com/a-elita/a-elita-go/internal/config"
	"github.com/a-elita/a-elita-go/internal/httpx"
	"github.com/a-elita/a-elita-go/internal/legacyproxy"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Handler возвращает корневой http.Handler: Go-маршруты + прокси на Python.
// pool == nil допустим только в тестах (тогда /ready отвечает 503).
func Handler(cfg config.Config, pool *pgxpool.Pool) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /ready", func(w http.ResponseWriter, r *http.Request) {
		if pool == nil {
			httpx.Error(w, r, http.StatusServiceUnavailable, "database unavailable")
			return
		}
		if err := pool.Ping(r.Context()); err != nil {
			httpx.Error(w, r, http.StatusServiceUnavailable, "database unavailable")
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	// /health и всё неперенесённое — Python (тело /health содержит состояние бота, Ф5).
	legacy, err := legacyproxy.New(cfg.LegacyAddr)
	if err != nil {
		panic(err) // ошибка конфигурации, ловится тестами
	}
	mux.Handle("/", legacy)

	return httpx.Chain(mux, httpx.Recover, httpx.RequestIDMW, httpx.Logging)
}
