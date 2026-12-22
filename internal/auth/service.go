package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Service — домен входа. Хранилище и нотификатор — интерфейсы (референс translator).
type Service struct {
	store   Store
	notify  Notifier
	opts    Options
	allowed map[int64]bool
	now     func() time.Time
}

// Principal — кто вошёл: профиль current_user (admin.py:900 _build_user / _owner_of_tenant).
// Пермишены и фирмы нужны доменам (библиотека: access/scope_firms/require_perm).
type Principal struct {
	TgID       int64
	UserID     *int64 // nil — владелец без строки в users
	Role       string
	Name       string
	SuperAdmin bool
	TenantID   *int64
	FirmIDs    []int64  // пусто — фирмы недоступны (scope_firms: None больше не «все»)
	Perms      []string // «section» или «section:own»; владелец — все PERM_SECTIONS
}

// PermSections — admin.py:862 PERM_SECTIONS.
var PermSections = []string{"deals", "trades", "clients", "companies", "stock", "quick", "accounts", "faq", "codes", "accounting", "tasks", "tasks_all", "plan", "meetings", "contacts", "trips", "ledger", "howto"}

// PermLevel — admin.py:985: all / own / none.
func (p *Principal) PermLevel(section string) string {
	if p.Role == "owner" {
		return "all"
	}
	for _, perm := range p.Perms {
		if base, lvl, _ := strings.Cut(perm, ":"); base == section {
			if lvl == "" {
				return "all"
			}
			return lvl
		}
	}
	return "none"
}

// HasPerm — require_perm(*sections): открыт хотя бы один раздел.
func (p *Principal) HasPerm(sections ...string) bool {
	for _, sec := range sections {
		if p.PermLevel(sec) != "none" {
			return true
		}
	}
	return false
}

// parseFirmIDs — admin.py:868 _parse_firm_ids.
func parseFirmIDs(raw string) []int64 {
	var out []int64
	for _, x := range strings.Split(raw, ",") {
		x = strings.TrimSpace(x)
		if n, err := strconv.ParseInt(x, 10, 64); err == nil && x != "" && !strings.ContainsAny(x, "+-") {
			out = append(out, n)
		}
	}
	return out
}

// parsePerms — admin.py:871 _parse_perms: только известные разделы, с уровнем.
func parsePerms(raw string) []string {
	var out []string
	for _, p := range strings.Split(raw, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		base, _, _ := strings.Cut(p, ":")
		if slices.Contains(PermSections, base) {
			out = append(out, p)
		}
	}
	return out
}

// buildProfile — _build_user: фирмы по роли, пермишены по роли.
func (s *Service) buildProfile(ctx context.Context, p *Principal, u *User) (*Principal, error) {
	p.TenantID = u.TenantID
	if u.Role == "owner" {
		p.FirmIDs = nil
		if u.TenantID != nil {
			f, err := s.store.TenantFirmIDs(ctx, *u.TenantID)
			if err != nil {
				return nil, err
			}
			p.FirmIDs = f
		}
		p.Perms = append([]string(nil), PermSections...)
		return p, nil
	}
	p.FirmIDs = parseFirmIDs(u.FirmIDs)
	p.Perms = parsePerms(u.Perms)
	return p, nil
}

