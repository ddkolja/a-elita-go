package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func user42(st *StubStore) {
	st.Users[7] = &User{ID: 7, TgID: intp(42), Name: "M", Role: "manager", Enabled: true}
}

func guarded(st *StubStore, origin string) http.Handler {
	s, _ := newSvc(st)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/probe", func(w http.ResponseWriter, r *http.Request) {
		p, _ := FromContext(r.Context())
		_, _ = w.Write([]byte(p.Name))
	})
	mux.HandleFunc("POST /api/probe", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	return Middleware{Svc: s, PublicURL: origin}.Require(mux)
}

func TestRequire_NoSession401(t *testing.T) {
	st := NewStubStore()
	r := httptest.NewRequest(http.MethodGet, "/api/probe", nil)
	w := httptest.NewRecorder()
	guarded(st, "https://a").ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "Требуется вход") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

func TestRequire_CookieAndBearer(t *testing.T) {
	st := NewStubStore()
	user42(st)
	s, _ := newSvc(st)
	_, tok, _ := s.Login(context.Background(), tg(t, 42, "m"))
	h := guarded(st, "https://a")

	r := httptest.NewRequest(http.MethodGet, "/api/probe", nil)
	r.AddCookie(&http.Cookie{Name: CookieName, Value: tok})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK || w.Body.String() != "M" {
		t.Fatalf("cookie: %d %q", w.Code, w.Body.String())
	}

	r = httptest.NewRequest(http.MethodGet, "/api/probe", nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK || w.Body.String() != "M" {
		t.Fatalf("bearer: %d %q", w.Code, w.Body.String())
	}
}

func TestRequire_OriginCheckOnMutations(t *testing.T) {
	st := NewStubStore()
	user42(st)
	s, _ := newSvc(st)
	_, tok, _ := s.Login(context.Background(), tg(t, 42, "m"))
	h := guarded(st, "https://a-elita.dieza.net")
	for _, tc := range []struct {
		method, origin string
		code           int
	}{
		{http.MethodPost, "https://evil.example", http.StatusForbidden},
		{http.MethodPost, "https://a-elita.dieza.net", http.StatusNoContent},
		{http.MethodPost, "", http.StatusNoContent}, // curl без Origin — разрешено, как раньше
		{http.MethodDelete, "https://evil.example", http.StatusForbidden},
		{http.MethodGet, "https://evil.example", http.StatusOK}, // Origin не проверяем для GET
	} {
		r := httptest.NewRequest(tc.method, "/api/probe", nil)
		r.AddCookie(&http.Cookie{Name: CookieName, Value: tok})
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.code {
			t.Errorf("%s origin=%q: got %d want %d", tc.method, tc.origin, w.Code, tc.code)
		}
	}
}

func TestRequire_SlidingRefreshesCookieOnGet(t *testing.T) {
	st := NewStubStore()
	user42(st)
	s, _ := newSvc(st)
	_, tok, _ := s.Login(context.Background(), tg(t, 42, "m"))
	for _, sess := range st.Sessions {
		sess.ExpiresAt = timeNow().Add(time.Hour)
	}
	h := guarded(st, "https://a")
	r := httptest.NewRequest(http.MethodGet, "/api/probe", nil)
	r.AddCookie(&http.Cookie{Name: CookieName, Value: tok})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	found := false
	for _, c := range w.Result().Cookies() {
		if c.Name == CookieName && c.Value == tok && c.HttpOnly {
			found = true
		}
	}
	if !found {
		t.Fatalf("cookie not refreshed: %v", w.Result().Cookies())
	}
}

func TestRequirePage_NoSessionBrowserRedirectsToLogin(t *testing.T) {
	st := NewStubStore()
	s, _ := newSvc(st)
	h := Middleware{Svc: s}.RequirePage(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))

	r := httptest.NewRequest(http.MethodGet, "/documents", nil)
	r.Header.Set("Accept", "text/html,application/xhtml+xml")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" {
		t.Fatalf("browser: %d %q", w.Code, w.Header().Get("Location"))
	}

	r = httptest.NewRequest(http.MethodGet, "/documents", nil) // fetch/клиент без Accept: text/html
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("api client: %d", w.Code)
	}
}
