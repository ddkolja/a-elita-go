package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

type stubNotifier struct{ calls []string }

func (n *stubNotifier) Login(_ context.Context, u *User, uname string, first bool) {
	n.calls = append(n.calls, u.Name+"|"+uname+"|"+map[bool]string{true: "first", false: "again"}[first])
}

func newSvc(st *StubStore, allowed ...int64) (*Service, *stubNotifier) {
	n := &stubNotifier{}
	s := New(st, n, Options{BotToken: testToken, AllowedTgIDs: allowed})
	return s, n
}

func tg(t *testing.T, id int64, username string) url.Values {
	t.Helper()
	v := url.Values{"id": {itoa(id)}, "auth_date": {itoa(time.Now().Unix())}, "first_name": {"Иван"}, "last_name": {"Петров"}}
	if username != "" {
		v.Set("username", username)
	}
	v.Set("hash", signForTest(v, testToken))
	return v
}

func itoa(i int64) string { return strconv.FormatInt(i, 10) }

func intp(i int64) *int64 { return &i }

func TestLogin_ExistingEnabledUser(t *testing.T) {
	st := NewStubStore()
	st.Users[7] = &User{ID: 7, TgID: intp(42), Name: "Менеджер", Role: "manager", Enabled: true}
	s, n := newSvc(st)
	p, tok, err := s.Login(context.Background(), tg(t, 42, "m"))
	if err != nil {
		t.Fatal(err)
	}
	if p.Role != "manager" || p.UserID == nil || *p.UserID != 7 || p.SuperAdmin {
		t.Fatalf("principal %+v", p)
	}
	if len(st.Sessions) != 1 {
		t.Fatal("session not created")
	}
	if _, ok := st.Sessions[tok]; ok {
		t.Fatal("raw token must not be stored; only its hash")
	}
	if _, ok := st.Sessions[HashToken(tok)]; !ok {
		t.Fatal("token hash not found")
	}
	if len(n.calls) != 1 || n.calls[0] != "Менеджер|m|again" {
		t.Fatalf("notifier: %v", n.calls)
	}
}

func TestLogin_UsernameMatchBackfillsTgID(t *testing.T) {
	st := NewStubStore()
	st.Users[3] = &User{ID: 3, Username: strp("Masha"), Name: "Маша", Role: "manager", Enabled: true} // tg_id NULL
	s, _ := newSvc(st)
	p, _, err := s.Login(context.Background(), tg(t, 777, "Masha"))
	if err != nil {
		t.Fatal(err)
	}
	if *p.UserID != 3 || st.Users[3].TgID == nil || *st.Users[3].TgID != 777 {
		t.Fatalf("backfill failed: %+v / %+v", p, st.Users[3])
	}
}

func TestLogin_DisabledUserDenied(t *testing.T) {
	st := NewStubStore()
	st.Users[5] = &User{ID: 5, TgID: intp(5), Name: "X", Role: "manager", Enabled: false}
	s, n := newSvc(st)
	_, _, err := s.Login(context.Background(), tg(t, 5, "x"))
	if !errors.Is(err, ErrDenied) {
		t.Fatalf("want ErrDenied, got %v", err)
	}
	if len(n.calls) != 0 || len(st.Sessions) != 0 {
		t.Fatal("no side effects expected")
	}
}

func TestLogin_AllowedPlatformOwnerWithoutRow(t *testing.T) {
	st := NewStubStore()
	s, n := newSvc(st, 1)
	p, _, err := s.Login(context.Background(), tg(t, 1, "owner"))
	if err != nil {
		t.Fatal(err)
	}
	if p.Role != "owner" || !p.SuperAdmin || p.UserID != nil {
		t.Fatalf("principal %+v", p)
	}
	if len(st.Users) != 0 || len(n.calls) != 0 {
		t.Fatal("owner must not be auto-created or notified")
	}
}

func TestLogin_FirstTimeCreatesManager(t *testing.T) {
	st := NewStubStore()
	s, n := newSvc(st)
	p, _, err := s.Login(context.Background(), tg(t, 999, "newbie"))
	if err != nil {
		t.Fatal(err)
	}
	if p.Role != "manager" || p.UserID == nil {
		t.Fatalf("principal %+v", p)
	}
	u := st.Users[*p.UserID]
	if u.Name != "Иван Петров" || *u.TgID != 999 || *u.Username != "newbie" || u.TenantID == nil || *u.TenantID != 1 {
		t.Fatalf("created user %+v", u)
	}
	if len(n.calls) != 1 || n.calls[0] != "Иван Петров|newbie|first" {
		t.Fatalf("notifier: %v", n.calls)
	}
}

