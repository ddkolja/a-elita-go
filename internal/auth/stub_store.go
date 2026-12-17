package auth

import (
	"context"
	"sync"
	"time"
)

// StubStore — хранилище в памяти для юнит-тестов (референс translator: *_stub.go рядом с реализацией).
type StubStore struct {
	mu       sync.Mutex
	Users    map[int64]*User // по users.id
	NextID   int64
	Sessions map[string]*Session // по token_hash
	Settings map[string]string
	Extended []string
	OIDC     map[string]*OIDCIdentity // по issuer+"\x00"+subject
}

// NewStubStore — пустое хранилище.
func NewStubStore() *StubStore {
	return &StubStore{Users: map[int64]*User{}, NextID: 1, Sessions: map[string]*Session{}, Settings: map[string]string{}, OIDC: map[string]*OIDCIdentity{}}
}

func (s *StubStore) byTg(tg int64) *User {
	for _, u := range s.Users {
		if u.TgID != nil && *u.TgID == tg {
			return u
		}
	}
	return nil
}

// UserByTg — см. Store.
func (s *StubStore) UserByTg(_ context.Context, tg int64) (*User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u := s.byTg(tg); u != nil {
		c := *u
		return &c, nil
	}
	return nil, ErrNotFound
}

// UserByUsername — см. Store.
func (s *StubStore) UserByUsername(_ context.Context, lower string) (*User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, u := range s.Users {
		if u.Username != nil && lowerASCII(*u.Username) == lower {
			c := *u
			return &c, nil
		}
	}
	return nil, ErrNotFound
}

// UserSetTgID — см. Store.
func (s *StubStore) UserSetTgID(_ context.Context, id, tg int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Users[id].TgID = &tg
	return nil
}

// UserAdd — см. Store.
func (s *StubStore) UserAdd(_ context.Context, u *User) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := *u
	c.ID = s.NextID
	s.NextID++
	s.Users[c.ID] = &c
	return c.ID, nil
}

// TenantByOwner — см. Store (в стабе тенантов нет).
func (s *StubStore) TenantByOwner(context.Context, int64) (*Tenant, error) { return nil, ErrNotFound }

// TenantFirmIDs — см. Store (в стабе фирм нет).
func (s *StubStore) TenantFirmIDs(context.Context, int64) ([]int64, error) { return nil, nil }

// TenantFirst — см. Store.
func (s *StubStore) TenantFirst(context.Context) (*Tenant, error) { return &Tenant{ID: 1}, nil }

// UserOwners — см. Store.
func (s *StubStore) UserOwners(_ context.Context, _ *int64) ([]User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []User
	for _, u := range s.Users {
		if u.Role == "owner" && u.Enabled && u.TgID != nil {
			out = append(out, *u)
		}
	}
	return out, nil
}

// SettingGet — см. Store.
func (s *StubStore) SettingGet(_ context.Context, k, def string) (string, error) {
	if v, ok := s.Settings[k]; ok {
		return v, nil
	}
	return def, nil
}

// SessionCreate — см. Store.
func (s *StubStore) SessionCreate(_ context.Context, sess *Session) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := *sess
	s.Sessions[sess.TokenHash] = &c
	return nil
}

// SessionByHash — см. Store.
func (s *StubStore) SessionByHash(_ context.Context, h string) (*Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sess, ok := s.Sessions[h]; ok {
		c := *sess
		return &c, nil
	}
	return nil, ErrNotFound
}

// SessionExtend — см. Store.
func (s *StubStore) SessionExtend(_ context.Context, id string, until time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Extended = append(s.Extended, id)
	for _, sess := range s.Sessions {
		if sess.ID == id {
			sess.ExpiresAt = until
		}
	}
	return nil
}

// SessionRevoke — см. Store.
func (s *StubStore) SessionRevoke(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sess := range s.Sessions {
		if sess.ID == id {
			now := time.Now()
			sess.RevokedAt = &now
		}
	}
	return nil
}

// SessionRevokeAll — см. Store.
func (s *StubStore) SessionRevokeAll(_ context.Context, tg int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for _, sess := range s.Sessions {
		if sess.TgID == tg {
			sess.RevokedAt = &now
		}
	}
	return nil
}

// OIDCIdentityBySubject — см. Store.
func (s *StubStore) OIDCIdentityBySubject(_ context.Context, issuer, subject string) (*OIDCIdentity, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id := s.OIDC[issuer+"\x00"+subject]; id != nil {
		c := *id
		return &c, nil
	}
	return nil, ErrNotFound
}

// OIDCIdentityUpsertTG — см. Store.
func (s *StubStore) OIDCIdentityUpsertTG(_ context.Context, id *OIDCIdentity) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.OIDC == nil {
		s.OIDC = map[string]*OIDCIdentity{}
	}
	key := id.Issuer + "\x00" + id.Subject
	if cur := s.OIDC[key]; cur != nil && cur.TgID != id.TgID {
		return ErrIdentityTaken
	}
	for k, v := range s.OIDC {
		if v.Issuer == id.Issuer && v.TgID == id.TgID && k != key {
			delete(s.OIDC, k)
		}
	}
	c := *id
	if c.CreatedAt.IsZero() {
		c.CreatedAt = time.Now()
	}
	s.OIDC[key] = &c
	return nil
}

// OIDCIdentityTouch — см. Store.
func (s *StubStore) OIDCIdentityTouch(_ context.Context, _, _ string) error { return nil }

func lowerASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		b[i] = c
	}
	return string(b)
}
