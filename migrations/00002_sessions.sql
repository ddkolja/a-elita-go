-- +goose Up
-- Серверные сессии Go (D5): отзываемые, 7 суток со скользящим продлением.
-- Таблица живёт в схеме легаси (search_path из DSN). Сессия привязана к telegram-id:
-- платформенный владелец и владелец тенанта могут не иметь строки в users
-- (бутстрап по ALLOWED_TG_IDS / tenants.owner_tg в admin.py:1030-1040).
CREATE TABLE sessions (
    id          uuid PRIMARY KEY,
    tg_id       bigint NOT NULL,
    user_id     bigint REFERENCES users(id),
    token_hash  text NOT NULL UNIQUE,
    created_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz NOT NULL,
    revoked_at  timestamptz
);

CREATE INDEX sessions_tg_idx ON sessions (tg_id);

-- +goose Down
DROP TABLE sessions;
