package documents

// Синхронизация оригиналов, сохранённых легаси-маршрутами Python, с библиотекой документов (4.14):
// порт app/documents/importer.py (backfill, advisory lock) и app/documents/sync.py (sync_telegram_file).
// Всё идемпотентно: повторный запуск ничего не дублирует и не меняет оригиналы.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// LegacyLockID — importer.LOCK_ID: один backfill на базу (Python и Go не конфликтуют).
const LegacyLockID = 617930558168363636

// legacySources — legacy.SOURCES (порядок важен для группировки: как в Python dict).
var legacySources = []struct{ name, sql string }{
	{"telegram", `SELECT i.id source_id, i.tenant_id, i.firm_id, i.filename,
        i.original_name, i.mime, i.file_hash, i.trade_id,
        i.created received_epoch, i.month reported_month, NULL::text kind
        FROM aelita_tg_inbox i WHERE i.filename IS NOT NULL AND i.filename <> ''`},
	{"diary_file", `SELECT x.id source_id, x.tenant_id,
        COALESCE(n.firm_id, i.firm_id) firm_id, x.filename,
        x.original_name, x.mime, NULL::text file_hash, NULL::bigint trade_id,
        x.created received_epoch, NULL::text reported_month, NULL::text kind
        FROM work_diary_event_files x
        LEFT JOIN work_diary_notes n ON x.source='note' AND n.id=x.source_id
        LEFT JOIN aelita_tg_inbox i ON x.source='message' AND i.id=x.source_id
        WHERE x.filename IS NOT NULL AND x.filename <> ''`},
	{"ingestion", `SELECT d.id source_id, f.tenant_id, d.firm_id,
        d.filename, d.original_name, NULL::text mime, d.file_hash, d.trade_id,
        d.created received_epoch, NULL::text reported_month, d.kind
        FROM document_ingestions d LEFT JOIN firms f ON f.id=d.firm_id
        WHERE d.filename IS NOT NULL AND d.filename <> ''`},
	{"trade_file", `SELECT x.id source_id, f.tenant_id, t.firm_id,
        x.filename, x.orig_name original_name, NULL::text mime,
        NULL::text file_hash, x.trade_id,
        x.created received_epoch, NULL::text reported_month, x.kind
        FROM trade_files x LEFT JOIN trades t ON t.id=x.trade_id
        LEFT JOIN firms f ON f.id=t.firm_id
        WHERE x.filename IS NOT NULL AND x.filename <> ''`},
	{"company_file", `SELECT x.id source_id, f.tenant_id, c.firm_id,
        x.filename, x.orig_name original_name, NULL::text mime,
        NULL::text file_hash, NULL::bigint trade_id,
        x.created received_epoch, NULL::text reported_month, x.kind
        FROM company_files x LEFT JOIN companies c ON c.id=x.company_id
        LEFT JOIN firms f ON f.id=c.firm_id
        WHERE x.filename IS NOT NULL AND x.filename <> ''`},
	{"platform_file", `SELECT x.id source_id, f.tenant_id, p.firm_id,
        x.filename, x.orig_name original_name, NULL::text mime,
        NULL::text file_hash, NULL::text trade_id,
        x.created received_epoch, NULL::text reported_month, NULL::text kind
        FROM platform_files x LEFT JOIN platforms p ON p.id=x.platform_id
        LEFT JOIN firms f ON f.id=p.firm_id
        WHERE x.filename IS NOT NULL AND x.filename <> ''`},
	{"expense_file", `SELECT e.id source_id, f.tenant_id, e.firm_id,
        e.receipt_file filename, e.receipt_file original_name,
        NULL::text mime, e.file_hash, e.trade_id,
        e.ts received_epoch, NULL::text reported_month, e.doc_kind kind
        FROM expenses e LEFT JOIN firms f ON f.id=e.firm_id
        WHERE e.receipt_file IS NOT NULL AND e.receipt_file <> ''`},
}

