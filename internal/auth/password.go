package auth

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Формат хэша аварийного пароля: pbkdf2-sha256$<iter>$<salt b64>$<hash b64>.
// В легаси ADMIN_PASSWORD хранился открытым текстом (config.py:85) — здесь только хэш.

const pbkdf2Iter = 600_000

// HashPassword вычисляет хэш для ADMIN_PASSWORD_HASH (утилита: go run ./cmd/hashpw).
func HashPassword(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("auth: salt: %w", err)
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, pbkdf2Iter, 32)
	if err != nil {
		return "", fmt.Errorf("auth: pbkdf2: %w", err)
	}
	return fmt.Sprintf("pbkdf2-sha256$%d$%s$%s", pbkdf2Iter,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key)), nil
}

// VerifyPassword проверяет пароль; пустой хэш — вход отключён (ErrDisabled).
// Сравнение за постоянное время (subtle.ConstantTimeCompare).
func VerifyPassword(stored, password string) error {
	if stored == "" {
		return ErrDisabled
	}
	parts := strings.Split(stored, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" {
		return errors.New("auth: malformed password hash")
	}
	iter, err := strconv.Atoi(parts[1])
	if err != nil || iter < 1000 {
		return errors.New("auth: malformed password hash iterations")
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil {
		return errors.New("auth: malformed password hash salt")
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil {
		return errors.New("auth: malformed password hash digest")
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, iter, len(want))
	if err != nil {
		return fmt.Errorf("auth: pbkdf2: %w", err)
	}
	if subtle.ConstantTimeCompare(got, want) != 1 {
		return ErrUnauthorized
	}
	return nil
}
