// worker — фоновые процессы A-Elita (очередь распознавания документов, Telegram-бот).
// Домены добавляются в фазах 4–5; сейчас — только подключение и graceful shutdown.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/ddkolja/a-elita-go/internal/config"
	"github.com/ddkolja/a-elita-go/internal/db"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	cfg, err := config.Load("config.yaml")
	if err != nil {
		slog.Error("config", "err", err)
		os.Exit(1)
	}
	if err := cfg.Validate(); err != nil {
		slog.Error("config", "err", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err = run(ctx, cfg)
	stop()
	if err != nil {
		slog.Error("worker exited", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, cfg config.Config) error {
	pool, err := db.Connect(ctx, db.Config{DatabaseURL: cfg.DatabaseURL, PoolMaxConns: cfg.PoolMaxConns})
	if err != nil {
		return err
	}
	defer pool.Close()
	slog.Info("worker started")
	<-ctx.Done()
	slog.Info("worker stopped")
	return nil
}
