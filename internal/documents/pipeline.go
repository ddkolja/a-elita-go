// Package documents — пайплайн распознавания (фаза 4.9): перенос pipeline.py 1:1 на Go.
// Детерминированные правила (internal/rules), без ML/LLM. Ручные правки (source='user',
// verified=true) никогда не перезаписываются авто-распознаванием.
package documents

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ddkolja/a-elita-go/internal/documents/extract"
	"github.com/ddkolja/a-elita-go/internal/documents/jobs"
	"github.com/ddkolja/a-elita-go/internal/einvoice"
	"github.com/ddkolja/a-elita-go/internal/rules"
)

// FactFields — pipeline.py:23-27 (порядок важен для audit).
var FactFields = []string{
	"doc_number", "doc_date", "period_text", "amount_net", "amount_tax",
	"amount_total", "currency", "vat_rate", "vendor", "buyer", "tax_no",
	"iban", "doc_type", "items_count", "reporting_period",
}

// KindByType — pipeline.py:28-33.
var KindByType = map[string]string{
	"proforma": "proforma", "credit_note": "credit_note", "receipt": "receipt",
	"bank_doc": "bank", "payment_confirm": "payment", "customs": "customs",
	"transport": "transport", "act": "act", "contract": "contract",
	"tax_doc": "tax", "invoice_in": "invoice", "invoice_out": "invoice",
}

// TypeLabels — заголовок по типу (pipeline.py:206-210).
var TypeLabels = map[string]string{
	"invoice": "Инвойс", "proforma": "Проформа", "receipt": "Чек",
	"credit_note": "Кредит-нота", "bank_doc": "Банковский документ",
	"payment_confirm": "Подтверждение оплаты", "customs": "Таможенный документ",
	"transport": "Транспортный документ", "contract": "Договор",
	"act": "Акт", "tax_doc": "Налоговый документ",
}

// RulesVersion — версия детерминированных правил (audit + kv.rules_version).
const RulesVersion = "go-2026.12-4.2"

const (
	maxTextPages   = 40
	errorFactLimit = 400
	vendorTitleCut = 40
	minTitleParts  = 2
	kindMinConf    = 0.7
	weakFactConf   = 0.6
	periodFactConf = 0.9
	receivedConf   = 0.5

	statusDone     = "done"
	statusSkipped  = "skipped"
	statusError    = "error"
	statusNeedsRev = "needs_review"
	periodManual   = "manual"
	sourceRule     = "rule"
	fieldError     = "error"
	kindOther      = "other"
)

// Ошибки пайплайна (сообщения — как в Python).
//
// Сообщения ошибок — дословно как в pipeline.py (parity логов и факта 'error').

//lint:ignore ST1005 сообщение как в pipeline.py
var ErrBadPath = errors.New(pyMsgBadPath) //nolint:staticcheck // ST1005: сообщение как в pipeline.py

//lint:ignore ST1005 сообщение как в pipeline.py
var ErrOriginalGone = errors.New(pyMsgOriginalGone) //nolint:staticcheck // ST1005: сообщение как в pipeline.py

//lint:ignore ST1005 сообщение как в pipeline.py
var ErrChecksum = errors.New(pyMsgChecksum) //nolint:staticcheck // ST1005: сообщение как в pipeline.py

var ErrNoText = errors.New(pyMsgNoText)

// Сообщения — дословно как в pipeline.py (parity логов и факта 'error').
const (
	pyMsgBadPath      = "Неверный путь файла"                      //nolint:misspell // русский текст
	pyMsgOriginalGone = "Оригинал недоступен"                      //nolint:misspell // русский текст
	pyMsgChecksum     = "Контрольная сумма оригинала не совпадает" //nolint:misspell // русский текст
	pyMsgNoText       = "текст не извлечён"                        //nolint:misspell // русский текст
)

// Result — результат ProcessDocument (pipeline.py:83,240).
type Result struct {
	Status       string `json:"status"`
	Reason       string `json:"reason,omitempty"`
	Engine       string `json:"engine,omitempty"`
	Chars        int    `json:"chars,omitempty"`
	PeriodSource string `json:"period_source,omitempty"`
	NeedsReview  bool   `json:"needs_review,omitempty"`
}

// record — document_records + stored_files (pipeline.py:58-66).
type record struct {
	TenantID        int64
	ID              string
	FirmID          int64
	Kind            string
	ReceivedAt      time.Time
	ReportingPeriod *time.Time
	PeriodSource    string
	StorageKey      string
	OriginalName    string
	MimeType        string
	SHA256          string
}