func TestLogin_FirstUserNameFallbacks(t *testing.T) {
	st := NewStubStore()
	s, _ := newSvc(st)
	v := url.Values{"id": {"5"}, "auth_date": {itoa(time.Now().Unix())}, "username": {"handle"}}
	v.Set("hash", signForTest(v, testToken))
	p, _, err := s.Login(context.Background(), v)
	if err != nil {
		t.Fatal(err)
	}
	if st.Users[*p.UserID].Name != "@handle" {
		t.Fatalf("name: %q", st.Users[*p.UserID].Name)
	}
	v = url.Values{"id": {"6"}, "auth_date": {itoa(time.Now().Unix())}}
	v.Set("hash", signForTest(v, testToken))
	p, _, _ = s.Login(context.Background(), v)
	if st.Users[*p.UserID].Name != "Telegram 6" {
		t.Fatalf("name: %q", st.Users[*p.UserID].Name)
	}
}

func TestAuthenticate_RevokeAndSlide(t *testing.T) {
	st := NewStubStore()
	st.Users[7] = &User{ID: 7, TgID: intp(42), Name: "M", Role: "manager", Enabled: true}
	s, _ := newSvc(st)
	_, tok, _ := s.Login(context.Background(), tg(t, 42, "m"))

	// bogus — не серверная сессия и не легаси-кука Python → unauthorized
	if _, _, err := s.Authenticate(context.Background(), "bogus"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("bogus: %v", err)
	}
	if _, _, err := s.Authenticate(context.Background(), ""); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("empty: %v", err)
	}
	p, ext, err := s.Authenticate(context.Background(), tok)
	if err != nil || p.TgID != 42 || ext {
		t.Fatalf("p=%+v ext=%v err=%v", p, ext, err)
	}
	// осталось < SlideBelow → продление
	for _, sess := range st.Sessions {
		sess.ExpiresAt = time.Now().Add(time.Hour)
		id := sess.ID
		_, ext, err = s.Authenticate(context.Background(), tok)
		if err != nil || !ext || len(st.Extended) != 1 || st.Extended[0] != id {
			t.Fatalf("slide: ext=%v err=%v %v", ext, err, st.Extended)
		}
	}
	// пользователь выключен после входа → 401
	st.Users[7].Enabled = false
	if _, _, err := s.Authenticate(context.Background(), tok); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("disabled after login: %v", err)
	}
	st.Users[7].Enabled = true
	// logout отзывает
	if err := s.Logout(context.Background(), tok); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Authenticate(context.Background(), tok); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("after logout: %v", err)
	}
	if err := s.Logout(context.Background(), "unknown"); err != nil {
		t.Fatalf("logout unknown token must be a no-op: %v", err)
	}
}

func TestEmergencyLogin(t *testing.T) {
	st := NewStubStore()
	s, _ := New(st, nil, Options{BotToken: testToken}), (*stubNotifier)(nil)
	if _, _, err := s.EmergencyLogin(context.Background(), "admin", "x"); !errors.Is(err, ErrDisabled) {
		t.Fatalf("no hash: %v", err)
	}
	h, _ := HashPassword("pw")
	s = New(st, nil, Options{BotToken: testToken, AdminPasswordHash: h})
	if _, _, err := s.EmergencyLogin(context.Background(), "root", "pw"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("wrong user: %v", err)
	}
	if _, _, err := s.EmergencyLogin(context.Background(), "admin", "nope"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("wrong pass: %v", err)
	}
	p, tok, err := s.EmergencyLogin(context.Background(), "admin", "pw")
	if err != nil || !p.SuperAdmin || tok == "" {
		t.Fatalf("p=%+v err=%v", p, err)
	}
}

func strp(s string) *string { return &s }

// signForTest — подпись Widget тем же алгоритмом, что и в VerifyTelegramLogin, но
// написана здесь отдельно (сортировка + strings.Join), чтобы тест проверял и формат.
func signForTest(v url.Values, token string) string {
	keys := make([]string, 0, len(v))
	for k := range v {
		if k != "hash" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	pairs := make([]string, 0, len(keys))
	for _, k := range keys {
		pairs = append(pairs, k+"="+v.Get(k))
	}
	secret := sha256.Sum256([]byte(token))
	m := hmac.New(sha256.New, secret[:])
	m.Write([]byte(strings.Join(pairs, "\n")))
	return hex.EncodeToString(m.Sum(nil))
}
