package auth

import (
	"context"
	"time"
)

// Store — хранилище, нужное домену auth. Интерфейс объявлен у потребителя
// (референс translator: пакет зависит от маленького интерфейса, а не от драйвера).
// Имена методов повторают функции db.py легаси, чтобы сверка была механической.
type Store interface {
	// UserByTg — db.user_by_tg.
	UserByTg(ctx context.Context, tgID int64) (*User, error)
	// UserByUsername — db.user_by_username (без lstrip/lower — это делает сервис).
	UserByUsername(ctx context.Context, lowerUsername string) (*User, error)
	// UserSetTgID — db.user_set_tgid: дозаписать реальный tg_id при первом входе.
	UserSetTgID(ctx context.Context, userID, tgID int64) error
	// UserAdd — db.user_add (первый вход незнакомца → менеджер без фирм и разделов).
	UserAdd(ctx context.Context, u *User) (int64, error)
	// TenantByOwner — db.tenant_by_owner.
	TenantByOwner(ctx context.Context, tgID int64) (*Tenant, error)
	// TenantFirmIDs — db.tenant_firm_ids: фирмы тенанта.
	TenantFirmIDs(ctx context.Context, tenantID int64) ([]int64, error)
	// TenantFirst — db.tenant_all()[0].
	TenantFirst(ctx context.Context) (*Tenant, error)
	// UserOwners — db.user_owners: владельцы тенанта (для уведомления о входе).
	UserOwners(ctx context.Context, tenantID *int64) ([]User, error)
	// SettingGet — db.setting_get; default — если ключа нет.
	SettingGet(ctx context.Context, key, def string) (string, error)

	SessionCreate(ctx context.Context, s *Session) error
	SessionByHash(ctx context.Context, tokenHash string) (*Session, error)
	SessionExtend(ctx context.Context, id string, until time.Time) error
	SessionRevoke(ctx context.Context, id string) error
	SessionRevokeAll(ctx context.Context, userID int64) error

	// OIDCIdentityBySubject — привязка по (issuer, subject); ErrNotFound, если нет.
	OIDCIdentityBySubject(ctx context.Context, issuer, subject string) (*OIDCIdentity, error)
	// OIDCIdentityUpsertTG — привязать subject к tg_id (повторная привязка того же tg
	// перезаписывает subject); чужой subject → ErrIdentityTaken.
	OIDCIdentityUpsertTG(ctx context.Context, id *OIDCIdentity) error
	// OIDCIdentityTouch — отметить успешный вход (last_login_at).
	OIDCIdentityTouch(ctx context.Context, issuer, subject string) error
}
