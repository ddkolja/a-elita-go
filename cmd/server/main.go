// server — HTTP-сервер A-Elita: Go-маршруты + реверс-прокси на легаси-Python.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/ddkolja/a-elita-go/internal/app"
	"github.com/ddkolja/a-elita-go/internal/auth"
	"github.com/ddkolja/a-elita-go/internal/config"
	"github.com/ddkolja/a-elita-go/internal/db"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	cfg, err := config.Load(configPath())
	if err != nil {
		slog.Error("config", "err", err)
		os.Exit(1)
	}
	grace, err := cfg.ParseShutdownGrace()
	if err != nil {
		slog.Error("config", "err", err)
		os.Exit(1)
	}
	if err := cfg.Validate(); err != nil {
		slog.Error("config", "err", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err = run(ctx, cfg, grace)
	stop()
	if err != nil {
		slog.Error("server exited", "err", err)
		os.Exit(1)
	}
}

func configPath() string {
	p := flag.String("config", "config.yaml", "path to non-secret yaml config (secrets come from env)")
	flag.Parse()
	return *p
}

func run(ctx context.Context, cfg config.Config, grace time.Duration) error {
	pool, err := db.Connect(ctx, db.Config{DatabaseURL: cfg.DatabaseURL, PoolMaxConns: cfg.PoolMaxConns})
	if err != nil {
		return err
	}
	defer pool.Close()

	// @бота для виджета входа — getMe при старте (main.py:55); сбой не мешает серверу.
	botUser := ""
	if cfg.TelegramToken != "" {
		meCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		botUser, err = auth.BotUsername(meCtx, cfg.TelegramToken)
		cancel()
		if err != nil {
			slog.Warn("telegram getMe failed; login page will show unavailable", "err", err)
		}
	}
	store := auth.NewPgStore(pool)
	deps := app.Deps{Pool: pool, Store: store, Notifier: auth.TGNotifier{Token: cfg.TelegramToken, Store: store}, BotUsername: botUser}

	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           app.Handler(cfg, deps),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		IdleTimeout:       120 * time.Second,
		// WriteTimeout не ставим: отдача ZIP и файлов может быть долгой.
	}
	errCh := make(chan error, 1)
	go func() { errCh <- srv.ListenAndServe() }()
	slog.Info("listening", "addr", cfg.ListenAddr, "legacy", cfg.LegacyAddr)

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}
	slog.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	slog.Info("shutdown complete")
	return nil
}
