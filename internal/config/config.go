// Package config читает конфигурацию приложения из переменных окружения.
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config — единственный источник настроек server и worker (env, без файлов).
type Config struct {
	ListenAddr        string        // LISTEN_ADDR
	LegacyAddr        string        // LEGACY_ADDR: Python upstream для неперенесённых маршрутов
	DatabaseURL       string        // DATABASE_URL (search_path задаётся в DSN)
	PoolMaxConns      int32         // DB_POOL_MAX
	ShutdownGrace     time.Duration // SHUTDOWN_GRACE
	PublicURL         string        // PUBLIC_URL: для Origin-проверки
	UploadsDir        string        // UPLOADS_PATH
	TelegramToken     string        // AELITA_TELEGRAM_TOKEN
	AdminPasswordHash string        // ADMIN_PASSWORD_HASH: pbkdf2-sha256$iter$salt$hash; пусто = вход отключён
}

// Load читает env и применяет значения по умолчанию.
func Load() (Config, error) {
	c := Config{
		ListenAddr:        env("LISTEN_ADDR", "127.0.0.1:8139"),
		LegacyAddr:        env("LEGACY_ADDR", "http://127.0.0.1:8137"),
		DatabaseURL:       os.Getenv("DATABASE_URL"),
		PublicURL:         strings.TrimRight(os.Getenv("PUBLIC_URL"), "/"),
		UploadsDir:        os.Getenv("UPLOADS_PATH"),
		TelegramToken:     os.Getenv("AELITA_TELEGRAM_TOKEN"),
		AdminPasswordHash: os.Getenv("ADMIN_PASSWORD_HASH"),
		ShutdownGrace:     15 * time.Second,
		PoolMaxConns:      10,
	}
	if v := os.Getenv("DB_POOL_MAX"); v != "" {
		n, err := strconv.ParseInt(v, 10, 32)
		if err != nil {
			return c, fmt.Errorf("DB_POOL_MAX: %w", err)
		}
		c.PoolMaxConns = int32(n)
	}
	if v := os.Getenv("SHUTDOWN_GRACE"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return c, fmt.Errorf("SHUTDOWN_GRACE: %w", err)
		}
		c.ShutdownGrace = d
	}
	return c, nil
}

// Validate проверяет обязательные значения; вызывается до старта сервера.
func (c Config) Validate() error {
	if c.DatabaseURL == "" {
		return errors.New("DATABASE_URL is required")
	}
	if c.UploadsDir == "" {
		return errors.New("UPLOADS_PATH is required")
	}
	if !strings.HasPrefix(c.PublicURL, "https://") {
		return fmt.Errorf("PUBLIC_URL must be https, got %q", c.PublicURL)
	}
	return nil
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