// BackfillStats — counts из importer.backfill.
type BackfillStats struct {
	FilesChecked       int `json:"files_checked"`
	StoredFilesCreated int `json:"stored_files_created"`
	DocumentsCreated   int `json:"documents_created"`
	SourcesLinked      int `json:"sources_linked"`
	AlreadyLinkedFiles int `json:"already_linked_files"`
}

type legacyRow struct {
	SourceType                          string
	SourceID                            int64
	TenantID, FirmID                    *int64
	Filename, OriginalName              string
	Mime, FileHash, ReportedMonth, Kind *string
	TradeID                             *int64
	ReceivedEpoch                       *int64
}

var monthRE = regexp.MustCompile(`^\d{4}-\d{2}$`)

// Backfill — идемпотентная проекция легаси-файлов в библиотеку (importer.backfill).
// Один caller на базу: pg_advisory_xact_lock. Любая ошибка → откат всей транзакции, оригиналы не тронуты.
func Backfill(ctx context.Context, db *pgxpool.Pool, uploads string) (BackfillStats, error) {
	var st BackfillStats
	err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		var schema string
		if err := tx.QueryRow(ctx, "SELECT current_schema()").Scan(&schema); err != nil {
			return fmt.Errorf("backfill schema: %w", err)
		}
		if schema == "public" || schema == "pg_catalog" {
			return fmt.Errorf("refusing schema %q", schema)
		}
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", LegacyLockID); err != nil {
			return fmt.Errorf("backfill lock: %w", err)
		}
		type key struct {
			tenant   int64
			filename string
		}
		groups := map[key][]legacyRow{}
		var keys []key
		for _, src := range legacySources {
			rows, err := tx.Query(ctx, src.sql)
			if err != nil {
				return fmt.Errorf("backfill source %s: %w", src.name, err)
			}
			for rows.Next() {
				r := legacyRow{SourceType: src.name}
				if err := rows.Scan(&r.SourceID, &r.TenantID, &r.FirmID, &r.Filename, &r.OriginalName, &r.Mime, &r.FileHash,
					&r.TradeID, &r.ReceivedEpoch, &r.ReportedMonth, &r.Kind); err != nil {
					rows.Close()
					return err
				}
				if r.TenantID == nil || r.FirmID == nil {
					rows.Close()
					return fmt.Errorf("unresolved tenant/firm for %s:%d", src.name, r.SourceID)
				}
				if _, _, err := FileState(uploads, r.Filename); err != nil {
					rows.Close()
					return fmt.Errorf("file for %s:%d: %w", src.name, r.SourceID, err)
				}
				k := key{*r.TenantID, r.Filename}
				if _, ok := groups[k]; !ok {
					keys = append(keys, k)
				}
				groups[k] = append(groups[k], r)
			}
			if err := rows.Err(); err != nil {
				return err
			}
			rows.Close()
		}
		sort.Slice(keys, func(i, j int) bool {
			if keys[i].tenant != keys[j].tenant {
				return keys[i].tenant < keys[j].tenant
			}
			return keys[i].filename < keys[j].filename
		})
		for _, k := range keys {
			n, err := backfillGroup(ctx, tx, uploads, k.tenant, k.filename, groups[k])
			if err != nil {
				return err
			}
			st.FilesChecked++
			st.StoredFilesCreated += n.storedFiles
			st.DocumentsCreated += n.documents
			st.SourcesLinked += n.sources
			if n.alreadyLinked {
				st.AlreadyLinkedFiles++
			}
		}
		return nil
	})
	return st, err
}

type groupCounts struct {
	storedFiles, documents, sources int
	alreadyLinked                   bool
}