// ownerProfile — _owner_of_tenant: все фирмы тенанта, все разделы.
func (s *Service) ownerProfile(ctx context.Context, p *Principal, t *Tenant) (*Principal, error) {
	p.TenantID = &t.ID
	p.Perms = append([]string(nil), PermSections...)
	f, err := s.store.TenantFirmIDs(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	p.FirmIDs = f
	return p, nil
}

// Notifier — уведомление владельцев о входе сотрудника (admin.py:1261 _notify_login).
// Интерфейс у потребителя; в тестах — StubNotifier.
type Notifier interface {
	Login(ctx context.Context, u *User, uname string, firstTime bool)
}

// Options — то, что сервису нужно из конфига.
type Options struct {
	BotToken          string
	AllowedTgIDs      []int64
	AdminPasswordHash string
	// OIDCSignup — создавать пользователя при первом входе через DIEZA без привязки.
	OIDCSignup bool
}

// New собирает сервис.
func New(store Store, notify Notifier, opts Options) *Service {
	allowed := make(map[int64]bool, len(opts.AllowedTgIDs))
	for _, id := range opts.AllowedTgIDs {
		allowed[id] = true
	}
	return &Service{store: store, notify: notify, opts: opts, allowed: allowed, now: time.Now}
}

// Login — вход по данным Telegram Widget: admin.py:1306-1335 (allowed_login,
// автосоздание незнакомца, уведомление) + серверная сессия. Возвращает принципала и сырой токен.
func (s *Service) Login(ctx context.Context, data url.Values) (*Principal, string, error) {
	uid, err := VerifyTelegramLogin(data, s.opts.BotToken, s.now())
	if err != nil {
		return nil, "", err
	}
	uname := strings.TrimPrefix(data.Get("username"), "@")
	p, u, firstTime, err := s.resolveUser(ctx, uid, uname, data)
	if err != nil {
		return nil, "", err
	}
	if s.notify != nil && u != nil {
		s.notify.Login(ctx, u, uname, firstTime)
	}
	tok, err := s.createSession(ctx, p)
	if err != nil {
		return nil, "", err
	}
	return p, tok, nil
}

// resolveUser — allowed_login (admin.py:1246) + автосоздание (admin.py:1317-1326).
func (s *Service) resolveUser(ctx context.Context, uid int64, uname string, data url.Values) (*Principal, *User, bool, error) {
	firstTime := false
	u, err := s.store.UserByTg(ctx, uid)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, nil, false, err
	}
	if u == nil && uname != "" {
		ub, err := s.store.UserByUsername(ctx, strings.ToLower(uname))
		if err != nil && !errors.Is(err, ErrNotFound) {
			return nil, nil, false, err
		}
		if ub != nil && (ub.TgID == nil || *ub.TgID < 0) {
			if err := s.store.UserSetTgID(ctx, ub.ID, uid); err != nil {
				return nil, nil, false, err
			}
			tg := uid
			ub.TgID = &tg
			u = ub
		}
	}
	if u == nil {
		firstTime = true
	}
	switch {
	case u != nil && u.Enabled:
	case s.allowed[uid]:
		return &Principal{TgID: uid, Role: "owner", Name: "Владелец", SuperAdmin: true}, nil, false, nil
	default:
		t, err := s.tenantByOwner(ctx, uid)
		if err != nil {
			return nil, nil, false, err
		}
		if t != nil {
			return &Principal{TgID: uid, Role: "owner", Name: "Владелец", SuperAdmin: s.allowed[uid]}, nil, false, nil
		}
		if u != nil { // выключен владельцем
			return nil, nil, false, ErrDenied
		}
		u, err = s.createUser(ctx, uid, uname, data)
		if err != nil {
			return nil, nil, false, err
		}
	}
	return &Principal{TgID: uid, UserID: &u.ID, Role: u.Role, Name: u.Name, SuperAdmin: s.allowed[uid]}, u, firstTime, nil
}

// createUser — admin.py:1320-1326: имя из first_name/last_name, иначе @username, иначе "Telegram <id>".
func (s *Service) createUser(ctx context.Context, uid int64, uname string, data url.Values) (*User, error) {
	name := strings.Join(fields(data.Get("first_name"), data.Get("last_name")), " ")
	if name == "" {
		name = "@" + uname
	}
	if name == "@" {
		name = fmt.Sprintf("Telegram %d", uid)
	}
	if len(name) > 80 {
		name = name[:80]
	}
	t1, err := s.store.TenantFirst(ctx)
	if err != nil {
		return nil, err
	}
	nu := &User{Name: name, Role: "manager", Enabled: true, TgID: &uid}
	if uname != "" {
		nu.Username = &uname
	}
	if t1 != nil {
		nu.TenantID = &t1.ID
	}
	id, err := s.store.UserAdd(ctx, nu)
	if err != nil {
		return nil, err
	}
	nu.ID = id
	slog.InfoContext(ctx, "new user via telegram login", "tg_id", uid, "username", uname)
	return nu, nil
}

func fields(parts ...string) []string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func (s *Service) createSession(ctx context.Context, p *Principal) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("auth: token: %w", err)
	}
	tok := base64.RawURLEncoding.EncodeToString(raw)
	sess := &Session{
		ID: newID(), TgID: p.TgID, UserID: p.UserID,
		TokenHash: HashToken(tok), CreatedAt: s.now(), ExpiresAt: s.now().Add(SessionTTL),
	}
	if err := s.store.SessionCreate(ctx, sess); err != nil {
		return "", err
	}
	return tok, nil
}

// newID — UUID v4 без зависимости: 16 случайных байт в канонической записи.
func newID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("auth: rand: " + err.Error())
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// HashToken — в базе лежит только sha256(token).
func HashToken(tok string) string {
	h := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(h[:])
}

