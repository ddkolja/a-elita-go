package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeYAML(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func clearEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"LISTEN_ADDR", "LEGACY_ADDR", "DATABASE_URL", "DB_POOL_MAX", "SHUTDOWN_GRACE", "PUBLIC_URL", "UPLOADS_PATH", "TELEGRAM_TOKEN", "AELITA_TELEGRAM_TOKEN", "ADMIN_PASSWORD_HASH"} {
		t.Setenv(k, "")
	}
}

func TestLoadDefaultsWhenNoYAML(t *testing.T) {
	clearEnv(t)
	c, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if c.ListenAddr != "127.0.0.1:8139" || c.LegacyAddr != "http://127.0.0.1:8137" || c.PoolMaxConns != 10 {
		t.Errorf("defaults: %+v", c)
	}
	grace, err := c.ParseShutdownGrace()
	if err != nil || grace != 15*time.Second {
		t.Errorf("grace = %v, %v", grace, err)
	}
}

func TestLoadYAMLThenEnvOverrides(t *testing.T) {
	clearEnv(t)
	p := writeYAML(t, "LISTEN_ADDR: \"127.0.0.1:9000\"\nDB_POOL_MAX: 4\nSHUTDOWN_GRACE: \"30s\"\nUPLOADS_PATH: \"/from/yaml\"\n")
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.ListenAddr != "127.0.0.1:9000" || c.PoolMaxConns != 4 || c.UploadsDir != "/from/yaml" {
		t.Errorf("yaml: %+v", c)
	}
	grace, _ := c.ParseShutdownGrace()
	if grace != 30*time.Second {
		t.Errorf("yaml grace = %v", grace)
	}

	t.Setenv("LISTEN_ADDR", "127.0.0.1:9100") // env поверх yaml
	t.Setenv("UPLOADS_PATH", "/from/env")
	c, err = Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.ListenAddr != "127.0.0.1:9100" || c.UploadsDir != "/from/env" {
		t.Errorf("env override: %+v", c)
	}
}

func TestLoadMissingFileIsError(t *testing.T) {
	clearEnv(t)
	if _, err := Load(filepath.Join(t.TempDir(), "nope.yaml")); err == nil {
		t.Fatal("missing file: want error")
	}
}

func TestLoadBadValues(t *testing.T) {
	clearEnv(t)
	t.Setenv("DB_POOL_MAX", "abc")
	if _, err := Load(""); err == nil {
		t.Fatal("DB_POOL_MAX=abc: want error")
	}
	t.Setenv("DB_POOL_MAX", "")
	t.Setenv("SHUTDOWN_GRACE", "soon")
	c, err := Load("")
	if err != nil {
		t.Fatalf("load should defer duration parsing to method: %v", err)
	}
	if _, err := c.ParseShutdownGrace(); err == nil {
		t.Fatal("SHUTDOWN_GRACE=soon: ParseShutdownGrace want error")
	}
	p := writeYAML(t, "LISTEN_ADDR: [not, a, string]\n")
	if _, err := Load(p); err == nil {
		t.Fatal("bad yaml: want error")
	}
}

func TestValidate(t *testing.T) {
	clearEnv(t)
	c, _ := Load("")
	if err := c.Validate(); err == nil || err.Error() != "DATABASE_URL is required" {
		t.Errorf("DatabaseURL: got %v", err)
	}
	c.DatabaseURL = "x"
	if err := c.Validate(); err == nil || err.Error() != "UPLOADS_PATH is required" {
		t.Errorf("UploadsDir: got %v", err)
	}
	c.UploadsDir = "/u"
	c.PublicURL = "http://a-elita.dieza.net/"
	if err := c.Validate(); err == nil {
		t.Error("PUBLIC_URL http: want error")
	}
	c.PublicURL = "https://a-elita.dieza.net/"
	if err := c.Validate(); err != nil {
		t.Error(err)
	}
}

// Телеграм-токен веб-приложения — TELEGRAM_TOKEN (как в Python config.py), не AELITA_TELEGRAM_TOKEN.
func TestLoad_TelegramTokenEnv(t *testing.T) {
	clearEnv(t)
	t.Setenv("TELEGRAM_TOKEN", "123:web")
	t.Setenv("AELITA_TELEGRAM_TOKEN", "456:diary")
	t.Setenv("DATABASE_URL", "postgresql:///x")
	t.Setenv("UPLOADS_PATH", "/tmp/u")
	t.Setenv("PUBLIC_URL", "https://a.example")
	c, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if c.TelegramToken != "123:web" {
		t.Fatalf("TelegramToken = %q, want web-bot token", c.TelegramToken)
	}
}
