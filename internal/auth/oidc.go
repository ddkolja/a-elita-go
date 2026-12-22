package auth

import (
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// Ошибки OIDC-входа.
var (
	// ErrNotLinked — DIEZA-аккаунт прошёл OIDC, но ещё не привязан ни к одному пользователю CRM.
	ErrNotLinked = errors.New("auth: oidc identity not linked")
	// ErrIdentityTaken — subject уже привязан к другому tg_id.
	ErrIdentityTaken = errors.New("auth: oidc identity already linked to another user")
)

// OIDCIdentity — привязка внешнего OIDC-аккаунта (auth.dieza.net) к tg_id CRM.
type OIDCIdentity struct {
	Issuer    string
	Subject   string
	TgID      int64
	Email     string
	Name      string
	CreatedAt time.Time
}

// OIDCClaims — проверенные утверждения id_token (нужный минимум).
type OIDCClaims struct {
	Issuer   string
	Subject  string
	Email    string
	Name     string
	Username string
}

// OIDCConfig — настройки входа через auth.dieza.net: публичный клиент (без client_secret),
// Authorization Code + PKCE S256, id_token RS256 (discovery провайдера — auth.dieza.net).
type OIDCConfig struct {
	Issuer      string
	ClientID    string
	RedirectURI string
	HTTPClient  *http.Client
	Now         func() time.Time
}

// oidcMeta — нужное из discovery-документа.
type oidcMeta struct {
	Issuer                string `json:"issuer"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	JWKSURI               string `json:"jwks_uri"`
	EndSessionEndpoint    string `json:"end_session_endpoint"`
}

// OIDCProvider — клиент OIDC-провайдера: discovery + JWKS + обмен кода + проверка id_token.
type OIDCProvider struct {
	cfg OIDCConfig

	mu     sync.Mutex
	meta   *oidcMeta
	metaAt time.Time
	keys   map[string]crypto.PublicKey
	keysAt time.Time
}

// oidcCacheTTL — как долго держим discovery/JWKS в памяти процесса.
const oidcCacheTTL = time.Hour

// NewOIDCProvider — собрать клиент; пустой Issuer/ClientID/RedirectURI — ошибка конфигурации.
func NewOIDCProvider(cfg OIDCConfig) *OIDCProvider {
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = http.DefaultClient
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &OIDCProvider{cfg: cfg}
}

// Issuer — нормализованный issuer (без хвостового слэша).
func (p *OIDCProvider) Issuer() string { return strings.TrimRight(p.cfg.Issuer, "/") }

// Meta — discovery-документ (кэш на oidcCacheTTL).
func (p *OIDCProvider) Meta(ctx context.Context) (*oidcMeta, error) {
	p.mu.Lock()
	if p.meta != nil && p.cfg.Now().Sub(p.metaAt) < oidcCacheTTL {
		m := p.meta
		p.mu.Unlock()
		return m, nil
	}
	p.mu.Unlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.Issuer()+"/.well-known/openid-configuration", http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("oidc: discovery request: %w", err)
	}
	resp, err := p.cfg.HTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("oidc: discovery: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("oidc: discovery: HTTP %d", resp.StatusCode)
	}
	var m oidcMeta
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		return nil, fmt.Errorf("oidc: discovery decode: %w", err)
	}
	if m.AuthorizationEndpoint == "" || m.TokenEndpoint == "" || m.JWKSURI == "" {
		return nil, errors.New("oidc: discovery missing endpoints")
	}
	p.mu.Lock()
	p.meta, p.metaAt = &m, p.cfg.Now()
	p.mu.Unlock()
	return &m, nil
}

// AuthURL — адрес авторизации с PKCE S256, state и nonce.
func (p *OIDCProvider) AuthURL(ctx context.Context, state, nonce, verifier string) (string, error) {
	m, err := p.Meta(ctx)
	if err != nil {
		return "", err
	}
	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", p.cfg.ClientID)
	q.Set("redirect_uri", p.cfg.RedirectURI)
	q.Set("scope", "openid profile email")
	q.Set("state", state)
	q.Set("nonce", nonce)
	q.Set("code_challenge", pkceChallenge(verifier))
	q.Set("code_challenge_method", "S256")
	return m.AuthorizationEndpoint + "?" + q.Encode(), nil
}

// Exchange — обмен кода на id_token (публичный клиент: без client_secret, с code_verifier).
func (p *OIDCProvider) Exchange(ctx context.Context, code, verifier string) (string, error) {
	m, err := p.Meta(ctx)
	if err != nil {
		return "", err
	}
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", p.cfg.RedirectURI)
	form.Set("client_id", p.cfg.ClientID)
	form.Set("code_verifier", verifier)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("oidc: token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := p.cfg.HTTPClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("oidc: token: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("oidc: token: HTTP %d", resp.StatusCode)
	}
	var tok struct {
		IDToken string `json:"id_token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tok); err != nil {
		return "", fmt.Errorf("oidc: token decode: %w", err)
	}
	if tok.IDToken == "" {
		return "", errors.New("oidc: token response without id_token")
	}
	return tok.IDToken, nil
}

