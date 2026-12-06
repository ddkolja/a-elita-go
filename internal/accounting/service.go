package accounting

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"
)

// Ошибки проведения.
var (
	ErrNotDraft      = errors.New("journal is not draft")
	ErrPeriodClosed  = errors.New("accounting period is closed")
	ErrNotVerified   = errors.New("document facts are not verified")
	ErrNoTemplate    = errors.New("no posting template for document kind")
	ErrAmountsAbsent = errors.New("document amounts are incomplete")
)

// Service — черновики и проведение поверх пула.
type Service struct {
	db *pgxpool.Pool
}

func New(db *pgxpool.Pool) *Service { return &Service{db: db} }

type fact struct {
	value    string
	verified bool
}

type docRecord struct {
	TenantID, FirmID int64
	ID               string
	Kind             string
	Date             time.Time
	Facts            map[string]fact
}

func (s *Service) loadDoc(ctx context.Context, tenantID int64, documentID string) (docRecord, error) {
	var r docRecord
	var docDate, period *time.Time
	err := s.db.QueryRow(ctx, `SELECT tenant_id, firm_id, id::text, kind, document_date, reporting_period
	    FROM document_records WHERE tenant_id=$1 AND id=$2`, tenantID, documentID).
		Scan(&r.TenantID, &r.FirmID, &r.ID, &r.Kind, &docDate, &period)
	if err != nil {
		return r, fmt.Errorf("accounting load document: %w", err)
	}
	switch {
	case docDate != nil:
		r.Date = *docDate
	case period != nil:
		r.Date = *period
	}
	r.Facts = map[string]fact{}
	rows, err := s.db.Query(ctx, `SELECT field, value, verified FROM document_facts
	    WHERE tenant_id=$1 AND document_id=$2`, tenantID, documentID)
	if err != nil {
		return r, fmt.Errorf("accounting load facts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var field, value string
		var verified bool
		if err := rows.Scan(&field, &value, &verified); err != nil {
			return r, err
		}
		r.Facts[field] = fact{value: value, verified: verified}
	}
	return r, rows.Err()
}

func (r docRecord) money(field string) (decimal.Decimal, bool) {
	f, ok := r.Facts[field]
	if !ok || f.value == "" {
		return decimal.Zero, false
	}
	return parseMoney(f.value)
}

// markCheck — пометить документ непригодным к проводке (fx_required, amounts_incomplete).
func (s *Service) markCheck(ctx context.Context, tenantID int64, docID, code string) {
	_, _ = s.db.Exec(ctx, `INSERT INTO document_checks(tenant_id,document_id,code,ok,detail)
	    VALUES ($1,$2,$3,false,'')
	    ON CONFLICT (tenant_id,document_id,code) DO UPDATE SET ok=false, checked_at=now()`,
		tenantID, docID, code)
}

// DraftFromDocument — создать черновик журнала по распознанному документу.
// Идемпотентно: повторный вызов возвращает тот же journal id.
func (s *Service) DraftFromDocument(ctx context.Context, tenantID int64, documentID string) (id string, created bool, err error) {
	r, err := s.loadDoc(ctx, tenantID, documentID)
	if err != nil {
		return "", false, err
	}
	if _, ok := templateFor(r.Kind); !ok {
		return "", false, nil
	}
	if r.Date.IsZero() {
		s.markCheck(ctx, tenantID, documentID, "date_missing")
		return "", false, nil
	}
	currency := "EUR"
	if f, ok := r.Facts["currency"]; ok && f.value != "" {
		currency = f.value
	}
	if currency != "EUR" {
		s.markCheck(ctx, tenantID, documentID, "fx_required")
		return "", false, nil
	}
	total, okTotal := r.money("amount_total")
	net, okNet := r.money("amount_net")
	tax, okTax := r.money("amount_tax")
	if !okTotal || total.IsZero() {
		s.markCheck(ctx, tenantID, documentID, "amounts_incomplete")
		return "", false, nil
	}
	if !okNet && okTax {
		net, okNet = total.Sub(tax), true
	}
	if !okTax && okNet {
		tax, okTax = total.Sub(net), true
	}
	if !okNet || !okTax {
		s.markCheck(ctx, tenantID, documentID, "amounts_incomplete")
		return "", false, nil
	}

	doc := Doc{
		TenantID: r.TenantID, FirmID: r.FirmID, ID: r.ID, Kind: r.Kind, Date: r.Date,
		Currency: currency, Net: net, Tax: tax, Total: total,
		Vendor: r.Facts["vendor"].value, Buyer: r.Facts["buyer"].value,
		TaxNo: r.Facts["tax_no"].value, IBAN: r.Facts["iban"].value,
	}
	lines, err := buildLines(doc)
	if err != nil {
		return "", false, err
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return "", false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var existing string
	err = tx.QueryRow(ctx, `SELECT id::text FROM acct_journal
	    WHERE tenant_id=$1 AND firm_id=$2 AND source='document' AND source_id=$3 AND status<>'void'`,
		r.TenantID, r.FirmID, r.ID).Scan(&existing)
	if err == nil {
		return existing, false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", false, fmt.Errorf("accounting existing journal: %w", err)
	}
	if err := EnsureChart(ctx, tx, r.TenantID, r.FirmID); err != nil {
		return "", false, err
	}

	var journalID string
	err = tx.QueryRow(ctx, `INSERT INTO acct_journal
	    (tenant_id, firm_id, entry_date, memo, source, source_id, status, currency)
	    VALUES ($1,$2,$3,$4,'document',$5,'draft',$6) RETURNING id::text`,
		r.TenantID, r.FirmID, r.Date, "document "+r.ID, r.ID, currency).Scan(&journalID)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			_ = tx.Rollback(ctx)
			err = s.db.QueryRow(ctx, `SELECT id::text FROM acct_journal
			    WHERE tenant_id=$1 AND firm_id=$2 AND source='document' AND source_id=$3 AND status<>'void'`,
				r.TenantID, r.FirmID, r.ID).Scan(&journalID)
			if err == nil {
				return journalID, false, nil
			}
		}
		return "", false, fmt.Errorf("accounting insert journal: %w", err)
	}
	for i, l := range lines {
		base := l.Debit.Add(l.Credit)
		if _, err := tx.Exec(ctx, `INSERT INTO acct_journal_lines
		    (journal_id, line_no, tenant_id, firm_id, account_code, debit, credit, currency, amount_base, vat_code, party_name)
		    VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
			journalID, i+1, r.TenantID, r.FirmID, l.Account, l.Debit, l.Credit, currency, base, l.VatCode, l.Party); err != nil {
			return "", false, fmt.Errorf("accounting insert line %d: %w", i+1, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return "", false, fmt.Errorf("accounting commit draft: %w", err)
	}
	return journalID, true, nil
}

// Post — провести черновик: только draft, только открытый период,
// только документ с проверенными суммами. Баланс проверяет trigger в БД.
func (s *Service) Post(ctx context.Context, tenantID int64, journalID string) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var sourceID string
	var firmID int64
	var entryDate time.Time
	err = tx.QueryRow(ctx, `SELECT source_id, firm_id, entry_date FROM acct_journal
	    WHERE id=$1 AND tenant_id=$2 AND status='draft' FOR UPDATE`, journalID, tenantID).
		Scan(&sourceID, &firmID, &entryDate)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotDraft
	}
	if err != nil {
		return fmt.Errorf("accounting lock journal: %w", err)
	}

	var closed bool
	err = tx.QueryRow(ctx, `SELECT closed FROM acct_periods
	    WHERE tenant_id=$1 AND firm_id=$2 AND period=date_trunc('month',$3::date)::date`,
		tenantID, firmID, entryDate).Scan(&closed)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("accounting period: %w", err)
	}
	if closed {
		return ErrPeriodClosed
	}

	verified := map[string]bool{}
	rows, err := tx.Query(ctx, `SELECT field, verified FROM document_facts
	    WHERE tenant_id=$1 AND document_id=$2 AND field IN ('amount_total','amount_net')`,
		tenantID, sourceID)
	if err != nil {
		return fmt.Errorf("accounting facts: %w", err)
	}
	for rows.Next() {
		var f string
		var v bool
		if err := rows.Scan(&f, &v); err != nil {
			rows.Close()
			return err
		}
		verified[f] = v
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if !verified["amount_total"] {
		return ErrNotVerified
	}
	if v, present := verified["amount_net"]; present && !v {
		return ErrNotVerified
	}

	if _, err := tx.Exec(ctx, `UPDATE acct_journal SET status='posted', posted_at=now()
	    WHERE id=$1 AND tenant_id=$2`, journalID, tenantID); err != nil {
		return fmt.Errorf("accounting post: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("accounting commit post: %w", err)
	}
	return nil
}
