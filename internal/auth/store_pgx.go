package auth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// pgdb — минимум от pgx, что нужно хранилищу (пул или соединение — на выбор вызывающему).
type pgdb interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// PgStore — Store на PostgreSQL. SQL — дословный перенос db.py (см. имена методов Store).
type PgStore struct{ db pgdb }

// NewPgStore — хранилище поверх пула.
func NewPgStore(pool *pgxpool.Pool) *PgStore { return &PgStore{db: pool} }

const userCols = `id, tg_id, username, name, role, enabled, firm_ids, perms, tenant_id`

func scanUser(row pgx.Row) (*User, error) {
	var u User
	var enabled int64
	err := row.Scan(&u.ID, &u.TgID, &u.Username, &u.Name, &u.Role, &enabled, &u.FirmIDs, &u.Perms, &u.TenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("auth: scan user: %w", err)
	}
	u.Enabled = enabled != 0
	return &u, nil
}

// UserByTg — db.user_by_tg.
func (s *PgStore) UserByTg(ctx context.Context, tg int64) (*User, error) {
	return scanUser(s.db.QueryRow(ctx, `SELECT `+userCols+` FROM users WHERE tg_id = $1`, tg))
}

// UserByUsername — db.user_by_username (lower(username) = $1).
func (s *PgStore) UserByUsername(ctx context.Context, lower string) (*User, error) {
	return scanUser(s.db.QueryRow(ctx, `SELECT `+userCols+` FROM users WHERE lower(username) = $1`, lower))
}

// UserSetTgID — db.user_set_tgid.
func (s *PgStore) UserSetTgID(ctx context.Context, userID, tg int64) error {
	_, err := s.db.Exec(ctx, `UPDATE users SET tg_id = $1 WHERE id = $2`, tg, userID)
	return err
}

// UserAdd — db.user_add: INSERT без id (identity), возвращаем lastrowid.
func (s *PgStore) UserAdd(ctx context.Context, u *User) (int64, error) {
	var id int64
	err := s.db.QueryRow(ctx, `INSERT INTO users (tg_id, username, name, role, firm_ids, perms, tenant_id, position)
		VALUES ($1, $2, $3, $4, $5, $6, $7, NULL) RETURNING id`,
		u.TgID, u.Username, u.Name, u.Role, u.FirmIDs, u.Perms, u.TenantID).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("auth: user add: %w", err)
	}
	return id, nil
}

// TenantByOwner — db.tenant_by_owner.
func (s *PgStore) TenantByOwner(ctx context.Context, tg int64) (*Tenant, error) {
	var t Tenant
	err := s.db.QueryRow(ctx, `SELECT id, owner_tg FROM tenants WHERE owner_tg = $1`, tg).Scan(&t.ID, &t.OwnerTg)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("auth: tenant by owner: %w", err)
	}
	return &t, nil
}