// Authenticate — по токену возвращает принципала. extended=true — сессия продлена (sliding).
func (s *Service) Authenticate(ctx context.Context, tok string) (p *Principal, extended bool, err error) {
	if tok == "" {
		return nil, false, ErrUnauthorized
	}
	sess, err := s.store.SessionByHash(ctx, HashToken(tok))
	if errors.Is(err, ErrNotFound) {
		// Не серверная сессия — проверяем формат легаси-куки Python (verify_session, admin.py).
		var uid int64
		if s.opts.BotToken != "" {
			uid = VerifyLegacySession(tok, LegacySecret(s.opts.BotToken), s.now())
		}
		if uid == 0 {
			return nil, false, ErrUnauthorized
		}
		p, err = s.principalOf(ctx, uid)
		return p, false, err
	}
	if err != nil {
		return nil, false, err
	}
	now := s.now()
	if sess.RevokedAt != nil || now.After(sess.ExpiresAt) {
		return nil, false, ErrUnauthorized
	}
	if p, err = s.principalOf(ctx, sess.TgID); err != nil {
		return nil, false, err
	}
	if sess.ExpiresAt.Sub(now) < SlideBelow {
		if err := s.store.SessionExtend(ctx, sess.ID, now.Add(SessionTTL)); err != nil {
			return nil, false, err
		}
		extended = true
	}
	return p, extended, nil
}

// principalOf — current_user (admin.py:1010-1057) без аварийного Basic.
func (s *Service) principalOf(ctx context.Context, uid int64) (*Principal, error) {
	u, err := s.store.UserByTg(ctx, uid)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	if u != nil && u.Enabled {
		return s.buildProfile(ctx, &Principal{TgID: uid, UserID: &u.ID, Role: u.Role, Name: u.Name, SuperAdmin: s.allowed[uid]}, u)
	}
	t, err := s.tenantByOwner(ctx, uid)
	if err != nil {
		return nil, err
	}
	if t != nil {
		return s.ownerProfile(ctx, &Principal{TgID: uid, Role: "owner", Name: "Владелец", SuperAdmin: s.allowed[uid]}, t)
	}
	if s.allowed[uid] {
		return &Principal{TgID: uid, Role: "owner", Name: "Владелец", SuperAdmin: true, Perms: append([]string(nil), PermSections...)}, nil
	}
	return nil, ErrUnauthorized
}

// tenantByOwner — nil, nil, если тенанта нет (ErrNotFound гасим здесь, не в вызывающих).
func (s *Service) tenantByOwner(ctx context.Context, uid int64) (*Tenant, error) {
	t, err := s.store.TenantByOwner(ctx, uid)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	return t, err
}

// Logout отзывает сессию; неизвестный токен — не ошибка.
func (s *Service) Logout(ctx context.Context, tok string) error {
	if tok == "" {
		return nil
	}
	sess, err := s.store.SessionByHash(ctx, HashToken(tok))
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.store.SessionRevoke(ctx, sess.ID)
}

// EmergencyLogin — аварийный вход платформенного владельца (curl -u admin:***), admin.py:1040-1052.
func (s *Service) EmergencyLogin(ctx context.Context, user, pass string) (*Principal, string, error) {
	if s.opts.AdminPasswordHash == "" {
		return nil, "", ErrDisabled
	}
	if user != "admin" {
		return nil, "", ErrUnauthorized
	}
	if err := VerifyPassword(s.opts.AdminPasswordHash, pass); err != nil {
		return nil, "", err
	}
	p := &Principal{TgID: 0, Role: "owner", Name: "admin", SuperAdmin: true}
	tok, err := s.createSession(ctx, p)
	return p, tok, err
}

// TGNotifier — уведомление владельцам через Bot API (замена services.bot.send_message в
// _notify_login). APNs-пуш не переносится (Q6 — решение владельца). Сбои глушатся, как в легаси.
type TGNotifier struct {
	Token string
	Store Store
}

// Login — admin.py:1261: сотрудник вошёл — владельцы тенанта узнают в Telegram.
func (n TGNotifier) Login(ctx context.Context, u *User, uname string, firstTime bool) {
	if u == nil || u.Role == "owner" {
		return
	}
	owners, err := n.Store.UserOwners(ctx, u.TenantID)
	if err != nil {
		slog.WarnContext(ctx, "login notify: owners", "err", err)
		return
	}
	who := u.Name
	if uname != "" {
		who += " (@" + uname + ")"
	}
	head := "Вход в CRM: " + who
	if firstTime {
		head = "Первый вход в CRM: " + who
	}
	perms, firms := countCSV(u.Perms), countCSV(u.FirmIDs)
	body := "Разделы не открыты — видит пустую панель. Доступ: Система → Пользователи"
	if perms > 0 {
		body = fmt.Sprintf("Открыто разделов: %d, фирм: %d", perms, firms)
	}
	for _, o := range owners {
		if o.TgID == nil || *o.TgID == 0 {
			continue
		}
		if err := SendMessage(ctx, n.Token, *o.TgID, head+"\n"+body); err != nil {
			slog.WarnContext(ctx, "login notify tg", "err", err)
		}
	}
}

func countCSV(s string) int {
	n := 0
	for _, p := range strings.Split(s, ",") {
		if strings.TrimSpace(p) != "" {
			n++
		}
	}
	return n
}
