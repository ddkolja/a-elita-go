package httpx

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRecoverReturns500AndKeepsServing(t *testing.T) {
	h := Chain(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("boom")
	}), Recover)
	for range 2 {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d", rec.Code)
		}
		if strings.TrimSpace(rec.Body.String()) != `{"error":"internal"}` {
			t.Fatalf("body = %s", rec.Body.String())
		}
	}
}

func TestRequestIDGeneratedAndPropagated(t *testing.T) {
	var got string
	h := Chain(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = RequestID(r.Context())
	}), RequestIDMW)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if len(got) != 32 || rec.Header().Get("X-Request-Id") != got {
		t.Fatalf("generated id = %q, header = %q", got, rec.Header().Get("X-Request-Id"))
	}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Request-Id", "abc")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if got != "abc" || rec.Header().Get("X-Request-Id") != "abc" {
		t.Fatalf("incoming id not kept: %q", got)
	}
}

func TestErrorWritesJSON(t *testing.T) {
	rec := httptest.NewRecorder()
	Error(rec, httptest.NewRequest(http.MethodGet, "/x", nil), http.StatusUnprocessableEntity, "bad input")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("content-type = %q", ct)
	}
	if strings.TrimSpace(rec.Body.String()) != `{"error":"bad input"}` {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

func TestAPIError(t *testing.T) {
	var err error = APIError{Status: http.StatusNotFound, Msg: "document not found"}
	var ae APIError
	if !errors.As(err, &ae) || ae.Status != http.StatusNotFound || err.Error() != "document not found" {
		t.Fatalf("APIError misbehaves: %v", err)
	}
}
