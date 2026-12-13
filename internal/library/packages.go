package library

// Порт app/documents/packages.py 1:1 (фаза 4.11): черновики выбора, immutable-манифест
// комплекта, проверенный ZIP (оригинал ≠ манифесту → 503 + пакет error).

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ddkolja/a-elita-go/internal/auth"
	"github.com/ddkolja/a-elita-go/internal/httpx"
)

var unsafeNameRE = regexp.MustCompile(`[\x00-\x1f/:*?"<>|]`)

// safeName — packages.py safe_name: имя файла для архива.
func safeName(value, fallback string) string {
	name := ""
	if value != "" {
		name = strings.TrimSpace(filepath.Base(value))
	}
	name = strings.ReplaceAll(name, "\\", "_")
	name = unsafeNameRE.ReplaceAllString(name, "_")
	name = strings.Trim(name, ". ")
	if len(name) > 150 {
		name = name[:150]
	}
	if name == "" {
		return fallback
	}
	return name
}

// fileSHA256 — packages.py sha256(path).
func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close() //nolint:errcheck // только чтение
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

var errZipMismatch = errAPI(http.StatusServiceUnavailable, "Архив не сформирован; оригиналы требуют проверки")

// zipItem — строка манифеста для сборки (download_package).
type zipItem struct {
	ArchivePath string
	FileSHA256  string
	StorageKey  string
	ByteSize    int64
}

// buildZip — packages.py build_zip: архив во временный файл, каждый оригинал сверяется с манифестом
// до записи и по size/mtime после; возвращается путь и sha256 архива.
func buildZip(root string, items []zipItem) (archive, archiveHash string, err error) {
	tmp, err := os.CreateTemp("", "crm-doc-package-*.zip")
	if err != nil {
		return "", "", err
	}
	archive = tmp.Name()
	defer func() {
		_ = tmp.Close()
		if err != nil {
			_ = os.Remove(archive)
		}
	}()
	out := zip.NewWriter(tmp)
	for _, item := range items {
		source, err := resolveUpload(root, item.StorageKey)
		if err != nil {
			return "", "", err
		}
		before, err := os.Stat(source)
		if err != nil {
			return "", "", err
		}
		sum, err := fileSHA256(source)
		if err != nil || before.Size() != item.ByteSize || sum != item.FileSHA256 {
			return "", "", errZipMismatch
		}
		if err := addFileToZip(out, source, item.ArchivePath); err != nil {
			return "", "", err
		}
		after, err := os.Stat(source)
		if err != nil || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
			return "", "", errZipMismatch
		}
	}
	if err := out.Close(); err != nil {
		return "", "", err
	}
	if err := tmp.Close(); err != nil {
		return "", "", err
	}
	hash, err := fileSHA256(archive)
	if err != nil {
		return "", "", err
	}
	return archive, hash, nil
}

// addFileToZip — один файл в архив.
func addFileToZip(out *zip.Writer, source, archivePath string) error {
	src, err := os.Open(source)
	if err != nil {
		return err
	}
	defer src.Close() //nolint:errcheck // только чтение
	w, err := out.Create(archivePath)
	if err != nil {
		return err
	}
	_, err = io.Copy(w, src)
	return err
}

// visibleDoc — packages.py visible_ids: документ + файл.
type visibleDoc struct {
	ID           pgtype.UUID
	FirmID       int64
	FileID       pgtype.UUID
	Title        string
	StorageKey   string
	OriginalName string
	ByteSize     int64
	SHA256       string
}

