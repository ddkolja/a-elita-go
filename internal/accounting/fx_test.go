package accounting

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/shopspring/decimal"
)

func TestParseECB(t *testing.T) {
	raw := []byte(`<?xml version="1.0" encoding="UTF-8"?>
<gesmes:Envelope xmlns:gesmes="http://www.gesmes.org/xml/2002-08-01"
                 xmlns="http://www.ecb.int/vocabulary/2002-08-01/eurofxref">
  <Cube>
    <Cube time="2026-12-05">
      <Cube currency="USD" rate="1.0812"/>
      <Cube currency="GBP" rate="0.8421"/>
    </Cube>
  </Cube>
</gesmes:Envelope>`)
	date, rates, err := ParseECB(raw)
	if err != nil {
		t.Fatal(err)
	}
	if date.Format("2006-01-02") != "2026-12-05" {
		t.Fatalf("date=%v", date)
	}
	if rates["USD"].String() != "1.0812" || rates["GBP"].String() != "0.8421" {
		t.Fatalf("rates=%v", rates)
	}
	if !rates["EUR"].Equal(decimal.NewFromInt(1)) {
		t.Fatalf("EUR=%v", rates["EUR"])
	}
}

func TestVIESCheckRemote(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ms/EE/vat/EE101010101" {
			t.Errorf("path=%q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"valid":true,"name":"ACME OÜ"}`))
	}))
	defer srv.Close()
	v := &VIES{BaseURL: srv.URL, Client: srv.Client()}
	valid, name, err := v.Check(context.Background(), "EE101010101")
	if err != nil || !valid || name != "ACME OÜ" {
		t.Fatalf("valid=%v name=%q err=%v", valid, name, err)
	}
	if _, _, err := v.Check(context.Background(), "bad"); err == nil {
		t.Fatal("bad format accepted")
	}
}
