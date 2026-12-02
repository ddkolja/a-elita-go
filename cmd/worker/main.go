// worker — фоновые процессы A-Elita (очередь распознавания документов, Telegram-бот).
// Домены добавляются в фазах 4–5; сейчас — очередь распознавания документов (фаза 4.8/4.9).
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/ddkolja/a-elita-go/internal/config"
	"github.com/ddkolja/a-elita-go/internal/db"
	"github.com/ddkolja/a-elita-go/internal/documents"
	"github.com/ddkolja/a-elita-go/internal/documents/jobs"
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

	// Очередь распознавания документов (фаза 4.8/4.9): Ensure каждые 300 с, 2 воркера.
	queue := jobs.New(pool)
	pipeline := documents.New(pool, cfg.UploadsDir)
	worker := jobs.NewWorker(queue, pipeline, jobs.DefaultWorker)

	errCh := make(chan error, 1)
	go func() { errCh <- worker.Run(ctx) }()
	<-ctx.Done()
	slog.Info("worker stopped")
	return <-errCh
}