func backfillGroup(ctx context.Context, tx pgx.Tx, uploads string, tenant int64, filename string, rows []legacyRow) (groupCounts, error) {
	var n groupCounts
	firm := *rows[0].FirmID
	for _, r := range rows {
		if *r.FirmID != firm {
			return n, fmt.Errorf("file linked to multiple firms: %s", filename)
		}
	}
	var fileID string
	var oldSHA string
	var oldSize int64
	err := tx.QueryRow(ctx, `SELECT id,sha256,byte_size FROM stored_files WHERE tenant_id=$1 AND storage_key=$2`, tenant, filename).
		Scan(&fileID, &oldSHA, &oldSize)
	hasOld := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return n, err
	}
	var recordID string
	var recordFirm int64
	if hasOld {
		err = tx.QueryRow(ctx, `SELECT id,firm_id FROM document_records WHERE tenant_id=$1 AND file_id=$2`, tenant, fileID).Scan(&recordID, &recordFirm)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return n, err
		}
		if recordID != "" && recordFirm != firm {
			return n, fmt.Errorf("previously imported document changed firm: %s", filename)
		}
	}
	if recordID != "" {
		all := true
		for _, r := range rows {
			var linked string
			err := tx.QueryRow(ctx, `SELECT document_id FROM document_sources WHERE tenant_id=$1 AND source_type=$2 AND source_id=$3 AND file_slot=0`,
				tenant, r.SourceType, r.SourceID).Scan(&linked)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return n, err
			}
			if linked != recordID {
				all = false
				break
			}
		}
		if all {
			n.alreadyLinked = true
			return n, nil
		}
	}
	size, err := HashOriginal(uploads, filename)
	if err != nil {
		return n, fmt.Errorf("%s: %w", filename, err)
	}
	for _, r := range rows {
		if r.FileHash != nil && *r.FileHash != size.sha256 {
			return n, fmt.Errorf("stored checksum differs: %s", filename)
		}
	}
	if hasOld {
		if oldSHA != size.sha256 || oldSize != size.bytes {
			return n, fmt.Errorf("previously imported file changed: %s", filename)
		}
	} else {
		originalName := filename
		for _, r := range rows {
			if r.OriginalName != "" {
				originalName = r.OriginalName
				break
			}
		}
		mt := ""
		for _, r := range rows {
			if r.Mime != nil && *r.Mime != "" {
				mt = *r.Mime
				break
			}
		}
		if mt == "" {
			mt = mime.TypeByExtension(filepath.Ext(filename))
		}
		if mt == "" {
			mt = "application/octet-stream"
		}
		if err := tx.QueryRow(ctx, `INSERT INTO stored_files(tenant_id,storage_key,original_name,mime_type,byte_size,sha256)
			VALUES ($1,$2,$3,$4,$5,$6) RETURNING id`, tenant, filename, originalName, mt, size.bytes, size.sha256).Scan(&fileID); err != nil {
			return n, err
		}
		n.storedFiles++
	}
	if recordID != "" {
		return n, nil
	}
	received := time.Now().UTC()
	haveReceived := false
	for _, r := range rows {
		if r.ReceivedEpoch != nil && (!haveReceived || *r.ReceivedEpoch < received.Unix()) {
			received = time.Unix(*r.ReceivedEpoch, 0).UTC()
			haveReceived = true
		}
	}
	kind := "other"
	for _, r := range rows {
		if r.Kind != nil && *r.Kind != "" && *r.Kind != "other" {
			kind = *r.Kind
			break
		}
	}
	title := filename
	for _, r := range rows {
		if r.OriginalName != "" {
			title = r.OriginalName
			break
		}
	}
	var period *string
	if months := reportedMonths(rows); months != nil {
		period = months
	}
	if err := tx.QueryRow(ctx, `INSERT INTO document_records(tenant_id,firm_id,file_id,title,kind,received_at,reporting_period)
		VALUES ($1,$2,$3,$4,$5,$6,$7) RETURNING id`, tenant, firm, fileID, title, kind, received, period).Scan(&recordID); err != nil {
		return n, err
	}
	n.documents++
	for _, r := range rows {
		var existing string
		err := tx.QueryRow(ctx, `SELECT document_id FROM document_sources WHERE tenant_id=$1 AND source_type=$2 AND source_id=$3 AND file_slot=0`,
			tenant, r.SourceType, r.SourceID).Scan(&existing)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return n, err
		}
		if existing != "" && existing != recordID {
			return n, fmt.Errorf("source already attached elsewhere: %s:%d", r.SourceType, r.SourceID)
		}
		if existing == "" {
			if _, err := tx.Exec(ctx, `INSERT INTO document_sources(tenant_id,document_id,source_type,source_id) VALUES ($1,$2,$3,$4)`,
				tenant, recordID, r.SourceType, r.SourceID); err != nil {
				return n, err
			}
			n.sources++
		}
		if r.TradeID != nil {
			var tf int64
			err := tx.QueryRow(ctx, `SELECT firm_id FROM trades WHERE id=$1`, *r.TradeID).Scan(&tf)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return n, err
			}
			if err != nil || tf != firm {
				return n, fmt.Errorf("trade firm mismatch: %s:%d", r.SourceType, r.SourceID)
			}
			if _, err := tx.Exec(ctx, `INSERT INTO document_trade_links(tenant_id,document_id,firm_id,trade_id) VALUES ($1,$2,$3,$4) ON CONFLICT DO NOTHING`,
				tenant, recordID, firm, *r.TradeID); err != nil {
				return n, err
			}
		}
	}
	return n, nil
}