// Pipeline — пайплайн поверх пула и каталога оригиналов.
type Pipeline struct {
	db      *pgxpool.Pool
	uploads string
	options extract.Options
}

// New — пайплайн; uploadsDir — корень хранилища оригиналов (settings.uploads_path).
func New(db *pgxpool.Pool, uploadsDir string) *Pipeline {
	return &Pipeline{db: db, uploads: uploadsDir, options: extract.Default()}
}

// SetOptions — параметры экстракции (тесты).
func (p *Pipeline) SetOptions(o extract.Options) { p.options = o }

// loadRecord — pipeline.py:58-66.
func (p *Pipeline) loadRecord(ctx context.Context, tenantID int64, documentID string) (record, bool, error) {
	var r record
	err := p.db.QueryRow(ctx, `SELECT d.tenant_id, d.firm_id, d.kind, d.received_at, d.reporting_period, d.period_source,
	    f.storage_key, f.original_name, f.mime_type, f.sha256
	    FROM document_records d JOIN stored_files f ON f.tenant_id=d.tenant_id AND f.id=d.file_id
	    WHERE d.tenant_id=$1 AND d.id=$2`, tenantID, documentID).
		Scan(&r.TenantID, &r.FirmID, &r.Kind, &r.ReceivedAt, &r.ReportingPeriod, &r.PeriodSource,
			&r.StorageKey, &r.OriginalName, &r.MimeType, &r.SHA256)
	if errors.Is(err, pgx.ErrNoRows) {
		return record{}, false, nil
	}
	if err != nil {
		return record{}, false, fmt.Errorf("pipeline record: %w", err)
	}
	r.ID = documentID
	return r, true, nil
}

// firmNames — названия своих фирм (pipeline.py:69-73).
func (p *Pipeline) firmNames(ctx context.Context, r record) ([]string, error) {
	rows, err := p.db.Query(ctx, `SELECT name FROM firms WHERE tenant_id=$1 AND id=$2`, r.TenantID, r.FirmID)
	if err != nil {
		return nil, fmt.Errorf("pipeline firms: %w", err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		names = append(names, n)
	}
	return names, rows.Err()
}

// resolveOriginal — pipeline.py:44-50: только имя файла в uploads, без symlink, обычный файл.
func (p *Pipeline) resolveOriginal(storageKey string) (string, error) {
	if storageKey == "" || filepath.Base(storageKey) != storageKey || storageKey == "." || storageKey == ".." {
		return "", ErrBadPath
	}
	path := filepath.Join(p.uploads, storageKey)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", ErrOriginalGone
	}
	return path, nil
}

