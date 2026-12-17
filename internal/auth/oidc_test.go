package auth

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// fakeOIDC — минимальный OIDC-провайдер для тестов: discovery, JWKS и token-эндпоинт
// (RS256 id_token с aud=client_id, iss=issuer, nonce из поля nonce).
type fakeOIDC struct {
	srv     *httptest.Server
	key     *rsa.PrivateKey
	kid     string
	issuer  string
	nonce   string
	sub     string
	email   string
	name    string
	badAud  bool
	expired bool
	lastVer string // code_verifier, пришедший на /token
}

func newFakeOIDC(t *testing.T) *fakeOIDC {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa key: %v", err)
	}
	f := &fakeOIDC{key: key, kid: "test-kid", sub: "sub-1", email: "user@dieza.net", name: "Тест"}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                 f.issuer,
			"authorization_endpoint": f.srv.URL + "/authorize",
			"token_endpoint":         f.srv.URL + "/token",
			"jwks_uri":               f.srv.URL + "/keys",
			"end_session_endpoint":   f.srv.URL + "/end_session",
		})
	})
	mux.HandleFunc("GET /keys", func(w http.ResponseWriter, _ *http.Request) {
		pub := f.key.PublicKey
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{{
			"kty": "RSA", "kid": f.kid, "alg": "RS256", "use": "sig",
			"n": base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
		}}})
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		f.lastVer = r.Form.Get("code_verifier")
		if r.Form.Get("code") != "good" {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"id_token": f.signIDToken(t)})
	})
	f.srv = httptest.NewServer(mux)
	f.issuer = f.srv.URL
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeOIDC) signIDToken(t *testing.T) string {
	t.Helper()
	hdr, _ := json.Marshal(map[string]any{"alg": "RS256", "typ": "JWT", "kid": f.kid})
	claims := map[string]any{
		"iss": f.issuer, "sub": f.sub, "aud": "crm", "nonce": f.nonce,
		"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(),
		"email": f.email, "name": f.name,
	}
	if f.badAud {
		claims["aud"] = "other"
	}
	if f.expired {
		claims["exp"] = time.Now().Add(-time.Hour).Unix()
	}
	cb, _ := json.Marshal(claims)
	unsigned := base64.RawURLEncoding.EncodeToString(hdr) + "." + base64.RawURLEncoding.EncodeToString(cb)
	digest := sha256.Sum256([]byte(unsigned))
	sig, err := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func (f *fakeOIDC) provider() *OIDCProvider {
	return NewOIDCProvider(OIDCConfig{Issuer: f.issuer, ClientID: "crm", RedirectURI: "https://a-elita.example/auth/oidc/callback"})
}

func TestOIDCAuthURLExchangeAndVerify(t *testing.T) {
	f := newFakeOIDC(t)
	p := f.provider()
	ctx := context.Background()

	u, err := p.AuthURL(ctx, "st-1", "no-1", "ver-1")
	if err != nil {
		t.Fatalf("AuthURL: %v", err)
	}
	parsed, err := url.Parse(u)
	if err != nil {
		t.Fatalf("AuthURL parse: %v", err)
	}
	q := parsed.Query()
	if parsed.Path != "/authorize" || q.Get("client_id") != "crm" || q.Get("state") != "st-1" || q.Get("nonce") != "no-1" ||
		q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("redirect_uri") != "https://a-elita.example/auth/oidc/callback" {
		t.Fatalf("authorize URL: %s", u)
	}
	if q.Get("code_challenge") != pkceChallenge("ver-1") {
		t.Fatalf("code_challenge != S256(verifier)")
	}

	f.nonce = "no-1"
	raw, err := p.Exchange(ctx, "good", "ver-1")
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if f.lastVer != "ver-1" {
		t.Fatalf("code_verifier = %q", f.lastVer)
	}
	c, err := p.VerifyIDToken(ctx, raw, "no-1")
	if err != nil {
		t.Fatalf("VerifyIDToken: %v", err)
	}
	if c.Subject != "sub-1" || c.Email != "user@dieza.net" || c.Name != "Тест" || c.Issuer != f.issuer {
		t.Fatalf("claims: %+v", c)
	}

	if _, err := p.Exchange(ctx, "bad", "ver-1"); err == nil {
		t.Fatal("Exchange(bad code) = nil error")
	}
}

func TestOIDCVerifyRejectsBadTokens(t *testing.T) {
	f := newFakeOIDC(t)
	p := f.provider()
	ctx := context.Background()
	f.nonce = "no-1"

	cases := []struct {
		name    string
		mutate  func()
		nonce   string
		tamper  bool
		wantErr bool
	}{
		{"ok", func() {}, "no-1", false, false},
		{"wrong nonce", func() {}, "no-2", false, true},
		{"wrong aud", func() { f.badAud = true }, "no-1", false, true},
		{"expired", func() { f.expired = true }, "no-1", false, true},
		{"tampered payload", func() {}, "no-1", true, true},
		{"empty nonce", func() {}, "", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f.badAud, f.expired = false, false
			tc.mutate()
			raw := f.signIDToken(t)
			if tc.tamper {
				parts := strings.Split(raw, ".")
				parts[1] = base64.RawURLEncoding.EncodeToString([]byte(`{"iss":"` + f.issuer + `","sub":"hacker","aud":"crm","nonce":"no-1","exp":9999999999}`))
				raw = strings.Join(parts, ".")
			}
			_, err := p.VerifyIDToken(ctx, raw, tc.nonce)
			if tc.wantErr && err == nil {
				t.Fatal("expected error, got nil")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestDecodeOIDCStateRejectsTamperedAndExpired(t *testing.T) {
	secret := []byte("01234567890123456789012345678901")
	now := time.Now()
	cv, err := encodeOIDCState(oidcState{State: "s", Nonce: "n", Verifier: "v", Exp: now.Add(time.Minute).Unix()}, secret)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	st, err := decodeOIDCState(cv, secret, now)
	if err != nil || st.State != "s" || st.Verifier != "v" {
		t.Fatalf("decode: %+v err=%v", st, err)
	}
	if _, err := decodeOIDCState(cv, []byte("another-secret-another-secret-32"), now); err == nil {
		t.Fatal("tampered secret accepted")
	}
	if _, err := decodeOIDCState(cv[:len(cv)-2]+"xx", secret, now); err == nil {
		t.Fatal("tampered signature accepted")
	}
	expired, _ := encodeOIDCState(oidcState{State: "s", Nonce: "n", Verifier: "v", Exp: now.Add(-time.Second).Unix()}, secret)
	if _, err := decodeOIDCState(expired, secret, now); err == nil {
		t.Fatal("expired state accepted")
	}
}

// oidcEnv — стенд хендлеров с фейковым провайдером и StubStore.
type oidcEnv struct {
	f     *fakeOIDC
	store *StubStore
	svc   *Service
	h     Handlers
	mux   *http.ServeMux
}

func newOIDCEnv(t *testing.T) *oidcEnv {
	t.Helper()
	f := newFakeOIDC(t)
	store := NewStubStore()
	tg := int64(777)
	store.Users[1] = &User{ID: 1, TgID: &tg, Name: "Николай", Role: "owner", Enabled: true}
	svc := New(store, nil, Options{})
	h := Handlers{
		Svc: svc, LegacySecret: LegacySecret("test-bot-token"), SecureCookie: false, OIDC: f.provider(),
		BotUsername: func(context.Context) string { return "testbot" },
		SystemName:  func(context.Context) string { return "CRM" },
	}
	mux := http.NewServeMux()
	h.Routes(mux)
	return &oidcEnv{f: f, store: store, svc: svc, h: h, mux: mux}
}

func doReq(mux *http.ServeMux, method, target string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func cookieOf(rec *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// beginOIDC — прогон /auth/oidc/begin и возврат state, nonce, verifier из state-куки.
func (e *oidcEnv) beginOIDC(t *testing.T, query string, cookies ...*http.Cookie) (state, nonce, verifier string, stateCookie *http.Cookie) {
	t.Helper()
	rec := doReq(e.mux, http.MethodGet, "/auth/oidc/begin"+query, cookies...)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("begin: HTTP %d", rec.Code)
	}
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatalf("begin location: %v", err)
	}
	if !strings.HasPrefix(loc.String(), e.f.srv.URL+"/authorize?") {
		t.Fatalf("begin location = %q", loc)
	}
	q := loc.Query()
	sc := cookieOf(rec, OIDCStateCookieName)
	if sc == nil {
		t.Fatal("нет cookie состояния oidc")
	}
	st, err := decodeOIDCState(sc.Value, e.h.LegacySecret, time.Now())
	if err != nil {
		t.Fatalf("state cookie: %v", err)
	}
	if st.State != q.Get("state") || st.Nonce != q.Get("nonce") || q.Get("code_challenge") != pkceChallenge(st.Verifier) {
		t.Fatalf("state cookie не совпадает с authorize-запросом: %+v vs %s", st, q)
	}
	return q.Get("state"), q.Get("nonce"), st.Verifier, sc
}

func TestOIDCLoginNotLinkedThenSuccess(t *testing.T) {
	e := newOIDCEnv(t)
	state, nonce, _, sc := e.beginOIDC(t, "")
	e.f.nonce = nonce
	e.f.sub = "sub-1"

	// 1. Identity ещё не привязана → /login?e=nolink, сессии нет.
	rec := doReq(e.mux, http.MethodGet, "/auth/oidc/callback?code=good&state="+url.QueryEscape(state), sc)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login?e=nolink" {
		t.Fatalf("not linked: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if len(e.store.Sessions) != 0 {
		t.Fatalf("сессия создана без привязки")
	}

	// 2. Привязали (issuer normalised) → вход: 303 / + ael_session + legacy session.
	iss := strings.TrimRight(e.f.issuer, "/")
	if err := e.store.OIDCIdentityUpsertTG(context.Background(), &OIDCIdentity{Issuer: iss, Subject: "sub-1", TgID: 777, Email: e.f.email}); err != nil {
		t.Fatalf("link: %v", err)
	}
	state, nonce, _, sc = e.beginOIDC(t, "")
	e.f.nonce = nonce
	rec = doReq(e.mux, http.MethodGet, "/auth/oidc/callback?code=good&state="+url.QueryEscape(state), sc)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("login: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	sc2 := cookieOf(rec, CookieName)
	if sc2 == nil || sc2.Value == "" {
		t.Fatal("нет cookie сессии ael_session")
	}
	if lc := cookieOf(rec, LegacyCookieName); lc == nil || lc.Value == "" {
		t.Fatal("нет legacy-куки session")
	}
	p, _, err := e.svc.Authenticate(context.Background(), sc2.Value)
	if err != nil || p.TgID != 777 || p.Role != "owner" {
		t.Fatalf("Authenticate: %+v err=%v", p, err)
	}
	if clr := cookieOf(rec, OIDCStateCookieName); clr == nil || clr.MaxAge >= 0 {
		t.Fatalf("state cookie не очищена: %+v", clr)
	}
}

func TestOIDCCallbackRejectsBadState(t *testing.T) {
	e := newOIDCEnv(t)
	_, _, _, sc := e.beginOIDC(t, "")
	e.f.nonce = "n"

	// Подменённый state в запросе.
	rec := doReq(e.mux, http.MethodGet, "/auth/oidc/callback?code=good&state=other", sc)
	if rec.Header().Get("Location") != "/login?e=oidc" {
		t.Fatalf("state mismatch: %q", rec.Header().Get("Location"))
	}
	// Нет cookie состояния.
	rec = doReq(e.mux, http.MethodGet, "/auth/oidc/callback?code=good&state=other")
	if rec.Header().Get("Location") != "/login?e=oidc" {
		t.Fatalf("no state cookie: %q", rec.Header().Get("Location"))
	}
	// Ошибка провайдера.
	rec = doReq(e.mux, http.MethodGet, "/auth/oidc/callback?error=access_denied", sc)
	if rec.Header().Get("Location") != "/login?e=oidc" {
		t.Fatalf("provider error: %q", rec.Header().Get("Location"))
	}
}

func TestOIDCLinkBindsCurrentSession(t *testing.T) {
	e := newOIDCEnv(t)
	ctx := context.Background()
	tok, err := e.svc.createSession(ctx, &Principal{TgID: 777, Role: "owner"})
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	sessCookie := &http.Cookie{Name: CookieName, Value: tok}

	// 1. Без сессии link не начинается.
	rec := doReq(e.mux, http.MethodGet, "/auth/oidc/begin?link=1")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("link без сессии: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	// 2. С сессией: begin → callback → identity привязана к 777.
	state, nonce, _, sc := e.beginOIDC(t, "?link=1", sessCookie)
	e.f.nonce = nonce
	e.f.sub = "sub-linked"
	rec = doReq(e.mux, http.MethodGet, "/auth/oidc/callback?code=good&state="+url.QueryEscape(state), sc)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("link callback: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	id, err := e.store.OIDCIdentityBySubject(ctx, strings.TrimRight(e.f.issuer, "/"), "sub-linked")
	if err != nil || id.TgID != 777 {
		t.Fatalf("identity: %+v err=%v", id, err)
	}
	// 3. Чужой subject → taken.
	other := int64(888)
	e.store.Users[2] = &User{ID: 2, TgID: &other, Name: "Другой", Role: "manager", Enabled: true}
	tok2, _ := e.svc.createSession(ctx, &Principal{TgID: 888, Role: "manager"})
	state, nonce, _, sc = e.beginOIDC(t, "?link=1", &http.Cookie{Name: CookieName, Value: tok2})
	e.f.nonce = nonce
	e.f.sub = "sub-linked"
	rec = doReq(e.mux, http.MethodGet, "/auth/oidc/callback?code=good&state="+url.QueryEscape(state), sc)
	if rec.Header().Get("Location") != "/login?e=taken" {
		t.Fatalf("чужой subject: %q", rec.Header().Get("Location"))
	}
}

func TestLoginPageShowsOIDCButton(t *testing.T) {
	e := newOIDCEnv(t)
	rec := doReq(e.mux, http.MethodGet, "/login")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `href="/auth/oidc/begin"`) {
		t.Fatalf("кнопки DIEZA нет на /login: %d", rec.Code)
	}
	e2 := newOIDCEnv(t)
	e2.h.OIDC = nil
	mux2 := http.NewServeMux()
	e2.h.Routes(mux2)
	rec = doReq(mux2, http.MethodGet, "/login")
	if strings.Contains(rec.Body.String(), "/auth/oidc/begin") {
		t.Fatal("кнопка DIEZA при выключенном OIDC")
	}
}

func TestOIDCStateCookieWrongSecretRejected(t *testing.T) {
	e := newOIDCEnv(t)
	state, _, _, sc := e.beginOIDC(t, "")
	e.h.LegacySecret = []byte("другой-секрет-длиной-больше-32-байт!")
	e.f.nonce = "n"
	rec := doReq(e.mux, http.MethodGet, "/auth/oidc/callback?code=good&state="+url.QueryEscape(state), sc)
	if rec.Header().Get("Location") != "/login?e=oidc" {
		t.Fatalf("чужая подпись state: %q", rec.Header().Get("Location"))
	}
}

func TestLinkOIDCRejectsZeroTgID(t *testing.T) {
	store := NewStubStore()
	svc := New(store, nil, Options{})
	err := svc.LinkOIDC(context.Background(), 0, &OIDCClaims{Issuer: "https://auth.dieza.net", Subject: "s"})
	if !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("LinkOIDC(0) = %v, want ErrUnauthorized", err)
	}
}
