//go:build integration

package db

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/shopspring/decimal"
)

func testPool(t *testing.T) *Pool {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL is empty")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	p, err := Connect(ctx, Config{DatabaseURL: url, PoolMaxConns: 2})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(p.Close)
	return p
}

func TestConnectSelectOne(t *testing.T) {
	p := testPool(t)
	var one int
	if err := p.QueryRow(context.Background(), `SELECT 1`).Scan(&one); err != nil || one != 1 {
		t.Fatalf("SELECT 1 = %d, err = %v", one, err)
	}
}

func TestConnectBadURL(t *testing.T) {
	_, err := Connect(context.Background(), Config{DatabaseURL: "://bad"})
	if err == nil {
		t.Fatal("bad url: want error")
	}
}

// Деньги: decimal ↔ numeric должны ходить без потери точности.
func TestNumericDecimalRoundTrip(t *testing.T) {
	p := testPool(t)
	ctx := context.Background()
	for _, s := range []string{"1234.56", "0.1", "-999999999.99", "0.00"} {
		var got decimal.Decimal
		if err := p.QueryRow(ctx, `SELECT $1::numeric(18,2)`, decimal.RequireFromString(s)).Scan(&got); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
		if !got.Equal(decimal.RequireFromString(s)) {
			t.Fatalf("%s: got %s", s, got.String())
		}
	}
	var sum decimal.Decimal
	if err := p.QueryRow(ctx, `SELECT $1::numeric + $2::numeric`, decimal.RequireFromString("0.1"), decimal.RequireFromString("0.2")).Scan(&sum); err != nil {
		t.Fatal(err)
	}
	if !sum.Equal(decimal.RequireFromString("0.3")) {
		t.Fatalf("0.1+0.2 = %s", sum.String())
	}
}