// sha256File — pipeline.py:36-41.
func sha256File(path string) (string, error) {
	f, err := os.Open(path) //nolint:gosec // путь из БД, проверен resolveOriginal
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ProcessDocument — распознать один документ; идемпотентно по (document, sha256) (pipeline.py:53-118).
func (p *Pipeline) ProcessDocument(ctx context.Context, tenantID int64, documentID string) (Result, error) {
	rec, ok, err := p.loadRecord(ctx, tenantID, documentID)
	if err != nil {
		return Result{}, err
	}
	if !ok {
		return Result{Status: statusSkipped, Reason: "document not found"}, nil
	}
	names, err := p.firmNames(ctx, rec)
	if err != nil {
		return Result{}, err
	}
	path, err := p.resolveOriginal(rec.StorageKey)
	if err != nil {
		return Result{}, err
	}
	sum, err := sha256File(path)
	if err != nil {
		return Result{}, err
	}
	if sum != rec.SHA256 {
		return Result{}, ErrChecksum
	}

	// XML e-invoice (UBL/Peppol) — суммы берём из тегов, OCR не нужен.
	if strings.EqualFold(filepath.Ext(path), ".xml") {
		if inv, ok, err := einvoice.ParseFile(path); err != nil {
			return Result{}, err
		} else if ok {
			text := inv.CanonicalText()
			facts := rules.FactsFromText(text, rec.OriginalName, names)
			inv.Override(facts)
			return p.applyAll(ctx, rec, facts, "ubl", text, []string{text}, 0, 0)
		}
	}

	xr, xerr := extract.Extract(ctx, path, rec.MimeType, p.options)
	xr = extract.Sanitize(xr)
	text := xr.Text
	engine := xr.Engine
	if engine == "" {
		engine = "unknown"
	}
	result := Result{Engine: engine, Chars: len(text)}
	if xerr != nil || strings.TrimSpace(text) == "" {
		msg := ErrNoText.Error()
		if xerr != nil {
			msg = xerr.Error()
		}
		if err := p.markError(ctx, rec, msg); err != nil {
			return Result{}, err
		}
		result.Status = statusError
		return result, nil
	}

	pages := xr.Pages
	if len(pages) > maxTextPages {
		pages = pages[:maxTextPages]
	}
	facts := rules.FactsFromText(text, rec.OriginalName, names)
	return p.applyAll(ctx, rec, facts, engine, text, pages, xr.OCRConfidence, xr.OCRMinConfidence)
}

// applyAll — транзакция: extraction upsert + факты + record + line items + audit.
func (p *Pipeline) applyAll(ctx context.Context, rec record, facts *rules.Facts, engine, text string, pages []string, ocrConf, ocrMin float64) (Result, error) {
	tx, err := p.db.Begin(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("pipeline begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := upsertExtraction(ctx, tx, rec, engine, text, pages, ocrConf, ocrMin); err != nil {
		return Result{}, err
	}
	res, err := ApplyAnalysis(ctx, tx, rec, facts, engine, text)
	if err != nil {
		return Result{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Result{}, fmt.Errorf("pipeline commit: %w", err)
	}
	return res, nil
}

// upsertExtraction — pipeline.py:103-112.
func upsertExtraction(ctx context.Context, tx pgx.Tx, rec record, engine, text string, pages []string, ocrConf, ocrMin float64) error {
	pagesJSON, err := json.Marshal(pages)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO document_extractions(tenant_id,document_id,file_sha256,engine,page_count,text,text_pages,ocr_confidence,ocr_min_confidence)
	    VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
	    ON CONFLICT (tenant_id,document_id,file_sha256,engine) DO UPDATE SET
	        page_count=EXCLUDED.page_count, text=EXCLUDED.text, text_pages=EXCLUDED.text_pages,
	        ocr_confidence=EXCLUDED.ocr_confidence, ocr_min_confidence=EXCLUDED.ocr_min_confidence,
	        created_at=now()`,
		rec.TenantID, rec.ID, rec.SHA256, engine, len(pages), text, pagesJSON, ocrConf, ocrMin)
	if err != nil {
		return fmt.Errorf("pipeline extraction: %w", err)
	}
	return nil
}

// markError — pipeline.py:85-101: пустой текст/ошибка → документ error + факт 'error'.
func (p *Pipeline) markError(ctx context.Context, rec record, msg string) error {
	if len(msg) > errorFactLimit {
		msg = msg[:errorFactLimit]
	}
	tx, err := p.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `UPDATE document_records SET processing_status='error', updated_at=now()
	    WHERE tenant_id=$1 AND id=$2`, rec.TenantID, rec.ID); err != nil {
		return fmt.Errorf("pipeline error status: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO document_facts(tenant_id,document_id,field,value,confidence,source)
	    VALUES ($1,$2,'error',$3,0,'rule')
	    ON CONFLICT (tenant_id,document_id,field) DO UPDATE SET
	        value=EXCLUDED.value, confidence=0, source='rule', updated_at=now()`, rec.TenantID, rec.ID, msg); err != nil {
		return fmt.Errorf("pipeline error fact: %w", err)
	}
	return tx.Commit(ctx)
}

// toRulesDate — time.Time → rules.Date (UTC, как date в Python).
func toRulesDate(t time.Time) rules.Date {
	y, m, d := t.UTC().Date()
	return rules.Date{Y: y, M: int(m), D: d}
}

// ApplyAnalysis — факты → БД: период, kind, заголовок, line items, audit (pipeline.py:121-241).
// Вызывается и из воркера, и при пересчёте по сохранённому extraction (правила обновились).
// В Go статусы по D9: done / needs_review (Python писал 'ready'; CHECK 00003 допускает оба).
func ApplyAnalysis(ctx context.Context, tx pgx.Tx, rec record, facts *rules.Facts, engine, text string) (Result, error) {
	// Эстонские POS-чеки: до снимка значений, иначе новые факты не попадут в БД.
	posReceipt := applyReceiptFallback(facts, text)
	received := toRulesDate(rec.ReceivedAt)
	var docDate, periodText rules.Date
	var hasDocDate, hasPeriod bool
	if f, ok := facts.Get("doc_date"); ok && f.Value != "" {
		if d, ok := rules.ParseISO(f.Value); ok {
			docDate, hasDocDate = d, true
		}
	}
	if f, ok := facts.Get("period_text"); ok && f.Value != "" {
		if d, ok := rules.ParseISO(f.Value); ok {
			periodText, hasPeriod = d, true
		}
	}
	reporting, source, needsReview := rules.DecidePeriod(docDate, hasDocDate, periodText, hasPeriod, received)
	if rules.SuspiciousDocumentDate(docDate, hasDocDate, received) {
		needsReview = true
	}
	periodConf := periodFactConf
	if source == "received" {
		periodConf = receivedConf
	}
	facts.Put("reporting_period", reporting.ISO(), periodConf)

	// Слабые факты (<0.6) → needs_review (pipeline.py:156-159).
	var weak []string
	for _, field := range facts.Keys() {
		f := facts.Map()[field]
		if field != "_items_count" && f.Confidence < weakFactConf {
			weak = append(weak, field)
		}
	}
	if len(weak) > 0 {
		needsReview = true
	}

	collected := make([]string, 0, len(FactFields))
	for _, field := range FactFields {
		data, ok := facts.Get(field)
		if !ok {
			continue
		}
		collected = append(collected, field)
		// Ручные правки всегда важнее авто-значений (pipeline.py:167-177).
		_, err := tx.Exec(ctx, `INSERT INTO document_facts(tenant_id,document_id,field,value,confidence,source)
		    VALUES ($1,$2,$3,$4,$5,'rule')
		    ON CONFLICT (tenant_id,document_id,field) DO UPDATE SET
		        value=EXCLUDED.value, confidence=EXCLUDED.confidence, source='rule', updated_at=now()
		    WHERE document_facts.source<>'user' OR NOT document_facts.verified`,
			rec.TenantID, rec.ID, field, data.Value, data.Confidence)
		if err != nil {
			return Result{}, fmt.Errorf("pipeline fact %s: %w", field, err)
		}
	}
	// Правила перестали видеть поле → удалить устаревшее авто-значение (pipeline.py:178-183).
	if _, err := tx.Exec(ctx, `DELETE FROM document_facts WHERE tenant_id=$1 AND document_id=$2
	    AND source<>'user' AND NOT (field = ANY($3))`, rec.TenantID, rec.ID, collected); err != nil {
		return Result{}, fmt.Errorf("pipeline facts cleanup: %w", err)
	}

	values := make(map[string]string, len(collected))
	for _, field := range collected {
		if f, ok := facts.Get(field); ok {
			values[field] = f.Value
		}
	}
	critical, err := applyChecks(ctx, tx, rec, values)
	if err != nil {
		return Result{}, err
	}
	if critical {
		needsReview = true
	}

	// kind: только если other/пусто/тот же и conf ≥ 0.7 (pipeline.py:185-189).
	newKind := ""
	kindConf := 0.0
	if f, ok := facts.Get("doc_type"); ok {
		newKind = KindByType[f.Value]
		kindConf = f.Confidence
	}
	kind := rec.Kind
	if newKind != "" && (kind == kindOther || kind == "" || kind == newKind || posReceipt) && kindConf >= kindMinConf {
		kind = newKind
	}
	// Бумажный чек (фото) — всегда чек: OCR может прочитать «Arve» на кассовой ленте,
	// но документ с телефона — это чек, а не счёт (правило владельца).
	if kind != "receipt" && strings.HasPrefix(rec.MimeType, "image/") {
		kind = "receipt"
	}

	// Период, выбранный вручную ('manual'), никогда не заменяется (pipeline.py:191-203).
	status := statusDone
	if needsReview {
		status = statusNeedsRev
	}
	var docDateArg *time.Time
	if hasDocDate {
		t := time.Date(docDate.Y, time.Month(docDate.M), docDate.D, 0, 0, 0, 0, time.UTC)
		docDateArg = &t
	}
	period := time.Date(reporting.Y, time.Month(reporting.M), reporting.D, 0, 0, 0, 0, time.UTC)
	if _, err := tx.Exec(ctx, `UPDATE document_records SET kind=$3, processing_status=$4,
	    document_date=COALESCE($5,document_date),
	    reporting_period=CASE WHEN period_source='manual' THEN reporting_period ELSE $6 END,
	    period_source=CASE WHEN period_source='manual' THEN 'manual' ELSE $7 END,
	    needs_review=$8, updated_at=now()
	    WHERE tenant_id=$1 AND id=$2`,
		rec.TenantID, rec.ID, kind, status, docDateArg, period, source, needsReview); err != nil {
		return Result{}, fmt.Errorf("pipeline record update: %w", err)
	}

	// Заголовок из распознанного (pipeline.py:204-230).
	title := BuildTitle(facts)
	if title != "" {
		if _, err := tx.Exec(ctx, `UPDATE document_records SET title=$3 WHERE tenant_id=$1 AND id=$2
		    AND (title='' OR title=$4)`, rec.TenantID, rec.ID, title, rec.OriginalName); err != nil {
			return Result{}, fmt.Errorf("pipeline title: %w", err)
		}
	}

	// Распознанный чек сразу попадает в реестр «Чеки» с суммой и НДС к возврату.
	if err := syncReceiptExpense(ctx, tx, rec, facts, kind, title); err != nil {
		return Result{}, err
	}

	// Позиции (D16): пересобираются по тексту при каждом распознавании.
	if err := replaceLineItems(ctx, tx, rec, text); err != nil {
		return Result{}, err
	}

	// Audit (pipeline.py:231-239) + rules_version (ТЗ §17).
	detail := map[string]any{
		"engine":        engine,
		"chars":         len(text),
		"facts":         collected,
		"period_source": source,
		"needs_review":  needsReview,
		"weak_fields":   weak,
		"rules_version": RulesVersion,
	}
	detailJSON, _ := json.Marshal(detail)
	if _, err := tx.Exec(ctx, `INSERT INTO document_audit_events(tenant_id,document_id,actor_user_id,action,detail)
	    VALUES ($1,$2,NULL,'recognition',$3)`, rec.TenantID, rec.ID, detailJSON); err != nil {
		return Result{}, fmt.Errorf("pipeline audit: %w", err)
	}
	return Result{Status: "ready", Engine: engine, Chars: len(text), PeriodSource: source, NeedsReview: needsReview}, nil
}

// BuildTitle — заголовок по типу, номеру, продавцу и сумме (pipeline.py:204-224); "" если < 2 частей.
func BuildTitle(facts *rules.Facts) string {
	var parts []string
	if f, ok := facts.Get("doc_type"); ok && TypeLabels[f.Value] != "" {
		parts = append(parts, TypeLabels[f.Value])
	}
	if f, ok := facts.Get("doc_number"); ok && f.Value != "" {
		parts = append(parts, "№"+f.Value)
	}
	if f, ok := facts.Get("vendor"); ok && f.Value != "" {
		v := []rune(f.Value)
		if len(v) > vendorTitleCut {
			v = v[:vendorTitleCut]
		}
		parts = append(parts, string(v))
	}
	if f, ok := facts.Get("amount_total"); ok && f.Value != "" {
		cur := ""
		if c, ok := facts.Get("currency"); ok {
			cur = c.Value
		}
		parts = append(parts, strings.TrimSpace(f.Value+" "+cur))
	}
	if len(parts) < minTitleParts {
		return ""
	}
	return strings.Join(parts, " — ")
}

// replaceLineItems — D16: позиции документа из текста (rules.LineItems).
func replaceLineItems(ctx context.Context, tx pgx.Tx, rec record, text string) error {
	items := rules.LineItems(text)
	if _, err := tx.Exec(ctx, `DELETE FROM document_line_items WHERE tenant_id=$1 AND document_id=$2`,
		rec.TenantID, rec.ID); err != nil {
		return fmt.Errorf("pipeline line items delete: %w", err)
	}
	for i, it := range items {
		if _, err := tx.Exec(ctx, `INSERT INTO document_line_items(tenant_id,document_id,position,name,qty,unit_price,amount,currency)
		    VALUES ($1,$2,$3,$4, NULLIF($5,'')::numeric, NULLIF($6,'')::numeric, NULLIF($7,'')::numeric, '')`,
			rec.TenantID, rec.ID, i+1, it.Name, it.Qty, it.UnitPrice, it.Amount); err != nil {
			return fmt.Errorf("pipeline line item %d: %w", i+1, err)
		}
	}
	return nil
}

// Process — адаптер jobs.Processor: outcome = Result.Status ("ready"/"skipped"/"error").
// Статус error не является ошибкой попытки (документ помечен, повторов не нужно).
func (p *Pipeline) Process(ctx context.Context, j jobs.Job) (string, error) {
	res, err := p.ProcessDocument(ctx, j.TenantID, j.DocumentID)
	if err != nil {
		return "", err
	}
	return res.Status, nil
}
