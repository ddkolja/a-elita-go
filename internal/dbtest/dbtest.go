//go:build integration

// Package dbtest — одноразовая схема в тестовой БД для интеграционных тестов
// (рецепт a-elita-crm/references/testing.md): CREATE SCHEMA crm_test_<hex> первой
// командой, search_path через options DSN, DROP SCHEMA … CASCADE в cleanup.
package dbtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Schema создаёт одноразовую схему и возвращает пул с search_path на неё.
// TEST_DATABASE_URL — DSN тестовой БД без search_path (postgresql:///crm_test?port=5433).
func Schema(t testing.TB) *pgxpool.Pool {
	t.Helper()
	raw := os.Getenv("TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("TEST_DATABASE_URL is empty")
	}
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	name := "crm_test_" + hex.EncodeToString(b[:])

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	admin, err := pgx.Connect(ctx, raw)
	if err != nil {
		t.Fatalf("admin connect: %v", err)
	}
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{name}.Sanitize()); err != nil {
		_ = admin.Close(ctx)
		t.Fatalf("create schema: %v", err)
	}
	t.Cleanup(func() {
		c, cc := context.WithTimeout(context.Background(), 15*time.Second)
		defer cc()
		if _, err := admin.Exec(c, "DROP SCHEMA "+pgx.Identifier{name}.Sanitize()+" CASCADE"); err != nil {
			t.Errorf("drop schema: %v", err)
		}
		_ = admin.Close(c)
	})

	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("options", "-csearch_path="+name)
	u.RawQuery = q.Encode()
	dsn := u.String()
	if strings.HasPrefix(raw, "postgresql:///") && !strings.Contains(raw, "://?") {
		// net/url теряет пустой host у postgresql:///db — восстанавливаем вручную
		dsn = raw
		if strings.Contains(dsn, "?") {
			dsn += "&"
		} else {
			dsn += "?"
		}
		dsn += "options=" + url.QueryEscape("-csearch_path="+name)
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)
	var sp string
	if err := pool.QueryRow(ctx, "SHOW search_path").Scan(&sp); err != nil || !strings.Contains(sp, name) {
		t.Fatalf("search_path = %q, err = %v", sp, err)
	}
	return pool
}