// visibleIDsTx — packages.py visible_ids: 404 «Часть документов недоступна», порядок как во вводе.
func visibleIDsTx(ctx context.Context, tx pgx.Tx, tenant int64, firms []int64, ids []pgtype.UUID) ([]visibleDoc, error) {
	if len(ids) == 0 {
		return []visibleDoc{}, nil
	}
	rows, err := tx.Query(ctx, `SELECT d.id,d.firm_id,d.file_id,d.title,f.storage_key,f.original_name,f.byte_size,f.sha256
		FROM document_records d JOIN stored_files f ON f.tenant_id = d.tenant_id AND f.id = d.file_id
		WHERE d.tenant_id = $1 AND d.firm_id = ANY($2) AND d.id = ANY($3)`, tenant, firms, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byID := map[string]visibleDoc{}
	for rows.Next() {
		var v visibleDoc
		if err := rows.Scan(&v.ID, &v.FirmID, &v.FileID, &v.Title, &v.StorageKey, &v.OriginalName, &v.ByteSize, &v.SHA256); err != nil {
			return nil, err
		}
		byID[v.ID.String()] = v
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(byID) != len(ids) {
		return nil, errAPI(http.StatusNotFound, "Часть документов недоступна")
	}
	out := make([]visibleDoc, 0, len(ids))
	for _, id := range ids {
		out = append(out, byID[id.String()])
	}
	return out, nil
}

// uniqueUUIDs — dict.fromkeys по строковому виду.
func uniqueUUIDs(ids []pgtype.UUID) []pgtype.UUID {
	seen := map[string]bool{}
	var out []pgtype.UUID
	for _, id := range ids {
		if !seen[id.String()] {
			seen[id.String()] = true
			out = append(out, id)
		}
	}
	return out
}

// visibleDraftTx — packages.py visible_draft: 404 «Выбор не найден».
func (d Deps) visibleDraftTx(ctx context.Context, tx pgx.Tx, r *http.Request, tenant, actor int64) (pgtype.UUID, error) {
	id, err := pathUUID(r, "draft_id")
	if err != nil {
		return pgtype.UUID{}, err
	}
	var got pgtype.UUID
	err = tx.QueryRow(ctx, `SELECT id FROM document_package_drafts WHERE id = $1 AND tenant_id = $2 AND owner_user_id = $3`, id, tenant, actor).Scan(&got)
	if errors.Is(err, pgx.ErrNoRows) {
		return pgtype.UUID{}, errAPI(http.StatusNotFound, "Выбор не найден")
	}
	return got, err
}

// draftItems — GET /drafts/{id}: document_ids ORDER BY selected_at,document_id.
func (d Deps) draftItems(ctx context.Context, _ pgx.Tx, tenant int64, draft pgtype.UUID) ([]pgtype.UUID, error) {
	ids := []pgtype.UUID{}
	if err := scanAll(ctx, d.Pool, `SELECT document_id FROM document_package_draft_items
		WHERE draft_id = $1 AND tenant_id = $2 ORDER BY selected_at,document_id`, &ids, func(id *pgtype.UUID) []any { return []any{id} }, draft, tenant); err != nil {
		return nil, err
	}
	return ids, nil
}

// createDraft — POST /api/library/drafts.
func (d Deps) createDraft(r *http.Request) (any, error) {
	tenant, _, err := access(r)
	if err != nil {
		return nil, err
	}
	ctx := r.Context()
	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // откат после коммита безвреден
	p, _ := auth.FromContext(ctx)
	actor, err := d.actorIDTx(ctx, tx, p, tenant)
	if err != nil {
		return nil, err
	}
	var id pgtype.UUID
	if err := tx.QueryRow(ctx, `INSERT INTO document_package_drafts(tenant_id,owner_user_id) VALUES ($1,$2) RETURNING id`, tenant, actor).Scan(&id); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return map[string]any{"id": id, "document_ids": []string{}}, nil
}

// getDraft — GET /api/library/drafts/{draft_id}.
func (d Deps) getDraft(r *http.Request) (any, error) {
	tenant, _, err := access(r)
	if err != nil {
		return nil, err
	}
	ctx := r.Context()
	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // откат после коммита безвреден
	p, _ := auth.FromContext(ctx)
	actor, err := d.actorIDTx(ctx, tx, p, tenant)
	if err != nil {
		return nil, err
	}
	id, err := d.visibleDraftTx(ctx, tx, r, tenant, actor)
	if err != nil {
		return nil, err
	}
	ids, err := d.draftItems(ctx, tx, tenant, id)
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": id, "document_ids": ids}, nil
}

// updateDraft — PUT /api/library/drafts/{draft_id}/items.
func (d Deps) updateDraft(r *http.Request) (any, error) {
	tenant, firms, err := access(r)
	if err != nil {
		return nil, err
	}
	var body draftBody
	if err := decodeBody(r, &body); err != nil {
		return nil, err
	}
	if len(body.DocumentIDs) > 1000 {
		return nil, errAPI(http.StatusUnprocessableEntity, "document_ids: ≤1000")
	}
	if body.Mode == "" {
		body.Mode = "add"
	}
	if body.Mode != "add" && body.Mode != "remove" && body.Mode != "replace" {
		return nil, errAPI(http.StatusBadRequest, "Неизвестная операция")
	}
	ctx := r.Context()
	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // откат после коммита безвреден
	p, _ := auth.FromContext(ctx)
	actor, err := d.actorIDTx(ctx, tx, p, tenant)
	if err != nil {
		return nil, err
	}
	id, err := d.visibleDraftTx(ctx, tx, r, tenant, actor)
	if err != nil {
		return nil, err
	}
	ids := uniqueUUIDs(body.DocumentIDs)
	if body.Mode != "remove" {
		if _, err := visibleIDsTx(ctx, tx, tenant, firms, ids); err != nil {
			return nil, err
		}
	}
	if body.Mode == "replace" {
		if _, err := tx.Exec(ctx, `DELETE FROM document_package_draft_items WHERE tenant_id = $1 AND draft_id = $2`, tenant, id); err != nil {
			return nil, err
		}
	}
	for _, docID := range ids {
		if body.Mode == "remove" {
			_, err = tx.Exec(ctx, `DELETE FROM document_package_draft_items WHERE tenant_id = $1 AND draft_id = $2 AND document_id = $3`, tenant, id, docID)
		} else {
			_, err = tx.Exec(ctx, `INSERT INTO document_package_draft_items(tenant_id,draft_id,document_id) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, tenant, id, docID)
		}
		if err != nil {
			return nil, err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE document_package_drafts SET updated_at = now() WHERE tenant_id = $1 AND id = $2`, tenant, id); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	out, err := d.draftItems(ctx, nil, tenant, id)
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": id, "document_ids": out}, nil
}

// packageRow — p.* + document_count.
type packageRow struct {
	ID             pgtype.UUID `json:"id"`
	TenantID       int64       `json:"tenant_id"`
	FirmID         *int64      `json:"firm_id"`
	Name           string      `json:"name"`
	PeriodStart    pyDate      `json:"period_start"`
	PeriodEnd      pyDate      `json:"period_end"`
	PurposeID      *int64      `json:"purpose_id"`
	Status         string      `json:"status"`
	ErrorMessage   *string     `json:"error_message"`
	CreatedBy      int64       `json:"created_by_user_id"`
	CreatedAt      pyTime      `json:"created_at"`
	GeneratedAt    *pyTime     `json:"generated_at"`
	ManifestSHA256 *string     `json:"manifest_sha256"`
	ArchiveSHA256  *string     `json:"archive_sha256"`
	DocumentCount  int64       `json:"document_count"`
}

func packageCols(p *packageRow) []any {
	return []any{&p.ID, &p.TenantID, &p.FirmID, &p.Name, &p.PeriodStart, &p.PeriodEnd, &p.PurposeID, &p.Status, &p.ErrorMessage,
		&p.CreatedBy, &p.CreatedAt, &p.GeneratedAt, &p.ManifestSHA256, &p.ArchiveSHA256, &p.DocumentCount}
}

const packageSelect = `SELECT p.id,p.tenant_id,p.firm_id,p.name,p.period_start,p.period_end,p.purpose_id,p.status,p.error_message,
	p.created_by_user_id,p.created_at,p.generated_at,p.manifest_sha256,p.archive_sha256,
	(SELECT count(*) FROM document_package_items x WHERE x.tenant_id = p.tenant_id AND x.package_id = p.id) document_count
	FROM document_packages p `

// visiblePackageTx — packages.py visible_package (все документы комплекта в доступных фирмах).
func (d Deps) visiblePackageTx(ctx context.Context, tx pgx.Tx, r *http.Request, tenant int64, firms []int64) (*packageRow, error) {
	id, err := pathUUID(r, "package_id")
	if err != nil {
		return nil, err
	}
	row := &packageRow{}
	err = tx.QueryRow(ctx, packageSelect+`WHERE p.id = $1 AND p.tenant_id = $2 AND (p.firm_id IS NULL OR p.firm_id = ANY($3))
		AND NOT EXISTS (SELECT 1 FROM document_package_items x JOIN document_records d ON d.tenant_id = x.tenant_id AND d.id = x.document_id
		WHERE x.tenant_id = p.tenant_id AND x.package_id = p.id AND NOT d.firm_id = ANY($4))`, id, tenant, firms, firms).
		Scan(packageCols(row)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errAPI(http.StatusNotFound, "Пакет не найден")
	}
	if err != nil {
		return nil, err
	}
	return row, nil
}

// draftBody — DraftItems: document_ids ≤1000, mode=add|remove|replace.
type draftBody struct {
	DocumentIDs []pgtype.UUID `json:"document_ids"`
	Mode        string        `json:"mode"`
}

// packageBody — PackageCreate.
type packageBody struct {
	Name            string        `json:"name"`
	PeriodStart     string        `json:"period_start"`
	PeriodEnd       string        `json:"period_end"`
	PurposeID       *int64        `json:"purpose_id"`
	DocumentIDs     []pgtype.UUID `json:"document_ids"`
	GroupByCategory bool          `json:"group_by_category"`
}

// transferBody — TransferIn.
type transferBody struct {
	Recipient string `json:"recipient"`
	Note      string `json:"note"`
}

// createPackage — POST /api/library/packages.
func (d Deps) createPackage(r *http.Request) (any, error) {
	tenant, firms, err := access(r)
	if err != nil {
		return nil, err
	}
	var body packageBody
	if err := decodeBody(r, &body); err != nil {
		return nil, err
	}
	name := strings.TrimSpace(body.Name)
	if len([]rune(body.Name)) < 1 || len([]rune(body.Name)) > 200 {
		return nil, errAPI(http.StatusUnprocessableEntity, "Неверная длина: name")
	}
	if len(body.DocumentIDs) < 1 || len(body.DocumentIDs) > 1000 {
		return nil, errAPI(http.StatusUnprocessableEntity, "Неверная длина: document_ids")
	}
	start, err := parseDate(body.PeriodStart)
	if err != nil {
		return nil, errAPI(http.StatusUnprocessableEntity, "Неверное значение: period_start")
	}
	end, err := parseDate(body.PeriodEnd)
	if err != nil {
		return nil, errAPI(http.StatusUnprocessableEntity, "Неверное значение: period_end")
	}
	if end.Before(start) || name == "" {
		return nil, errAPI(http.StatusBadRequest, "Проверьте название и период")
	}
	ctx := r.Context()
	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // откат после коммита безвреден
	p, _ := auth.FromContext(ctx)
	actor, err := d.actorIDTx(ctx, tx, p, tenant)
	if err != nil {
		return nil, err
	}
	rows, err := visibleIDsTx(ctx, tx, tenant, firms, uniqueUUIDs(body.DocumentIDs))
	if err != nil {
		return nil, err
	}
	if body.PurposeID != nil {
		var one int
		if err := tx.QueryRow(ctx, `SELECT 1 FROM document_purposes WHERE id = $1 AND tenant_id = $2 AND active`, *body.PurposeID, tenant).Scan(&one); err != nil {
			return nil, errAPI(http.StatusBadRequest, "Назначение недоступно")
		}
	}
	var firmID *int64
	if f := rows[0].FirmID; true {
		same := true
		for _, row := range rows {
			if row.FirmID != f {
				same = false
			}
		}
		if same {
			firmID = &f
		}
	}
	var pkgID pgtype.UUID
	if err := tx.QueryRow(ctx, `INSERT INTO document_packages(tenant_id,firm_id,name,period_start,period_end,purpose_id,status,created_by_user_id,generated_at)
		VALUES ($1,$2,$3,$4,$5,$6,'ready',$7,now()) RETURNING id`, tenant, firmID, name, start, end, body.PurposeID, actor).Scan(&pkgID); err != nil {
		return nil, err
	}
	manifest := sha256.New()
	for ordinal, row := range rows {
		folder := ""
		if body.GroupByCategory {
			var cat *string
			if err := tx.QueryRow(ctx, `SELECT c.name FROM document_category_links x JOIN document_categories c
				ON c.tenant_id = x.tenant_id AND c.id = x.category_id WHERE x.tenant_id = $1 AND x.document_id = $2 ORDER BY c.name LIMIT 1`,
				tenant, row.ID).Scan(&cat); err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return nil, err
			}
			if cat != nil {
				folder = safeName(*cat, "Прочее") + "/"
			} else {
				folder = "Без категории/"
			}
		}
		archivePath := fmt.Sprintf("%s%04d_%s_%s", folder, ordinal+1, row.ID.String()[:8], safeName(row.OriginalName, "document"))
		if _, err := tx.Exec(ctx, `INSERT INTO document_package_items(tenant_id,package_id,document_id,file_id,file_sha256,archive_path,ordinal)
			VALUES ($1,$2,$3,$4,$5,$6,$7)`, tenant, pkgID, row.ID, row.FileID, row.SHA256, archivePath, ordinal+1); err != nil {
			return nil, err
		}
		manifest.Write([]byte(row.ID.String() + ":" + row.SHA256 + ":" + archivePath + "\n")) //nolint:errcheck // hash.Hash не возвращает ошибок
	}
	if _, err := tx.Exec(ctx, `UPDATE document_packages SET manifest_sha256 = $1 WHERE id = $2`, hex.EncodeToString(manifest.Sum(nil)), pkgID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return map[string]any{"id": pkgID, "document_count": len(rows), "status": "ready"}, nil
}

// listPackages — GET /api/library/packages.
func (d Deps) listPackages(r *http.Request) (any, error) {
	tenant, firms, err := access(r)
	if err != nil {
		return nil, err
	}
	type listRow struct {
		ID            pgtype.UUID `json:"id"`
		Name          string      `json:"name"`
		PeriodStart   pyDate      `json:"period_start"`
		PeriodEnd     pyDate      `json:"period_end"`
		CreatedAt     pyTime      `json:"created_at"`
		Status        string      `json:"status"`
		PurposeID     *int64      `json:"purpose_id"`
		FirmID        *int64      `json:"firm_id"`
		DocumentCount int64       `json:"document_count"`
		Transferred   bool        `json:"transferred"`
	}
	items := []listRow{}
	if err := scanAll(r.Context(), d.Pool, `SELECT p.id,p.name,p.period_start,p.period_end,p.created_at,p.status,p.purpose_id,p.firm_id,
		(SELECT count(*) FROM document_package_items i WHERE i.tenant_id=p.tenant_id AND i.package_id=p.id) document_count,
		EXISTS(SELECT 1 FROM document_package_transfers t WHERE t.tenant_id=p.tenant_id AND t.package_id=p.id) transferred
		FROM document_packages p
		WHERE p.tenant_id = $1 AND (p.firm_id IS NULL OR p.firm_id = ANY($2))
		AND NOT EXISTS (SELECT 1 FROM document_package_items i JOIN document_records d ON d.tenant_id=i.tenant_id AND d.id=i.document_id
		WHERE i.tenant_id=p.tenant_id AND i.package_id=p.id AND NOT d.firm_id = ANY($3))
		ORDER BY p.created_at DESC,p.id DESC LIMIT 200`, &items, func(l *listRow) []any {
		return []any{&l.ID, &l.Name, &l.PeriodStart, &l.PeriodEnd, &l.CreatedAt, &l.Status, &l.PurposeID, &l.FirmID, &l.DocumentCount, &l.Transferred}
	}, tenant, firms, firms); err != nil {
		return nil, err
	}
	return map[string]any{"items": items}, nil
}

// packageMap — p.* + document_count как в Python (без служебных полей).
func packageMap(p *packageRow) map[string]any {
	return map[string]any{"id": p.ID, "tenant_id": p.TenantID, "firm_id": p.FirmID, "name": p.Name, "period_start": p.PeriodStart,
		"period_end": p.PeriodEnd, "purpose_id": p.PurposeID, "status": p.Status, "error_message": p.ErrorMessage,
		"created_by_user_id": p.CreatedBy, "created_at": p.CreatedAt, "generated_at": p.GeneratedAt,
		"manifest_sha256": p.ManifestSHA256, "archive_sha256": p.ArchiveSHA256, "document_count": p.DocumentCount}
}

// packageDetail — GET /api/library/packages/{package_id}.
func (d Deps) packageDetail(r *http.Request) (any, error) {
	tenant, firms, err := access(r)
	if err != nil {
		return nil, err
	}
	ctx := r.Context()
	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // откат после коммита безвреден
	pkg, err := d.visiblePackageTx(ctx, tx, r, tenant, firms)
	if err != nil {
		return nil, err
	}
	type itemRow struct {
		DocumentID   pgtype.UUID `json:"document_id"`
		ArchivePath  string      `json:"archive_path"`
		Ordinal      int32       `json:"ordinal"`
		Title        string      `json:"title"`
		OriginalName string      `json:"original_name"`
	}
	type transferRow struct {
		Recipient   string `json:"recipient"`
		ConfirmedAt pyTime `json:"confirmed_at"`
		Note        string `json:"note"`
	}
	items, transfers := []itemRow{}, []transferRow{}
	if err := scanAll(ctx, d.Pool, `SELECT i.document_id,i.archive_path,i.ordinal,d.title,f.original_name
		FROM document_package_items i JOIN document_records d ON d.tenant_id = i.tenant_id AND d.id = i.document_id
		JOIN stored_files f ON f.tenant_id = i.tenant_id AND f.id = i.file_id
		WHERE i.tenant_id = $1 AND i.package_id = $2 ORDER BY i.ordinal`, &items, func(i *itemRow) []any {
		return []any{&i.DocumentID, &i.ArchivePath, &i.Ordinal, &i.Title, &i.OriginalName}
	}, tenant, pkg.ID); err != nil {
		return nil, err
	}
	if err := scanAll(ctx, d.Pool, `SELECT recipient,confirmed_at,note FROM document_package_transfers
		WHERE tenant_id = $1 AND package_id = $2 ORDER BY confirmed_at DESC, id DESC`, &transfers, func(t *transferRow) []any {
		return []any{&t.Recipient, &t.ConfirmedAt, &t.Note}
	}, tenant, pkg.ID); err != nil {
		return nil, err
	}
	// Prepared bilingual accounting report, recorded when the reviewed table was generated.
	var reportJSON string
	err = d.Pool.QueryRow(ctx, `SELECT e.detail::text FROM document_audit_events e
		JOIN document_package_items i ON i.tenant_id=e.tenant_id AND i.document_id=e.document_id
		WHERE i.tenant_id=$1 AND i.package_id=$2 AND e.action='accounting_report_generated'
		AND e.detail->>'package_id'=$3 ORDER BY e.id DESC LIMIT 1`, tenant, pkg.ID, strings.ToLower(r.PathValue("package_id"))).Scan(&reportJSON)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	members := make(map[string]bool, len(items))
	for _, item := range items {
		id := item.DocumentID.Bytes
		members[fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])] = true
	}
	report := accountingReportForMembers([]byte(reportJSON), members)
	return map[string]any{"package": packageMap(pkg), "items": items, "transfers": transfers, "accounting_report": report}, nil
}

// lateDocuments — GET /api/library/packages/{package_id}/late-documents.
func (d Deps) lateDocuments(r *http.Request) (any, error) {
	tenant, firms, err := access(r)
	if err != nil {
		return nil, err
	}
	ctx := r.Context()
	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // откат после коммита безвреден
	pkg, err := d.visiblePackageTx(ctx, tx, r, tenant, firms)
	if err != nil {
		return nil, err
	}
	type lateRow struct {
		ID              pgtype.UUID `json:"id"`
		Title           string      `json:"title"`
		ReportingPeriod pyDate      `json:"reporting_period"`
		ReceivedAt      pyTime      `json:"received_at"`
	}
	items := []lateRow{}
	if err := scanAll(ctx, d.Pool, `SELECT d.id,d.title,d.reporting_period,d.received_at FROM document_records d
		WHERE d.tenant_id = $1 AND d.firm_id = ANY($2) AND d.reporting_period BETWEEN $3 AND $4 AND d.created_at >= $5
		AND NOT EXISTS (SELECT 1 FROM document_package_items i WHERE i.tenant_id = d.tenant_id AND i.document_id = d.id AND i.package_id = $6)
		ORDER BY d.created_at, d.id`, &items, func(l *lateRow) []any { return []any{&l.ID, &l.Title, &l.ReportingPeriod, &l.ReceivedAt} },
		tenant, firms, pkg.PeriodStart.t, pkg.PeriodEnd.t, pkg.CreatedAt.t, pkg.ID); err != nil {
		return nil, err
	}
	return map[string]any{"items": items, "count": len(items)}, nil
}

// downloadPackage — GET /api/library/packages/{package_id}/zip.
func (d Deps) downloadPackage(w http.ResponseWriter, r *http.Request) {
	tenant, firms, err := access(r)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	p, _ := auth.FromContext(r.Context())
	if p == nil || !p.HasPerm("accounting") {
		httpx.Error(w, r, http.StatusForbidden, "Раздел недоступен")
		return
	}
	ctx := r.Context()
	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	defer tx.Rollback(ctx) //nolint:errcheck // откат после коммита безвреден
	pkg, err := d.visiblePackageTx(ctx, tx, r, tenant, firms)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	items := []zipItem{}
	if err := scanAll(ctx, d.Pool, `SELECT i.archive_path,i.file_sha256,f.storage_key,f.byte_size
		FROM document_package_items i JOIN stored_files f ON f.tenant_id = i.tenant_id AND f.id = i.file_id
		WHERE i.tenant_id = $1 AND i.package_id = $2 ORDER BY i.ordinal`, &items, func(i *zipItem) []any {
		return []any{&i.ArchivePath, &i.FileSHA256, &i.StorageKey, &i.ByteSize}
	}, tenant, pkg.ID); err != nil {
		writeErr(w, r, err)
		return
	}
	if len(items) == 0 {
		writeErr(w, r, errAPI(http.StatusConflict, "Пакет пуст"))
		return
	}
	archive, archiveHash, buildErr := buildZip(d.Uploads, items)
	if buildErr != nil {
		msg := buildErr.Error()
		if api, ok := buildErr.(*httpx.APIError); ok {
			msg = api.Msg
		}
		if _, err := d.Pool.Exec(ctx, `UPDATE document_packages SET status = 'error', error_message = $1 WHERE tenant_id = $2 AND id = $3`,
			firstN(msg, 500), tenant, pkg.ID); err != nil {
			writeErr(w, r, err)
			return
		}
		writeErr(w, r, errAPI(http.StatusServiceUnavailable, "Архив не сформирован; оригиналы требуют проверки"))
		return
	}
	defer os.Remove(archive) //nolint:errcheck // временный файл
	if _, err := d.Pool.Exec(ctx, `UPDATE document_packages SET status = 'ready', error_message = NULL, archive_sha256 = $1
		WHERE tenant_id = $2 AND id = $3`, archiveHash, tenant, pkg.ID); err != nil {
		writeErr(w, r, err)
		return
	}
	f, err := os.Open(archive)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	defer f.Close() //nolint:errcheck // только чтение
	info, _ := f.Stat()
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": safeName(pkg.Name, "documents") + ".zip"}))
	http.ServeContent(w, r, "", info.ModTime(), f)
}

// confirmTransfer — POST /api/library/packages/{package_id}/transfers.
func (d Deps) confirmTransfer(r *http.Request) (any, error) {
	tenant, firms, err := access(r)
	if err != nil {
		return nil, err
	}
	var body transferBody
	if err := decodeBody(r, &body); err != nil {
		return nil, err
	}
	if strings.TrimSpace(body.Recipient) == "" {
		return nil, errAPI(http.StatusBadRequest, "Укажите получателя")
	}
	if len([]rune(body.Recipient)) > 200 {
		return nil, errAPI(http.StatusUnprocessableEntity, "Неверная длина: recipient")
	}
	if len([]rune(body.Note)) > 2000 {
		return nil, errAPI(http.StatusUnprocessableEntity, "Неверная длина: note")
	}
	ctx := r.Context()
	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // откат после коммита безвреден
	pkg, err := d.visiblePackageTx(ctx, tx, r, tenant, firms)
	if err != nil {
		return nil, err
	}
	if pkg.Status != "ready" {
		return nil, errAPI(http.StatusConflict, "Пакет ещё не готов")
	}
	p, _ := auth.FromContext(ctx)
	actor, err := d.actorIDTx(ctx, tx, p, tenant)
	if err != nil {
		return nil, err
	}
	type outRow struct {
		ID          int64  `json:"id"`
		Recipient   string `json:"recipient"`
		ConfirmedAt pyTime `json:"confirmed_at"`
		Note        string `json:"note"`
	}
	var out outRow
	if err := tx.QueryRow(ctx, `INSERT INTO document_package_transfers(tenant_id,package_id,recipient,confirmed_by_user_id,note)
		VALUES ($1,$2,$3,$4,$5) RETURNING id,recipient,confirmed_at,note`, tenant, pkg.ID, strings.TrimSpace(body.Recipient), actor, strings.TrimSpace(body.Note)).
		Scan(&out.ID, &out.Recipient, &out.ConfirmedAt, &out.Note); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return out, nil
}
