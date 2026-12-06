package accounting

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const viesBase = "https://ec.europa.eu/taxation_customs/vies/rest-api"

// VIES — бесплатная проверка VAT-номера ЕС с кэшем на 24 часа.
// Ошибка сети/сервиса — «неизвестно», а не «невалидно».
type VIES struct {
	db      *pgxpool.Pool
	BaseURL string
	Client  *http.Client
}

func NewVIES(db *pgxpool.Pool) *VIES {
	return &VIES{db: db, BaseURL: viesBase, Client: &http.Client{Timeout: 5 * time.Second}}
}

type viesResponse struct {
	Valid bool   `json:"valid"`
	Name  string `json:"name"`
}

// Check — valid=false + err=nil означает «проверено, невалиден»; err — «не смогли проверить».
func (v *VIES) Check(ctx context.Context, vatNo string) (valid bool, name string, err error) {
	vatNo = strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(vatNo), " ", ""))
	if !validVATNo(vatNo) {
		return false, "", fmt.Errorf("bad vat number format")
	}
	var expires time.Time
	if v.db != nil {
		err := v.db.QueryRow(ctx, `SELECT valid, name, expires_at FROM acct_vies_cache WHERE vat_no=$1`, vatNo).
			Scan(&valid, &name, &expires)
		if err == nil && expires.After(time.Now()) {
			return valid, name, nil
		}
	}

	url := fmt.Sprintf("%s/ms/%s/vat/%s", strings.TrimRight(v.BaseURL, "/"), vatNo[:2], vatNo)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return false, "", err
	}
	resp, err := v.Client.Do(req)
	if err != nil {
		return false, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return false, "", fmt.Errorf("vies status %d", resp.StatusCode)
	}
	var out viesResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return false, "", err
	}
	if v.db != nil {
		if _, err := v.db.Exec(ctx, `INSERT INTO acct_vies_cache(vat_no,valid,name,checked_at,expires_at)
		    VALUES ($1,$2,$3,now(),now()+interval '24 hours')
		    ON CONFLICT (vat_no) DO UPDATE SET valid=EXCLUDED.valid, name=EXCLUDED.name,
		        checked_at=now(), expires_at=EXCLUDED.expires_at`,
			vatNo, out.Valid, out.Name); err != nil {
			return false, "", err
		}
	}
	return out.Valid, out.Name, nil
}
