package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"time"
)

// Мост к куке легаси-Python: пока живы проксируемые маршруты, Python проверяет
// свою HMAC-куку `session` (admin.py:784 sign_session / :832 verify_session).
// Go при входе ставит точно такую же куку — байт-в-байт тот же формат.

// LegacyTTL — SESSION_DAYS = 180 (admin.py:52).
const LegacyTTL = 180 * 24 * time.Hour

// LegacyCookieName — имя куки легаси (COOKIE в admin.py).
const LegacyCookieName = "session"

// LegacySecret — s.session_secret: sha256("session:" + TELEGRAM_TOKEN) (config.py:54).
func LegacySecret(botToken string) []byte {
	h := sha256.New()
	h.Write([]byte("session:"))
	h.Write([]byte(botToken))
	return h.Sum(nil)
}

// SignLegacySession — sign_session(uid, secret): "uid.exp.sig".
func SignLegacySession(uid int64, secret []byte, now time.Time) string {
	msg := strconv.FormatInt(uid, 10) + "." + strconv.FormatInt(now.Add(LegacyTTL).Unix(), 10)
	return msg + "." + hex.EncodeToString(legacyMAC(secret, msg))
}

// VerifyLegacySession — verify_session: uid или 0, если подпись битая/протухла.
func VerifyLegacySession(cookie string, secret []byte, now time.Time) int64 {
	parts := strings.Split(cookie, ".")
	if len(parts) != 3 {
		return 0
	}
	uid, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return 0
	}
	exp, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || exp < now.Unix() {
		return 0
	}
	sig, err := hex.DecodeString(parts[2])
	if err != nil || !hmac.Equal(legacyMAC(secret, parts[0]+"."+parts[1]), sig) {
		return 0
	}
	return uid
}

func legacyMAC(secret []byte, msg string) []byte {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(msg))
	return m.Sum(nil)
}
