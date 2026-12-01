package config

import (
	"testing"
	"time"
)

func baseEnv(t *testing.T) {
	t.Helper()
	t.Setenv("DATABASE_URL", "postgres://u@h/db")
	t.Setenv("UPLOADS_PATH", "/data/uploads")
	t.Setenv("PUBLIC_URL", "https://a-elita.dieza.net")
}

func TestLoadDefaults(t *testing.T) {
	baseEnv(t)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.ListenAddr != "127.0.0.1:8139" {
		t.Errorf("ListenAddr = %q", c.ListenAddr)
	}
	if c.LegacyAddr != "http://127.0.0.1:8137" {
		t.Errorf("LegacyAddr = %q", c.LegacyAddr)
	}
	if c.PoolMaxConns != 10 {
		t.Errorf("PoolMaxConns = %d", c.PoolMaxConns)
	}
	if c.ShutdownGrace != 15*time.Second {
		t.Errorf("ShutdownGrace = %v", c.ShutdownGrace)
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

func TestLoadOverrides(t *testing.T) {
	baseEnv(t)
	t.Setenv("LISTEN_ADDR", "127.0.0.1:9000")
	t.Setenv("DB_POOL_MAX", "4")
	t.Setenv("SHUTDOWN_GRACE", "30s")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.ListenAddr != "127.0.0.1:9000" || c.PoolMaxConns != 4 || c.ShutdownGrace != 30*time.Second {
		t.Errorf("overrides not applied: %+v", c)
	}
}

func TestLoadBadValues(t *testing.T) {
	baseEnv(t)
	t.Setenv("DB_POOL_MAX", "abc")
	if _, err := Load(); err == nil {
		t.Error("DB_POOL_MAX=abc: want error")
	}
	t.Setenv("DB_POOL_MAX", "4")
	t.Setenv("SHUTDOWN_GRACE", "soon")
	if _, err := Load(); err == nil {
		t.Error("SHUTDOWN_GRACE=soon: want error")
	}
}

func TestValidate(t *testing.T) {
	baseEnv(t)
	t.Setenv("PUBLIC_URL", "https://ok")
	c, _ := Load()

	c.DatabaseURL = ""
	if err := c.Validate(); err == nil || err.Error() != "DATABASE_URL is required" {
		t.Errorf("DatabaseURL: got %v", err)
	}
	c.DatabaseURL = "x"
	c.UploadsDir = ""
	if err := c.Validate(); err == nil || err.Error() != "UPLOADS_PATH is required" {
		t.Errorf("UploadsDir: got %v", err)
	}
	c.UploadsDir = "/u"
	c.PublicURL = "http://a-elita.dieza.net/"
	if err := c.Validate(); err == nil {
		t.Error("PUBLIC_URL http: want error")
	}
}
