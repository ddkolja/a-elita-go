package web

import (
	"strings"
	"testing"
)

func TestRenderLogin(t *testing.T) {
	s, err := Render("login.html", map[string]string{"__BOT__": "bot", "__ERR__": "", "%%BRAND%%": "X"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(s, "<!DOCTYPE html>") || !strings.Contains(s, `data-auth-url="/auth/telegram"`) {
		t.Fatal("login page must be the verbatim legacy LOGIN_PAGE")
	}
	for _, ph := range []string{"__BOT__", "__ERR__", "%%BRAND%%", "%%SESSION_TOKEN%%"} {
		if strings.Contains(s, ph) {
			t.Errorf("placeholder %s left", ph)
		}
	}
	if _, err := Render("nope.html", nil); err == nil {
		t.Error("missing page must error")
	}
}