// TenantFirmIDs — db.tenant_firm_ids.
func (s *PgStore) TenantFirmIDs(ctx context.Context, tenantID int64) ([]int64, error) {
	rows, err := s.db.Query(ctx, `SELECT id FROM firms WHERE tenant_id = $1`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("auth: tenant firms: %w", err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("auth: tenant firms: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// TenantFirst — db.tenant_all()[0].
func (s *PgStore) TenantFirst(ctx context.Context) (*Tenant, error) {
	var t Tenant
	err := s.db.QueryRow(ctx, `SELECT id, owner_tg FROM tenants ORDER BY id LIMIT 1`).Scan(&t.ID, &t.OwnerTg)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("auth: tenant first: %w", err)
	}
	return &t, nil
}

// UserOwners — db.user_owners: «tenant_id IS ? OR tenant_id = ?» sqlite → PG-эквивалент.
func (s *PgStore) UserOwners(ctx context.Context, tenantID *int64) ([]User, error) {
	rows, err := s.db.Query(ctx, `SELECT `+userCols+` FROM users
		WHERE role = 'owner' AND enabled = 1 AND (($1::bigint IS NULL AND tenant_id IS NULL) OR tenant_id = $1)`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("auth: owners: %w", err)
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		var u User
		var enabled int64
		if err := rows.Scan(&u.ID, &u.TgID, &u.Username, &u.Name, &u.Role, &enabled, &u.FirmIDs, &u.Perms, &u.TenantID); err != nil {
			return nil, fmt.Errorf("auth: scan owner: %w", err)
		}
		u.Enabled = enabled != 0
		out = append(out, u)
	}
	return out, rows.Err()
}

// SettingGet — db.setting_get.
func (s *PgStore) SettingGet(ctx context.Context, key, def string) (string, error) {
	var v string
	err := s.db.QueryRow(ctx, `SELECT v FROM settings WHERE k = $1`, key).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		return def, nil
	}
	return v, err
}

// SessionCreate — см. Store.
func (s *PgStore) SessionCreate(ctx context.Context, sess *Session) error {
	_, err := s.db.Exec(ctx, `INSERT INTO sessions (id, tg_id, user_id, token_hash, created_at, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6)`, sess.ID, sess.TgID, sess.UserID, sess.TokenHash, sess.CreatedAt, sess.ExpiresAt)
	return err
}

// SessionByHash — см. Store.
func (s *PgStore) SessionByHash(ctx context.Context, h string) (*Session, error) {
	var sess Session
	var id string
	err := s.db.QueryRow(ctx, `SELECT id::text, tg_id, user_id, token_hash, created_at, expires_at, revoked_at
		FROM sessions WHERE token_hash = $1`, h).
		Scan(&id, &sess.TgID, &sess.UserID, &sess.TokenHash, &sess.CreatedAt, &sess.ExpiresAt, &sess.RevokedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("auth: session by hash: %w", err)
	}
	sess.ID = id
	return &sess, nil
}

// SessionExtend — см. Store.
func (s *PgStore) SessionExtend(ctx context.Context, id string, until time.Time) error {
	_, err := s.db.Exec(ctx, `UPDATE sessions SET expires_at = $1 WHERE id = $2::uuid`, until, id)
	return err
}

// SessionRevoke — см. Store.
func (s *PgStore) SessionRevoke(ctx context.Context, id string) error {
	_, err := s.db.Exec(ctx, `UPDATE sessions SET revoked_at = now() WHERE id = $1::uuid AND revoked_at IS NULL`, id)
	return err
}

// SessionRevokeAll — см. Store.
func (s *PgStore) SessionRevokeAll(ctx context.Context, tg int64) error {
	_, err := s.db.Exec(ctx, `UPDATE sessions SET revoked_at = now() WHERE tg_id = $1 AND revoked_at IS NULL`, tg)
	return err
}

// OIDCIdentityBySubject — см. Store.
func (s *PgStore) OIDCIdentityBySubject(ctx context.Context, issuer, subject string) (*OIDCIdentity, error) {
	var id OIDCIdentity
	err := s.db.QueryRow(ctx, `SELECT issuer, subject, tg_id, email, name, created_at
FROM oidc_identities WHERE issuer = $1 AND subject = $2`, issuer, subject).
		Scan(&id.Issuer, &id.Subject, &id.TgID, &id.Email, &id.Name, &id.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("auth: oidc identity: %w", err)
	}
	return &id, nil
}

// OIDCIdentityUpsertTG — см. Store: повторная привязка того же tg перезаписывает subject;
// subject, занятый другим tg, — ErrIdentityTaken (unique issuer+subject).
func (s *PgStore) OIDCIdentityUpsertTG(ctx context.Context, id *OIDCIdentity) error {
	_, err := s.db.Exec(ctx, `INSERT INTO oidc_identities (issuer, subject, tg_id, email, name)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (issuer, tg_id) DO UPDATE
SET subject = EXCLUDED.subject, email = EXCLUDED.email, name = EXCLUDED.name, last_login_at = now()`,
		id.Issuer, id.Subject, id.TgID, id.Email, id.Name)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return ErrIdentityTaken
		}
		return fmt.Errorf("auth: oidc identity upsert: %w", err)
	}
	return nil
}

// OIDCIdentityTouch — см. Store.
func (s *PgStore) OIDCIdentityTouch(ctx context.Context, issuer, subject string) error {
	_, err := s.db.Exec(ctx, `UPDATE oidc_identities SET last_login_at = now() WHERE issuer = $1 AND subject = $2`, issuer, subject)
	return err
}

var _ Store = (*PgStore)(nil)