// VerifyIDToken — проверка подписи RS256 по JWKS провайдера и утверждений iss/aud/exp/nonce.
func (p *OIDCProvider) VerifyIDToken(ctx context.Context, raw, nonce string) (*OIDCClaims, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return nil, errors.New("oidc: malformed id_token")
	}
	var hdr struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := decodeJWTPart(parts[0], &hdr); err != nil {
		return nil, fmt.Errorf("oidc: id_token header: %w", err)
	}
	if hdr.Alg != "RS256" {
		return nil, fmt.Errorf("oidc: unsupported id_token alg %q", hdr.Alg)
	}
	pub, err := p.key(ctx, hdr.Kid)
	if err != nil {
		return nil, err
	}
	rsaPub, ok := pub.(*rsa.PublicKey)
	if !ok {
		return nil, errors.New("oidc: jwks key is not RSA")
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, errors.New("oidc: id_token signature encoding")
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(rsaPub, crypto.SHA256, digest[:], sig); err != nil {
		return nil, errors.New("oidc: id_token signature mismatch")
	}
	var c struct {
		Iss               string          `json:"iss"`
		Sub               string          `json:"sub"`
		Aud               json.RawMessage `json:"aud"`
		Exp               int64           `json:"exp"`
		Nonce             string          `json:"nonce"`
		Email             string          `json:"email"`
		Name              string          `json:"name"`
		PreferredUsername string          `json:"preferred_username"`
	}
	if err := decodeJWTPart(parts[1], &c); err != nil {
		return nil, fmt.Errorf("oidc: id_token payload: %w", err)
	}
	if strings.TrimRight(c.Iss, "/") != p.Issuer() {
		return nil, fmt.Errorf("oidc: issuer %q != %q", c.Iss, p.Issuer())
	}
	if !slices.Contains(parseAudience(c.Aud), p.cfg.ClientID) {
		return nil, errors.New("oidc: audience mismatch")
	}
	if c.Exp <= p.cfg.Now().Unix() {
		return nil, errors.New("oidc: id_token expired")
	}
	if nonce == "" || c.Nonce != nonce {
		return nil, errors.New("oidc: nonce mismatch")
	}
	if c.Sub == "" {
		return nil, errors.New("oidc: empty subject")
	}
	return &OIDCClaims{Issuer: p.Issuer(), Subject: c.Sub, Email: c.Email, Name: c.Name, Username: c.PreferredUsername}, nil
}

