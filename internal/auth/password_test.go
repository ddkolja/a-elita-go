package auth

import (
	"strings"
	"testing"
)

func TestPassword_RoundTrip(t *testing.T) {
	h, err := HashPassword("s3cret-пароль")
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(h, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" || parts[1] != "600000" {
		t.Fatalf("format: %s", h)
	}
	if err := VerifyPassword(h, "s3cret-пароль"); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if err := VerifyPassword(h, "wrong"); err != ErrUnauthorized {
		t.Fatalf("wrong password: %v", err)
	}
	h2, _ := HashPassword("s3cret-пароль")
	if h2 == h {
		t.Fatal("salt must be random: two hashes equal")
	}
}

func TestPassword_DisabledAndMalformed(t *testing.T) {
	if err := VerifyPassword("", "x"); err != ErrDisabled {
		t.Fatalf("empty: %v", err)
	}
	for _, bad := range []string{"plain", "md5$1$a$b", "pbkdf2-sha256$10$a$b", "pbkdf2-sha256$600000$!!!$bbb", "pbkdf2-sha256$600000$aaa$!!!"} {
		if err := VerifyPassword(bad, "x"); err == nil || err == ErrUnauthorized {
			t.Fatalf("%q: %v", bad, err)
		}
	}
}
