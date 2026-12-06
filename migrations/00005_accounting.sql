-- +goose Up
-- Двойная запись: план счетов, журнал, строки, закрытые периоды, курсы, VIES-кэш.
-- Легаси ledger/ledger_lines — расчёты «кто кому должен», не план счетов; эти таблицы отдельные.
CREATE TABLE IF NOT EXISTS acct_accounts (
    tenant_id bigint NOT NULL,
    firm_id bigint NOT NULL,
    code text NOT NULL,
    name text NOT NULL,
    kind text NOT NULL CHECK (kind IN ('asset','liability','equity','revenue','expense')),
    vat_code text NOT NULL DEFAULT '',
    active boolean NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, firm_id, code),
    FOREIGN KEY (tenant_id, firm_id) REFERENCES firms (tenant_id, id)
);

CREATE TABLE IF NOT EXISTS acct_journal (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id bigint NOT NULL,
    firm_id bigint NOT NULL,
    entry_date date NOT NULL,
    memo text NOT NULL DEFAULT '',
    source text NOT NULL CHECK (source IN ('document','manual','bank','opening')),
    source_id text NOT NULL DEFAULT '',
    status text NOT NULL DEFAULT 'draft' CHECK (status IN ('draft','posted','void')),
    currency text NOT NULL DEFAULT 'EUR' CHECK (length(currency) = 3),
    fx_rate numeric(18,8) NOT NULL DEFAULT 1 CHECK (fx_rate > 0),
    created_by bigint,
    created_at timestamptz NOT NULL DEFAULT now(),
    posted_at timestamptz,
    FOREIGN KEY (tenant_id, firm_id) REFERENCES firms (tenant_id, id)
);
CREATE UNIQUE INDEX IF NOT EXISTS acct_journal_source_idx
    ON acct_journal (tenant_id, firm_id, source, source_id) WHERE status <> 'void';
CREATE INDEX IF NOT EXISTS acct_journal_period_idx
    ON acct_journal (tenant_id, firm_id, entry_date, status);

CREATE TABLE IF NOT EXISTS acct_journal_lines (
    journal_id uuid NOT NULL REFERENCES acct_journal (id) ON DELETE CASCADE,
    line_no integer NOT NULL CHECK (line_no > 0),
    tenant_id bigint NOT NULL,
    firm_id bigint NOT NULL,
    account_code text NOT NULL,
    debit numeric(18,2) NOT NULL DEFAULT 0 CHECK (debit >= 0),
    credit numeric(18,2) NOT NULL DEFAULT 0 CHECK (credit >= 0),
    currency text NOT NULL DEFAULT 'EUR',
    amount_base numeric(18,2) NOT NULL DEFAULT 0,
    vat_code text NOT NULL DEFAULT '',
    party_name text NOT NULL DEFAULT '',
    memo text NOT NULL DEFAULT '',
    PRIMARY KEY (journal_id, line_no),
    CHECK (debit = 0 OR credit = 0),
    CHECK (debit > 0 OR credit > 0),
    FOREIGN KEY (tenant_id, firm_id, account_code) REFERENCES acct_accounts (tenant_id, firm_id, code)
);
CREATE INDEX IF NOT EXISTS acct_journal_lines_account_idx
    ON acct_journal_lines (tenant_id, firm_id, account_code);

CREATE TABLE IF NOT EXISTS acct_periods (
    tenant_id bigint NOT NULL,
    firm_id bigint NOT NULL,
    period date NOT NULL CHECK (period = date_trunc('month', period)::date),
    closed boolean NOT NULL DEFAULT false,
    closed_at timestamptz,
    closed_by bigint,
    PRIMARY KEY (tenant_id, firm_id, period)
);

CREATE TABLE IF NOT EXISTS acct_fx_rates (
    rate_date date NOT NULL,
    currency text NOT NULL,
    rate numeric(18,8) NOT NULL CHECK (rate > 0),
    fetched_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (rate_date, currency)
);

CREATE TABLE IF NOT EXISTS acct_vies_cache (
    vat_no text PRIMARY KEY,
    valid boolean NOT NULL,
    name text NOT NULL DEFAULT '',
    checked_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL
);

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION acct_journal_must_balance() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF (SELECT COALESCE(SUM(debit),0) - COALESCE(SUM(credit),0)
          FROM acct_journal_lines WHERE journal_id = NEW.id) <> 0 THEN
        RAISE EXCEPTION 'acct_journal % is not balanced', NEW.id;
    END IF;
    RETURN NEW;