// key — ключ JWKS по kid (кэш на oidcCacheTTL; отсутствующий kid — перечитать JWKS).
func (p *OIDCProvider) key(ctx context.Context, kid string) (crypto.PublicKey, error) {
	p.mu.Lock()
	if k, ok := p.keys[kid]; ok && p.cfg.Now().Sub(p.keysAt) < oidcCacheTTL {
		p.mu.Unlock()
		return k, nil
	}
	p.mu.Unlock()

	m, err := p.Meta(ctx)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.JWKSURI, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("oidc: jwks request: %w", err)
	}
	resp, err := p.cfg.HTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("oidc: jwks: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("oidc: jwks: HTTP %d", resp.StatusCode)
	}
	var doc struct {
		Keys []struct {
			Kty string `json:"kty"`
			Kid string `json:"kid"`
			Alg string `json:"alg"`
			N   string `json:"n"`
			E   string `json:"e"`
		} `json:"keys"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		return nil, fmt.Errorf("oidc: jwks decode: %w", err)
	}
	keys := map[string]crypto.PublicKey{}
	for _, k := range doc.Keys {
		if k.Kty != "RSA" || (k.Alg != "" && k.Alg != "RS256") {
			continue
		}
		nb, err := base64.RawURLEncoding.DecodeString(k.N)
		if err != nil {
			continue
		}
		eb, err := base64.RawURLEncoding.DecodeString(k.E)
		if err != nil {
			continue
		}
		e := new(big.Int).SetBytes(eb)
		if !e.IsInt64() || e.Int64() > 1<<31 {
			continue
		}
		keys[k.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(nb), E: int(e.Int64())}
	}
	if len(keys) == 0 {
		return nil, errors.New("oidc: jwks has no usable RSA keys")
	}
	p.mu.Lock()
	p.keys, p.keysAt = keys, p.cfg.Now()
	p.mu.Unlock()
	if k, ok := keys[kid]; ok {
		return k, nil
	}
	return nil, fmt.Errorf("oidc: jwks has no key %q", kid)
}

func decodeJWTPart(part string, v any) error {
	b, err := base64.RawURLEncoding.DecodeString(part)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func parseAudience(raw json.RawMessage) []string {
	var one string
	if err := json.Unmarshal(raw, &one); err == nil {
		return []string{one}
	}
	var many []string
	if err := json.Unmarshal(raw, &many); err == nil {
		return many
	}
	return nil
}

func pkceChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func randomURLToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("auth: rand: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// OIDCStateCookieName — кука состояния OIDC-флоу (state, nonce, PKCE verifier, режим привязки).
const OIDCStateCookieName = "ael_oidc_state"

// OIDCStateTTL — сколько живёт начатый OIDC-вход.
const OIDCStateTTL = 10 * time.Minute

// oidcState — содержимое подписанной куки между /auth/oidc/begin и /auth/oidc/callback.
type oidcState struct {
	State    string `json:"s"`
	Nonce    string `json:"n"`
	Verifier string `json:"v"`
	Link     bool   `json:"l,omitempty"`
	TgID     int64  `json:"t,omitempty"`
	Exp      int64  `json:"e"`
}

// encodeOIDCState — base64url(JSON) + "." + base64url(HMAC-SHA256(secret)).
func encodeOIDCState(st oidcState, secret []byte) (string, error) {
	b, err := json.Marshal(st)
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(b)
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(payload))
	return payload + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil)), nil
}

// decodeOIDCState — проверка подписи и срока; битое/протухшее — ошибка.
func decodeOIDCState(v string, secret []byte, now time.Time) (*oidcState, error) {
	payload, sig, ok := strings.Cut(v, ".")
	if !ok {
		return nil, errors.New("oidc: state cookie malformed")
	}
	got, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil {
		return nil, errors.New("oidc: state cookie signature encoding")
	}
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(payload))
	if !hmac.Equal(got, m.Sum(nil)) {
		return nil, errors.New("oidc: state cookie signature mismatch")
	}
	b, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return nil, errors.New("oidc: state cookie payload")
	}
	var st oidcState
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, errors.New("oidc: state cookie json")
	}
	if st.Exp < now.Unix() {
		return nil, errors.New("oidc: state cookie expired")
	}
	return &st, nil
}

// LoginOIDC — вход по проверенному id_token: identity → tg_id → принципал → сессия.
// Незнакомый DIEZA-аккаунт получает ErrNotLinked (автосоздание пользователей не делаем:
// доступ в CRM выдаёт владелец, привязка — через /auth/oidc/link из сессии).
func (s *Service) LoginOIDC(ctx context.Context, c *OIDCClaims) (*Principal, string, error) {
	id, err := s.store.OIDCIdentityBySubject(ctx, c.Issuer, c.Subject)
	if errors.Is(err, ErrNotFound) {
		if !s.opts.OIDCSignup {
			return nil, "", ErrNotLinked
		}
		return s.signupOIDC(ctx, c)
	}
	if err != nil {
		return nil, "", err
	}
	p, err := s.principalOf(ctx, id.TgID)
	if err != nil {
		if errors.Is(err, ErrUnauthorized) {
			return nil, "", ErrDenied
		}
		return nil, "", err
	}
	if err := s.store.OIDCIdentityTouch(ctx, c.Issuer, c.Subject); err != nil {
		slog.WarnContext(ctx, "oidc identity touch", "err", err)
	}
	tok, err := s.createSession(ctx, p)
	if err != nil {
		return nil, "", err
	}
	return p, tok, nil
}

// LinkOIDC — привязать проверенный DIEZA-аккаунт к текущему пользователю CRM (tg_id).
func (s *Service) LinkOIDC(ctx context.Context, tgID int64, c *OIDCClaims) error {
	if tgID == 0 {
		return ErrUnauthorized
	}
	name := c.Name
	if name == "" {
		name = c.Username
	}
	return s.store.OIDCIdentityUpsertTG(ctx, &OIDCIdentity{
		Issuer: c.Issuer, Subject: c.Subject, TgID: tgID, Email: c.Email, Name: name,
	})
}

// oidcPlaceholderTgID — служебный tg_id нового пользователя без Telegram. Диапазон
// ниже -9·10^15 не пересекается ни с id пользователей Telegram, ни с id чатов (-100…),
// и стабилен для пары (issuer, subject).
func oidcPlaceholderTgID(issuer, subject string) int64 {
	sum := sha256.Sum256([]byte(issuer + "\x00" + subject))
	return -9_000_000_000_000_000 - int64(binary.BigEndian.Uint64(sum[:8])%1_000_000_000_000_000)
}

// signupOIDC — первый вход незнакомого DIEZA-аккаунта: менеджер без фирм и разделов
// в первом тенанте, привязка identity и сессия. Владельцу уходит уведомление.
func (s *Service) signupOIDC(ctx context.Context, c *OIDCClaims) (*Principal, string, error) {
	tg := oidcPlaceholderTgID(c.Issuer, c.Subject)
	name := strings.TrimSpace(c.Name)
	if name == "" {
		name, _, _ = strings.Cut(c.Email, "@")
	}
	if name == "" {
		name = "Пользователь DIEZA"
	}
	if len(name) > 80 {
		name = name[:80]
	}
	t1, err := s.store.TenantFirst(ctx)
	if err != nil {
		return nil, "", err
	}
	nu := &User{Name: name, Role: "manager", Enabled: true, TgID: &tg}
	if t1 != nil {
		nu.TenantID = &t1.ID
	}
	id, err := s.store.UserAdd(ctx, nu)
	if err != nil {
		return nil, "", fmt.Errorf("oidc signup: user: %w", err)
	}
	nu.ID = id
	if err := s.store.OIDCIdentityUpsertTG(ctx, &OIDCIdentity{
		Issuer: c.Issuer, Subject: c.Subject, TgID: tg, Email: c.Email, Name: name,
	}); err != nil {
		return nil, "", fmt.Errorf("oidc signup: identity: %w", err)
	}
	slog.InfoContext(ctx, "new user via oidc signup", "user_id", id)
	if s.notify != nil {
		s.notify.Login(ctx, nu, c.Email, true)
	}
	p := &Principal{TgID: tg, UserID: &nu.ID, Role: nu.Role, Name: nu.Name}
	tok, err := s.createSession(ctx, p)
	if err != nil {
		return nil, "", err
	}
	return p, tok, nil
}