// reportedMonths — importer.reporting_period: единственный reported_month у всех строк группы,
// иначе NULL (CHECK reporting_period — первое число месяца; "YYYY-MM" приводим к "YYYY-MM-01").
func reportedMonths(rows []legacyRow) *string {
	var month *string
	for _, r := range rows {
		if r.ReportedMonth == nil || *r.ReportedMonth == "" {
			continue
		}
		if month == nil {
			m := *r.ReportedMonth
			month = &m
		} else if *month != *r.ReportedMonth {
			return nil
		}
	}
	if month == nil || !monthRE.MatchString(*month) {
		return nil
	}
	full := *month + "-01"
	return &full
}

// FileState — storage.file_state: безопасное имя, без symlink, обычный файл внутри корня.
// Ошибка — если файл отсутствует/небезопасен (importer требует state == "present").
func FileState(root, name string) (state, path string, err error) {
	if name == "" || filepath.Base(name) != name || name == "." || name == ".." {
		return "unsafe_name", "", errors.New("unsafe file name")
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "unsafe_path", "", err
	}
	path = filepath.Join(resolved, name)
	info, err := os.Lstat(path)
	if err != nil {
		return "missing", path, fmt.Errorf("file missing: %s", name)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return "unsafe_path", path, fmt.Errorf("unsafe file: %s", name)
	}
	return "present", path, nil
}

type originalDigest struct {
	bytes  int64
	sha256 string
}

// HashOriginal — storage.digest + контроль «файл не менялся во время чтения» (размер+mtime до/после).
func HashOriginal(root, name string) (originalDigest, error) {
	state, path, err := FileState(root, name)
	if err != nil {
		return originalDigest{}, err
	}
	if state != "present" {
		return originalDigest{}, fmt.Errorf("file %s: %s", name, state)
	}
	before, err := os.Stat(path)
	if err != nil {
		return originalDigest{}, err
	}
	f, err := os.Open(path)
	if err != nil {
		return originalDigest{}, err
	}
	defer f.Close() //nolint:errcheck // только чтение
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return originalDigest{}, err
	}
	after, err := os.Stat(path)
	if err != nil {
		return originalDigest{}, err
	}
	if before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		return originalDigest{}, fmt.Errorf("file changed during migration: %s", name)
	}
	return originalDigest{bytes: after.Size(), sha256: hex.EncodeToString(h.Sum(nil))}, nil
}

func guessMime(name, fallback string) string {
	if fallback != "" {
		return fallback
	}
	if mt := mime.TypeByExtension(filepath.Ext(name)); mt != "" {
		return mt
	}
	return "application/octet-stream"
}

// monthStart — "YYYY-MM" → дата первого числа месяца (sync.py: strptime "%Y-%m"); иначе ноль.
func monthStart(month *string) *time.Time {
	if month == nil || !monthRE.MatchString(*month) {
		return nil
	}
	t, err := time.Parse("2006-01-02", *month+"-01")
	if err != nil {
		return nil
	}
	return &t
}