END $$;
-- +goose StatementEnd

DROP TRIGGER IF EXISTS acct_journal_balance ON acct_journal;
CREATE CONSTRAINT TRIGGER acct_journal_balance
    AFTER UPDATE ON acct_journal
    DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW WHEN (NEW.status = 'posted' AND OLD.status <> 'posted')
    EXECUTE FUNCTION acct_journal_must_balance();

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION acct_lines_locked() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    jid uuid;
BEGIN
    IF TG_OP = 'DELETE' THEN
        jid := OLD.journal_id;
    ELSE
        jid := NEW.journal_id;
    END IF;
    IF EXISTS (SELECT 1 FROM acct_journal WHERE id = jid AND status = 'posted') THEN
        RAISE EXCEPTION 'journal % is posted', jid;
    END IF;
    IF TG_OP = 'DELETE' THEN
        RETURN OLD;
    END IF;
    RETURN NEW;
END $$;
-- +goose StatementEnd

DROP TRIGGER IF EXISTS acct_lines_locked_trg ON acct_journal_lines;
CREATE TRIGGER acct_lines_locked_trg
    BEFORE INSERT OR UPDATE OR DELETE ON acct_journal_lines
    FOR EACH ROW EXECUTE FUNCTION acct_lines_locked();

CREATE SCHEMA IF NOT EXISTS bi;

CREATE OR REPLACE VIEW bi.trial_balance AS
SELECT l.tenant_id, l.firm_id, date_trunc('month', j.entry_date)::date AS period,
       l.account_code, a.name, a.kind,
       sum(l.debit) AS debit, sum(l.credit) AS credit,
       sum(l.debit - l.credit) AS balance
FROM acct_journal_lines l
JOIN acct_journal j ON j.id = l.journal_id AND j.status = 'posted'
JOIN acct_accounts a ON a.tenant_id = l.tenant_id AND a.firm_id = l.firm_id AND a.code = l.account_code
GROUP BY 1,2,3,4,5,6;

CREATE OR REPLACE VIEW bi.vat_report AS
SELECT l.tenant_id, l.firm_id, date_trunc('month', j.entry_date)::date AS period,
       l.vat_code,
       sum(l.debit) AS debit, sum(l.credit) AS credit, sum(l.debit - l.credit) AS balance
FROM acct_journal_lines l
JOIN acct_journal j ON j.id = l.journal_id AND j.status = 'posted'
WHERE l.vat_code <> ''
GROUP BY 1,2,3,4;

CREATE OR REPLACE VIEW bi.pnl AS
SELECT l.tenant_id, l.firm_id, date_trunc('month', j.entry_date)::date AS period,
       sum(CASE WHEN a.kind = 'revenue' THEN l.credit - l.debit ELSE 0 END) AS revenue,
       sum(CASE WHEN a.kind = 'expense' THEN l.debit - l.credit ELSE 0 END) AS expense,
       sum(CASE WHEN a.kind = 'revenue' THEN l.credit - l.debit
                WHEN a.kind = 'expense' THEN l.debit - l.credit ELSE 0 END) AS profit
FROM acct_journal_lines l
JOIN acct_journal j ON j.id = l.journal_id AND j.status = 'posted'
JOIN acct_accounts a ON a.tenant_id = l.tenant_id AND a.firm_id = l.firm_id AND a.code = l.account_code
WHERE a.kind IN ('revenue','expense')
GROUP BY 1,2,3;

-- +goose Down
DROP SCHEMA IF EXISTS bi CASCADE;
DROP TRIGGER IF EXISTS acct_lines_locked_trg ON acct_journal_lines;
DROP TRIGGER IF EXISTS acct_journal_balance ON acct_journal;
DROP FUNCTION IF EXISTS acct_lines_locked();
DROP FUNCTION IF EXISTS acct_journal_must_balance();
DROP TABLE IF EXISTS acct_vies_cache;
DROP TABLE IF EXISTS acct_fx_rates;
DROP TABLE IF EXISTS acct_periods;
DROP TABLE IF EXISTS acct_journal_lines;
DROP TABLE IF EXISTS acct_journal;
DROP TABLE IF EXISTS acct_accounts;
