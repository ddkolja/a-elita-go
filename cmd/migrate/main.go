// migrate применяет миграции схемы (goose, SQL вшит в бинарник).
//
// Usage: migrate up|down|status
package main

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/ddkolja/a-elita-go/migrations"
	_ "github.com/jackc/pgx/v5/stdlib" // драйвер "pgx" для database/sql
	"github.com/pressly/goose/v3"
)

func main() {
	if len(os.Args) != 2 {
		slog.Error("usage: migrate up|down|status")
		os.Exit(2)
	}
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		slog.Error("DATABASE_URL is required")
		os.Exit(2)
	}
	if err := run(context.Background(), os.Args[1], url); err != nil {
		slog.Error("migrate failed", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, cmd, url string) error {
	db, err := sql.Open("pgx", url)
	if err != nil {
		return fmt.Errorf("open: %w", err)
	}
	defer func() { _ = db.Close() }()
	goose.SetBaseFS(migrations.FS)
	goose.SetLogger(slogLogger{})
	if err := goose.SetDialect("postgres"); err != nil {
		return fmt.Errorf("dialect: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	switch cmd {
	case "up":
		return goose.UpContext(ctx, db, ".")
	case "down":
		return goose.DownContext(ctx, db, ".")
	case "status":
		v, err := goose.GetDBVersionContext(ctx, db)
		if err != nil {
			return err
		}
		fmt.Println(v)
		return nil
	default:
		return fmt.Errorf("unknown command %q", cmd)
	}
}

// slogLogger адаптирует goose.Logger к slog (Fatalf не завершает процесс — ошибка возвращается выше).
type slogLogger struct{}

func (slogLogger) Fatalf(format string, v ...any) {
	slog.Error("goose", "msg", fmt.Sprintf(format, v...))
}
func (slogLogger) Printf(format string, v ...any) {
	slog.Info("goose", "msg", fmt.Sprintf(format, v...))
}