// SyncTelegramFile — sync.py: проекция сохранённого Telegram-файла в библиотеку; inbox и оригинал не меняет.
func SyncTelegramFile(ctx context.Context, db *pgxpool.Pool, uploads string, inboxID int64) error {
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		var (
			tenant, firm int64
			filename     string
			originalName *string
			mimeType     *string
			fileHash     *string
			created      *int64
			month, mode  *string
			tradeID      *int64
		)
		err := tx.QueryRow(ctx, `SELECT tenant_id,firm_id,filename,original_name,mime,file_hash,created,month,mode,trade_id
			FROM aelita_tg_inbox WHERE id=$1`, inboxID).
			Scan(&tenant, &firm, &filename, &originalName, &mimeType, &fileHash, &created, &month, &mode, &tradeID)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("telegram sync: inbox %d not found", inboxID) //nolint:err113 // parity sync.py: ValueError
		}
		if err != nil {
			return fmt.Errorf("telegram sync: %w", err)
		}
		if filename == "" {
			return nil
		}
		var documentID string
		err = tx.QueryRow(ctx, `SELECT document_id FROM document_sources WHERE tenant_id=$1 AND source_type='telegram' AND source_id=$2 AND file_slot=0`,
			tenant, inboxID).Scan(&documentID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("telegram sync: %w", err)
		}
		if documentID == "" {
			if filename != filepath.Base(filename) || filename == "." || filename == ".." {
				return errors.New("unsafe Telegram filename")
			}
			state, _, err := FileState(uploads, filename)
			if err != nil {
				return fmt.Errorf("telegram sync: %w", err)
			}
			if state != "present" {
				return fmt.Errorf("telegram file %s: %s", filename, state)
			}
			size, err := HashOriginal(uploads, filename)
			if err != nil {
				return fmt.Errorf("telegram sync: %w", err)
			}
			if fileHash != nil && *fileHash != "" && *fileHash != size.sha256 {
				return errors.New("telegram file checksum differs")
			}
			var fileID, oldSHA string
			var oldSize int64
			err = tx.QueryRow(ctx, `SELECT id,sha256,byte_size FROM stored_files WHERE tenant_id=$1 AND storage_key=$2`, tenant, filename).
				Scan(&fileID, &oldSHA, &oldSize)
			if errors.Is(err, pgx.ErrNoRows) {
				name := filename
				if originalName != nil && *originalName != "" {
					name = *originalName
				}
				mt := guessMime(filename, "")
				if mimeType != nil {
					mt = guessMime(filename, *mimeType)
				}
				err = tx.QueryRow(ctx, `INSERT INTO stored_files(tenant_id,storage_key,original_name,mime_type,byte_size,sha256)
					VALUES ($1,$2,$3,$4,$5,$6) RETURNING id`, tenant, filename, name, mt, size.bytes, size.sha256).Scan(&fileID)
			} else if err == nil && (oldSHA != size.sha256 || oldSize != size.bytes) {
				return errors.New("existing stored file checksum differs")
			}
			if err != nil {
				return fmt.Errorf("telegram sync: %w", err)
			}
			var docFirm int64
			err = tx.QueryRow(ctx, `SELECT id,firm_id FROM document_records WHERE tenant_id=$1 AND file_id=$2`, tenant, fileID).Scan(&documentID, &docFirm)
			if errors.Is(err, pgx.ErrNoRows) {
				period := monthStart(month)
				kind := "other"
				if mode != nil {
					if k, ok := map[string]string{"receipts": "receipt", "invoices": "invoice"}[*mode]; ok {
						kind = k
					}
				}
				title := filename
				if originalName != nil && *originalName != "" {
					title = *originalName
				}
				received := time.Now().UTC()
				if created != nil {
					received = time.Unix(*created, 0).UTC()
				}
				err = tx.QueryRow(ctx, `INSERT INTO document_records(tenant_id,firm_id,file_id,title,kind,received_at,reporting_period)
					VALUES ($1,$2,$3,$4,$5,$6,$7) RETURNING id`, tenant, firm, fileID, title, kind, received, period).Scan(&documentID)
			} else if err == nil && docFirm != firm {
				return errors.New("stored document belongs to another firm")
			}
			if err != nil {
				return fmt.Errorf("telegram sync: %w", err)
			}
			if _, err := tx.Exec(ctx, `INSERT INTO document_sources(tenant_id,document_id,source_type,source_id) VALUES ($1,$2,'telegram',$3) ON CONFLICT DO NOTHING`,
				tenant, documentID, inboxID); err != nil {
				return fmt.Errorf("telegram sync: %w", err)
			}
		}
		if tradeID != nil {
			var tf int64
			err := tx.QueryRow(ctx, `SELECT firm_id FROM trades WHERE id=$1`, *tradeID).Scan(&tf)
			if err == nil && tf == firm {
				if _, err := tx.Exec(ctx, `INSERT INTO document_trade_links(tenant_id,document_id,firm_id,trade_id) VALUES ($1,$2,$3,$4) ON CONFLICT DO NOTHING`,
					tenant, documentID, firm, *tradeID); err != nil {
					return fmt.Errorf("telegram sync: %w", err)
				}
			} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("telegram sync: %w", err)
			}
		}
		// Легаси-ссылки на тот же файл: ingestion / trade_file / expense_file.
		for _, src := range []struct{ name, sql string }{
			{"ingestion", `SELECT id,trade_id FROM document_ingestions WHERE firm_id=$1 AND filename=$2`},
			{"trade_file", `SELECT x.id,x.trade_id FROM trade_files x JOIN trades t ON t.id=x.trade_id WHERE t.firm_id=$1 AND x.filename=$2`},
			{"expense_file", `SELECT id,trade_id FROM expenses WHERE firm_id=$1 AND receipt_file=$2`},
		} {
			rows, err := tx.Query(ctx, src.sql, firm, filename)
			if err != nil {
				return fmt.Errorf("telegram sync: %w", err)
			}
			var linked []struct {
				id      int64
				tradeID *int64
			}
			for rows.Next() {
				var l struct {
					id      int64
					tradeID *int64
				}
				if err := rows.Scan(&l.id, &l.tradeID); err != nil {
					rows.Close()
					return err
				}
				linked = append(linked, l)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			for _, l := range linked {
				if _, err := tx.Exec(ctx, `INSERT INTO document_sources(tenant_id,document_id,source_type,source_id) VALUES ($1,$2,$3,$4) ON CONFLICT DO NOTHING`,
					tenant, documentID, src.name, l.id); err != nil {
					return fmt.Errorf("telegram sync: %w", err)
				}
				if l.tradeID != nil {
					if _, err := tx.Exec(ctx, `INSERT INTO document_trade_links(tenant_id,document_id,firm_id,trade_id) VALUES ($1,$2,$3,$4) ON CONFLICT DO NOTHING`,
						tenant, documentID, firm, *l.tradeID); err != nil {
						return fmt.Errorf("telegram sync: %w", err)
					}
				}
			}
		}
		return nil
	})
}

