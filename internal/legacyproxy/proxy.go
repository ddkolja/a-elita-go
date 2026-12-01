// Package legacyproxy пробрасывает неперенесённые маршруты в Python-бэкенд (D1).
package legacyproxy

import (
	"errors"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
)

// New возвращает reverse proxy на target (абсолютный URL, например http://127.0.0.1:8137).
func New(target string) (http.Handler, error) {
	u, err := url.Parse(target)
	if err != nil {
		return nil, err
	}
	if u.Scheme == "" || u.Host == "" {
		return nil, errors.New("legacy target must be absolute URL")
	}
	p := httputil.NewSingleHostReverseProxy(u)
	p.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		slog.ErrorContext(r.Context(), "legacy upstream", "err", err, "path", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":"legacy upstream unavailable"}`))
	}
	return p, nil
}
