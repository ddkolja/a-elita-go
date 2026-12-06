package documents

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ddkolja/a-elita-go/internal/accounting"
)

// applyChecks — проверки реквизитов после записи фактов. Возвращает true,
// если есть критичная ошибка: тогда документ уходит в needs_review и не
// может быть проведён в бухгалтерии до ручной правки.
func applyChecks(ctx context.Context, tx pgx.Tx, rec record, values map[string]string) (bool, error) {
	problems := accounting.ValidateDoc(values, time.Now().UTC())
	critical := false
	codes := make([]string, 0, len(problems))
	for _, p := range problems {
		codes = append(codes, p.Code)
		if accounting.SeverityCritical(p.Code) {
			critical = true
		}
		if _, err := tx.Exec(ctx, `INSERT INTO document_checks(tenant_id,document_id,code,ok,detail)
		    VALUES ($1,$2,$3,false,$4)
		    ON CONFLICT (tenant_id,document_id,code) DO UPDATE SET
		        ok=false, detail=EXCLUDED.detail, checked_at=now()`,
			rec.TenantID, rec.ID, p.Code, p.Detail); err != nil {
			return false, fmt.Errorf("pipeline check %s: %w", p.Code, err)
		}
	}
	if len(problems) == 0 {
		if _, err := tx.Exec(ctx, `DELETE FROM document_checks WHERE tenant_id=$1 AND document_id=$2`,
			rec.TenantID, rec.ID); err != nil {
			return false, fmt.Errorf("pipeline checks cleanup: %w", err)
		}
		return false, nil
	}
	if _, err := tx.Exec(ctx, `DELETE FROM document_checks WHERE tenant_id=$1 AND document_id=$2
	    AND NOT (code = ANY($3))`, rec.TenantID, rec.ID, codes); err != nil {
		return false, fmt.Errorf("pipeline checks cleanup: %w", err)
	}
	return critical, nil
}
