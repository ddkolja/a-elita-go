-- +goose Up
-- Фаза 4.6: D9 (статусы ТЗ §17), D16 (line items), FTS/trgm-поиск, DB-6 (индексы по FK), kv.rules_version.
-- Обратно совместимо: Python до переключения продолжает писать старые статусы — поэтому в Down
-- статусная колонка возвращается к старому CHECK.

-- 1. D9: статусы unprocessed/processing/ready/error + needs_review → pending/processing/done/needs_review/error.
--    Обратная совместимость (D14): CHECK допускает и старые значения ('unprocessed','ready') — Python
--    (пайплайн/routes) при откате продолжает писать их без ошибок; Go пишет только новые.
ALTER TABLE document_records DROP CONSTRAINT IF EXISTS document_records_processing_status_check;
UPDATE document_records SET processing_status = CASE
        WHEN processing_status = 'unprocessed' THEN 'pending'
        WHEN processing_status = 'ready' AND needs_review THEN 'needs_review'
        WHEN processing_status = 'ready' THEN 'done'
        ELSE processing_status
    END
    WHERE processing_status IN ('unprocessed', 'ready');
ALTER TABLE document_records
    ADD CONSTRAINT document_records_processing_status_check
    CHECK (processing_status IN ('pending', 'processing', 'done', 'needs_review', 'error', 'unprocessed', 'ready'));
ALTER TABLE document_records ALTER COLUMN processing_status SET DEFAULT 'pending';

-- 2. operation_date (ТЗ §17: дата операции), verified_at (когда подтверждено)
ALTER TABLE document_records ADD COLUMN IF NOT EXISTS operation_date date;
ALTER TABLE document_records ADD COLUMN IF NOT EXISTS verified_at timestamptz;

-- 3. D16: позиции документов (rules.LineItems)
CREATE TABLE IF NOT EXISTS document_line_items (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id   bigint NOT NULL,
    document_id uuid NOT NULL,
    position    integer NOT NULL,
    name        text NOT NULL,
    sku         text NOT NULL DEFAULT '',
    qty         numeric,
    unit_price  numeric,
    amount      numeric,
    currency    text NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT document_line_items_document_fk FOREIGN KEY (tenant_id, document_id)
        REFERENCES document_records (tenant_id, id) ON DELETE CASCADE,
    CONSTRAINT document_line_items_position_check CHECK (position > 0)
);
CREATE UNIQUE INDEX IF NOT EXISTS document_line_items_doc_pos_idx
    ON document_line_items (tenant_id, document_id, position);

-- 4. Поиск: tsvector по тексту извлечений + GIN, pg_trgm по значениям фактов (номера документов)
-- pg_trgm ставится в public (на проде его нет; в Down не удаляется — обратно совместимо)
CREATE EXTENSION IF NOT EXISTS pg_trgm WITH SCHEMA public;
ALTER TABLE document_extractions
    ADD COLUMN IF NOT EXISTS search_vector tsvector
    GENERATED ALWAYS AS (to_tsvector('simple', text)) STORED;
CREATE INDEX IF NOT EXISTS document_extractions_search_idx
    ON document_extractions USING gin (search_vector);
CREATE INDEX IF NOT EXISTS document_facts_value_trgm_idx
    ON document_facts USING gin (value public.gin_trgm_ops);

-- 5. DB-6: индексы по FK без индексов (список — 02-audit-database.md §6, сверено на проде 02.12.2026)
CREATE INDEX IF NOT EXISTS document_audit_events_actor_idx ON document_audit_events (tenant_id, actor_user_id);
CREATE INDEX IF NOT EXISTS document_comments_author_idx ON document_comments (tenant_id, author_user_id);
CREATE INDEX IF NOT EXISTS document_package_draft_items_doc_idx ON document_package_draft_items (tenant_id, document_id);
CREATE INDEX IF NOT EXISTS document_package_drafts_owner_idx ON document_package_drafts (tenant_id, owner_user_id);
CREATE INDEX IF NOT EXISTS document_package_items_doc_idx ON document_package_items (tenant_id, document_id, file_id);
CREATE INDEX IF NOT EXISTS document_package_transfers_confirmed_idx ON document_package_transfers (tenant_id, confirmed_by_user_id);
CREATE INDEX IF NOT EXISTS document_packages_creator_idx ON document_packages (tenant_id, created_by_user_id);
CREATE INDEX IF NOT EXISTS document_packages_firm_idx ON document_packages (tenant_id, firm_id);
CREATE INDEX IF NOT EXISTS document_packages_purpose_idx ON document_packages (tenant_id, purpose_id);
CREATE INDEX IF NOT EXISTS document_trade_links_trade_idx ON document_trade_links (firm_id, trade_id);
CREATE INDEX IF NOT EXISTS document_trade_links_doc_idx ON document_trade_links (tenant_id, document_id, firm_id);
CREATE INDEX IF NOT EXISTS document_jobs_doc_idx ON document_jobs (tenant_id, document_id);
CREATE INDEX IF NOT EXISTS stored_files_tenant_idx ON stored_files (tenant_id);

-- 6. Версия правил (kv — ключ/значение легаси)
INSERT INTO kv (k, v) VALUES ('rules_version', 'go-2026.12-4.2')
    ON CONFLICT (k) DO UPDATE SET v = EXCLUDED.v;

-- +goose Down
DELETE FROM kv WHERE k = 'rules_version';
DROP INDEX IF EXISTS stored_files_tenant_idx;
DROP INDEX IF EXISTS document_jobs_doc_idx;
DROP INDEX IF EXISTS document_trade_links_doc_idx;
DROP INDEX IF EXISTS document_trade_links_trade_idx;
DROP INDEX IF EXISTS document_packages_purpose_idx;
DROP INDEX IF EXISTS document_packages_firm_idx;
DROP INDEX IF EXISTS document_packages_creator_idx;
DROP INDEX IF EXISTS document_package_transfers_confirmed_idx;
DROP INDEX IF EXISTS document_package_items_doc_idx;
DROP INDEX IF EXISTS document_package_drafts_owner_idx;
DROP INDEX IF EXISTS document_package_draft_items_doc_idx;
DROP INDEX IF EXISTS document_comments_author_idx;
DROP INDEX IF EXISTS document_audit_events_actor_idx;
DROP INDEX IF EXISTS document_facts_value_trgm_idx;
DROP INDEX IF EXISTS document_extractions_search_idx;
ALTER TABLE document_extractions DROP COLUMN IF EXISTS search_vector;
DROP TABLE IF EXISTS document_line_items;
ALTER TABLE document_records DROP COLUMN IF EXISTS verified_at;
ALTER TABLE document_records DROP COLUMN IF EXISTS operation_date;
ALTER TABLE document_records DROP CONSTRAINT IF EXISTS document_records_processing_status_check;
UPDATE document_records SET processing_status = CASE
        WHEN processing_status = 'pending' THEN 'unprocessed'
        WHEN processing_status IN ('done', 'needs_review') THEN 'ready'
        ELSE processing_status
    END
    WHERE processing_status <> 'error';
ALTER TABLE document_records
    ADD CONSTRAINT document_records_processing_status_check
    CHECK (processing_status IN ('unprocessed', 'processing', 'ready', 'error'));
ALTER TABLE document_records ALTER COLUMN processing_status SET DEFAULT 'unprocessed';
