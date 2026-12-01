package auth

import (
	"context"
	"net/url"
	"testing"
	"time"
)

// Векторы сгенерированы Python-кодом легаси (hashlib/hmac) — admin.py:775 и config.py:54.
const (
	testToken = "123456:TEST-TOKEN"
)

func tgValues() url.Values {
	return url.Values{
		"id": {"123456789"}, "first_name": {"Тест"}, "last_name": {"User"}, "username": {"testuser"},
		"photo_url": {"https://t.me/i/userpic/320/abc.jpg"}, "auth_date": {"1900000000"},
		"hash": {"1a930f93654d7c3da975723ed0e3f2b2d12e2dfe4938a5102b23dac41618f44c"},
	}
}

func TestVerifyTelegramLogin_ValidVector(t *testing.T) {
	id, err := VerifyTelegramLogin(tgValues(), testToken, time.Unix(1900000000, 0))
	if err != nil || id != 123456789 {
		t.Fatalf("id=%d err=%v", id, err)
	}
}

func TestVerifyTelegramLogin_Tampered(t *testing.T) {
	v := tgValues()
	v.Set("id", "999")
	if _, err := VerifyTelegramLogin(v, testToken, time.Unix(1900000000, 0)); err != ErrBadSign {
		t.Fatalf("want ErrBadSign, got %v", err)
	}
	v = tgValues()
	v.Set("hash", "")
	if _, err := VerifyTelegramLogin(v, testToken, time.Unix(1900000000, 0)); err != ErrBadSign {
		t.Fatalf("no hash: want ErrBadSign, got %v", err)
	}
}

func TestVerifyTelegramLogin_Stale(t *testing.T) {
	now := time.Unix(1900000000, 0).Add(TelegramTTL + time.Minute)
	if _, err := VerifyTelegramLogin(tgValues(), testToken, now); err != ErrStale {
		t.Fatalf("want ErrStale, got %v", err)
	}
	// подпись другого бота не проходит
	if _, err := VerifyTelegramLogin(tgValues(), "1:OTHER", time.Unix(1900000000, 0)); err != ErrBadSign {
		t.Fatalf("other token: want ErrBadSign, got %v", err)
	}
}

func TestBotUsername(t *testing.T) {
	old := BotAPIBase
	defer func() { BotAPIBase = old }()
	BotAPIBase = srv(t, `{"ok":true,"result":{"username":"aelita_bot"}}`)
	name, err := BotUsername(context.Background(), testToken)
	if err != nil || name != "aelita_bot" {
		t.Fatalf("name=%q err=%v", name, err)
	}
	BotAPIBase = srv(t, `{"ok":false,"description":"Unauthorized"}`)
	if _, err := BotUsername(context.Background(), testToken); err == nil {
		t.Fatal("want error on ok=false")
	}
}
