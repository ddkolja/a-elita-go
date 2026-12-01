package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// VerifyTelegramLogin проверяет подпись Telegram Login Widget (admin.py:775 check_telegram_auth)
// и свежесть auth_date (≤ TelegramTTL). Возвращает telegram-id пользователя.
func VerifyTelegramLogin(data url.Values, botToken string, now time.Time) (int64, error) {
	recv := data.Get("hash")
	if recv == "" {
		return 0, ErrBadSign
	}
	keys := make([]string, 0, len(data))
	for k := range data {
		if k != "hash" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	pairs := make([]string, 0, len(keys))
	for _, k := range keys {
		pairs = append(pairs, k+"="+data.Get(k))
	}
	secret := sha256.Sum256([]byte(botToken))
	mac := hmac.New(sha256.New, secret[:])
	mac.Write([]byte(strings.Join(pairs, "\n")))
	calc, _ := hex.DecodeString(recv)
	if !hmac.Equal(mac.Sum(nil), calc) {
		return 0, ErrBadSign
	}
	authDate, err := strconv.ParseInt(data.Get("auth_date"), 10, 64)
	if err != nil || now.Sub(time.Unix(authDate, 0)).Abs() > TelegramTTL {
		return 0, ErrStale
	}
	id, err := strconv.ParseInt(data.Get("id"), 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("auth: telegram id %q: %w", data.Get("id"), ErrBadSign)
	}
	return id, nil
}

// BotUsername возвращает username бота через getMe (main.py:55 в легаси).
func BotUsername(ctx context.Context, botToken string) (string, error) {
	if botToken == "" {
		return "", errors.New("auth: telegram token is empty")
	}
	var out struct {
		OK     bool `json:"ok"`
		Result struct {
			Username string `json:"username"`
		} `json:"result"`
	}
	if err := tgGet(ctx, botToken, "getMe", nil, &out); err != nil {
		return "", fmt.Errorf("auth: getMe: %w", err)
	}
	if !out.OK || out.Result.Username == "" {
		return "", errors.New("auth: getMe: empty username")
	}
	return out.Result.Username, nil
}