// Duplicate — оригиналы с одинаковой контрольной суммой (stored_files.sha256), 4.14: отчёт без удаления.
type Duplicate struct {
	SHA256      string   `json:"sha256"`
	ByteSize    int64    `json:"byte_size"`
	DocumentIDs []string `json:"document_ids"`
	StorageKeys []string `json:"storage_keys"`
}

// Duplicates — группы документов с одинаковым содержимым (по tenant/sha256), только >1 документа.
func Duplicates(ctx context.Context, db *pgxpool.Pool) ([]Duplicate, error) {
	rows, err := db.Query(ctx, `SELECT f.sha256, min(f.byte_size), array_agg(DISTINCT d.id::text ORDER BY d.id::text),
		array_agg(DISTINCT f.storage_key ORDER BY f.storage_key)
		FROM document_records d JOIN stored_files f ON f.tenant_id=d.tenant_id AND f.id=d.file_id
		GROUP BY f.tenant_id, f.sha256 HAVING count(DISTINCT d.id) > 1 ORDER BY f.sha256`)
	if err != nil {
		return nil, fmt.Errorf("duplicates: %w", err)
	}
	defer rows.Close()
	var out []Duplicate
	for rows.Next() {
		var d Duplicate
		if err := rows.Scan(&d.SHA256, &d.ByteSize, &d.DocumentIDs, &d.StorageKeys); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
