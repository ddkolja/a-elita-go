// Package config читает конфигурацию приложения: несекретные параметры — из
// config.yaml, секреты — из .env; переменные окружения перекрывают yaml.
//
// Механика взята из референса MasterErik/translator (internal/common/config.go):
// тег поля — одно и то же имя для yaml-ключа и env-переменной, поэтому
// env-override делается отражением по тегам, без ручного перечисления полей.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
	"gopkg.in/yaml.v3"
)

// DefaultShutdownGrace — бюджет на доработку запросов при остановке сервера.
const DefaultShutdownGrace = 15 * time.Second

// Config — настройки server и worker. Поля с секретами (DATABASE_URL,
// TELEGRAM_TOKEN, ADMIN_PASSWORD_HASH) в config.yaml не кладём — только .env.
type Config struct {
	// LISTEN_ADDR — где слушает Go-сервер (nginx проксирует сюда, D1).
	ListenAddr string `yaml:"LISTEN_ADDR"`
	// LEGACY_ADDR — Python upstream для неперенесённых маршрутов.
	LegacyAddr string `yaml:"LEGACY_ADDR"`
	// DATABASE_URL — search_path задаётся в DSN (options=-csearch_path%3D<schema>).
	DatabaseURL string `yaml:"DATABASE_URL"`
	// DB_POOL_MAX — верхняя граница pgxpool на процесс.
	PoolMaxConns int32 `yaml:"DB_POOL_MAX"`
	// SHUTDOWN_GRACE — строка-длительность ("15s", "1m"), разбор — ParseShutdownGrace.
	ShutdownGrace string `yaml:"SHUTDOWN_GRACE"`
	// PUBLIC_URL — внешний https-адрес: база для Origin-проверки.
	PublicURL string `yaml:"PUBLIC_URL"`
	// UPLOADS_PATH — каталог оригиналов документов.
	UploadsDir string `yaml:"UPLOADS_PATH"`
	// TELEGRAM_TOKEN — бот веб-приложения (config.py:73): Telegram-виджет входа, подпись легаси-куки
	// session (sha256("session:"+токен)), уведомления о входе. НЕ AELITA_TELEGRAM_TOKEN (бот дневника):
	// с ним легаси-куки Python не проходили проверку → 401 на /api/library/*.
	TelegramToken string `yaml:"TELEGRAM_TOKEN"`
	// ADMIN_PASSWORD_HASH — pbkdf2-sha256$iter$salt$hash; пусто = аварийный вход отключён.
	AdminPasswordHash string `yaml:"ADMIN_PASSWORD_HASH"`
	// ALLOWED_TG_IDS — платформенные владельцы (бутстрап без записи в users), через запятую.
	AllowedTgIDs string `yaml:"ALLOWED_TG_IDS"`
	// ACCT_DRAFT — воркер создаёт черновики проводок по распознанным документам.
	AcctDraft bool `yaml:"ACCT_DRAFT"`
	// OIDC_ISSUER / OIDC_CLIENT_ID / OIDC_REDIRECT_URI — вход через auth.dieza.net
	// (публичный OIDC-клиент, Authorization Code + PKCE). Пусто — вход через DIEZA выключен.
	OIDCIssuer      string `yaml:"OIDC_ISSUER"`
	OIDCClientID    string `yaml:"OIDC_CLIENT_ID"`
	OIDCRedirectURI string `yaml:"OIDC_REDIRECT_URI"`
	// OIDC_SIGNUP — новый DIEZA-аккаунт без привязки создаёт пользователя CRM (менеджер,
	// без фирм и разделов, как незнакомец из Telegram). Выключено — только /auth/oidc/link.
	OIDCSignup bool `yaml:"OIDC_SIGNUP"`
	// OIDC_ONLY — /login сразу отправляет на вход через DIEZA; виджет Telegram не показывается.
	OIDCOnly bool `yaml:"OIDC_ONLY"`
}

// Load собирает конфиг: дефолты → yaml (path может быть пустым) → .env → env.
func Load(path string) (Config, error) {
	c := Config{}
	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return c, fmt.Errorf("reading config file %s: %w", path, err)
		}
		if err := yaml.Unmarshal(data, &c); err != nil {
			return c, fmt.Errorf("parsing config file %s: %w", path, err)
		}
	}
	c.applyDefaults()
	// .env нужен только для локального запуска; systemd подставляет EnvironmentFile.
	if err := godotenv.Load(); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("godotenv: .env not loaded", "err", err)
	}
	if err := c.loadFromEnv(); err != nil {
		return c, fmt.Errorf("loading config from env: %w", err)
	}
	c.applyDefaults()
	return c, nil
}

func (c *Config) applyDefaults() {
	setDefault(&c.ListenAddr, "127.0.0.1:8139")
	setDefault(&c.LegacyAddr, "http://127.0.0.1:8137")
	setDefault(&c.PoolMaxConns, 10)
	setDefault(&c.ShutdownGrace, DefaultShutdownGrace.String())
	c.PublicURL = strings.TrimRight(c.PublicURL, "/")
}

// ParseShutdownGrace разбирает SHUTDOWN_GRACE: "" → DefaultShutdownGrace, иначе time.ParseDuration.
func (c Config) ParseShutdownGrace() (time.Duration, error) {
	if c.ShutdownGrace == "" {
		return DefaultShutdownGrace, nil
	}
	d, err := time.ParseDuration(c.ShutdownGrace)
	if err != nil {
		return 0, fmt.Errorf("SHUTDOWN_GRACE: %w", err)
	}
	return d, nil
}

// Validate проверяет обязательные значения; вызывается до старта процесса.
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

func setDefault[T comparable](v *T, def T) {
	var zero T
	if *v == zero {
		*v = def
	}
}

// loadFromEnv перекрывает поля yaml значениями env по тегу yaml (string, int, bool).
func (c *Config) loadFromEnv() error {
	v := reflect.ValueOf(c).Elem()
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		name := t.Field(i).Tag.Get("yaml")
		if name == "" {
			continue
		}
		raw, ok := os.LookupEnv(name)
		if !ok || raw == "" {
			continue
		}
		f := v.Field(i)
		switch f.Kind() {
		case reflect.String:
			f.SetString(raw)
		case reflect.Int32, reflect.Int64, reflect.Int:
			n, err := strconv.ParseInt(raw, 10, f.Type().Bits())
			if err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			f.SetInt(n)
		case reflect.Bool:
			b, err := strconv.ParseBool(raw)
			if err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			f.SetBool(b)
		}
	}
	return nil
}
