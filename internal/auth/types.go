// Package auth — вход и серверные сессии A-Elita: Telegram Login Widget,
// аварийный вход по паролю, отзываемые сессии в PostgreSQL и мост к куке легаси-Python.
package auth

import (
	"errors"
	"time"
)

// Ошибки домена: обёртка через %w, текст — для лога, не для пользователя.
var (
	ErrNotFound     = errors.New("auth: not found")
	ErrUnauthorized = errors.New("auth: unauthorized")
	ErrDisabled     = errors.New("auth: emergency login disabled")
	ErrBadSign      = errors.New("auth: telegram signature mismatch")
	ErrStale        = errors.New("auth: telegram auth_date expired")
	ErrDenied       = errors.New("auth: login denied")
)

const (
	// SessionTTL — срок жизни сессии; SlideBelow — остаток, при котором она продлевается.
	SessionTTL = 7 * 24 * time.Hour
	SlideBelow = 72 * time.Hour
	// CookieName — кука Go-сессии (куку `session` легаси-Python трогаем только в legacy_cookie.go).
	CookieName = "ael_session"
	// TelegramTTL — допустимый возраст auth_date (admin.py:1312 — сутки).
	TelegramTTL = 24 * time.Hour
)

// User — строка users, как её видит легаси (enabled bigint 0/1 → bool).
type User struct {
	ID       int64
	TgID     *int64
	Username *string
	Name     string
	Role     string
	Enabled  bool
	TenantID *int64
	Perms    string
	FirmIDs  string
}

// Session — серверная сессия (токен в базе хранится только хэшем).
type Session struct {
	ID        string
	TgID      int64
	UserID    *int64
	TokenHash string
	CreatedAt time.Time
	ExpiresAt time.Time
	RevokedAt *time.Time
}

// Tenant — минимум полей tenants, нужный для входа.
type Tenant struct {
	ID      int64
	OwnerTg *int64
}
