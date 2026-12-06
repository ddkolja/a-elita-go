package accounting

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// chartSeed — минимальный план счетов. Коды и названия подтверждает бухгалтер;
// до подтверждения проводки остаются draft и в отчёты bi.* не попадают.
var chartSeed = []struct{ Code, Name, Kind string }{
	{"1000", "Cash", "asset"},
	{"1100", "Bank", "asset"},
	{"1200", "Accounts receivable", "asset"},
	{"1300", "Inventory", "asset"},
	{"1400", "Input VAT", "asset"},
	{"2000", "Accounts payable", "liability"},
	{"2100", "Output VAT", "liability"},
	{"3000", "Equity", "equity"},
	{"4000", "Revenue", "revenue"},
	{"5000", "Cost of goods sold", "expense"},
	{"6000", "Operating expenses", "expense"},
	{"9999", "Suspense", "asset"},
}

// EnsureChart — идемпотентно создать счета фирмы.
func EnsureChart(ctx context.Context, tx pgx.Tx, tenantID, firmID int64) error {
	for _, a := range chartSeed {
		if _, err := tx.Exec(ctx, `INSERT INTO acct_accounts(tenant_id,firm_id,code,name,kind)
		    VALUES ($1,$2,$3,$4,$5) ON CONFLICT (tenant_id,firm_id,code) DO NOTHING`,
			tenantID, firmID, a.Code, a.Name, a.Kind); err != nil {
			return fmt.Errorf("accounting chart %s: %w", a.Code, err)
		}
	}
	return nil
}
