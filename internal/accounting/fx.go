package accounting

import (
	"context"
	"encoding/xml"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"
)

// ecbURL — официальный бесплатный курс ЕЦБ (USD/GBP/… к EUR, без ключа).
const ecbURL = "https://www.ecb.europa.eu/stats/eurofxref/eurofxref-daily.xml"

type ecbEnvelope struct {
	Wrappers []struct {
		Dated []struct {
			Time  string `xml:"time,attr"`
			Rates []struct {
				Currency string `xml:"currency,attr"`
				Rate     string `xml:"rate,attr"`
			} `xml:"Cube"`
		} `xml:"Cube"`
	} `xml:"Cube"`
}

// ParseECB — дата и курсы к EUR из eurofxref-daily.xml. EUR добавляется как 1.
func ParseECB(raw []byte) (time.Time, map[string]decimal.Decimal, error) {
	var env ecbEnvelope
	if err := xml.Unmarshal(raw, &env); err != nil {
		return time.Time{}, nil, fmt.Errorf("ecb parse: %w", err)
	}
	for _, w := range env.Wrappers {
		for _, day := range w.Dated {
			if day.Time == "" {
				continue
			}
			d, err := time.Parse("2006-01-02", day.Time)
			if err != nil {
				return time.Time{}, nil, fmt.Errorf("ecb date %q: %w", day.Time, err)
			}
			rates := map[string]decimal.Decimal{"EUR": decimal.NewFromInt(1)}
			for _, r := range day.Rates {
				v, err := decimal.NewFromString(r.Rate)
				if err != nil || !v.IsPositive() {
					return time.Time{}, nil, fmt.Errorf("ecb rate %s=%q", r.Currency, r.Rate)
				}
				rates[r.Currency] = v
			}
			return d, rates, nil
		}
	}
	return time.Time{}, nil, fmt.Errorf("ecb: no dated cube")
}

// FX — загрузка курсов в acct_fx_rates (идемпотентно по дате/валюте).
type FX struct {
	db     *pgxpool.Pool
	URL    string
	Client *http.Client
}

func NewFX(db *pgxpool.Pool) *FX {
	return &FX{db: db, URL: ecbURL, Client: &http.Client{Timeout: 10 * time.Second}}
}

func (f *FX) Refresh(ctx context.Context) (time.Time, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.URL, http.NoBody)
	if err != nil {
		return time.Time{}, 0, err
	}
	resp, err := f.Client.Do(req)
	if err != nil {
		return time.Time{}, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return time.Time{}, 0, fmt.Errorf("ecb status %d", resp.StatusCode)
	}
	raw := make([]byte, 0, 64<<10)
	buf := make([]byte, 16<<10)
	for {
		n, err := resp.Body.Read(buf)
		raw = append(raw, buf[:n]...)
		if err != nil {
			break
		}
	}
	date, rates, err := ParseECB(raw)
	if err != nil {
		return time.Time{}, 0, err
	}
	for cur, rate := range rates {
		if _, err := f.db.Exec(ctx, `INSERT INTO acct_fx_rates(rate_date,currency,rate)
		    VALUES ($1,$2,$3) ON CONFLICT (rate_date,currency) DO UPDATE SET rate=EXCLUDED.rate, fetched_at=now()`,
			date, cur, rate); err != nil {
			return date, 0, fmt.Errorf("ecb store %s: %w", cur, err)
		}
	}
	return date, len(rates), nil
}
