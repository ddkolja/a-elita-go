-- +goose Up
-- OCR-уверенность страницы и проверки реквизитов (валидация не входит в golden-набор правил).
ALTER TABLE document_extractions ADD COLUMN IF NOT EXISTS ocr_confidence numeric(5,2);
ALTER TABLE document_extractions ADD COLUMN IF NOT EXISTS ocr_min_confidence numeric(5,2);

CREATE TABLE IF NOT EXISTS document_checks (
    tenant_id bigint NOT NULL,
    document_id uuid NOT NULL,
    code text NOT NULL,
    ok boolean NOT NULL,
    detail text NOT NULL DEFAULT '',
    checked_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, document_id, code),
    FOREIGN KEY (tenant_id, document_id) REFERENCES document_records (tenant_id, id) ON DELETE CASCADE
);

-- +goose Down
DROP TABLE IF EXISTS document_checks;
ALTER TABLE document_extractions DROP COLUMN IF EXISTS ocr_min_confidence;
ALTER TABLE document_extractions DROP COLUMN IF EXISTS ocr_confidence;
