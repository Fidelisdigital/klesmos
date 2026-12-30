package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFaucetDisabledByDefaultAndMainnet(t *testing.T) {
	s := &server{client: http.DefaultClient}
	for _, env := range []map[string]string{
		{},
		{"KLESMOS_FAUCET_ENABLED": "1", "KLESMOS_NETWORK": "mainnet", "KLESMOS_FUND_BIN": "/bin/true"},
	} {
		for k, v := range env {
			t.Setenv(k, v)
		}
		if len(env) == 0 {
			t.Setenv("KLESMOS_FAUCET_ENABLED", "")
			t.Setenv("KLESMOS_FUND_BIN", "")
			t.Setenv("KLESMOS_NETWORK", "")
		}
		rec := httptest.NewRecorder()
		s.handleFaucet(rec, httptest.NewRequest("POST", "/api/faucet", strings.NewReader(`{"address":"`+strings.Repeat("a", 40)+`"}`)))
		if rec.Code != 404 {
			t.Fatalf("code %d body %s", rec.Code, rec.Body)
		}
	}
}

func TestFaucetFundsFixedAmountAndCooldown(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "fund")
	script := "#!/bin/sh\necho '\"abc123\"'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KLESMOS_FAUCET_ENABLED", "1")
	t.Setenv("KLESMOS_NETWORK", "local")
	t.Setenv("KLESMOS_FUND_BIN", bin)
	t.Setenv("KLESMOS_FAUCET_AMOUNT", "200000")
	s := &server{client: http.DefaultClient}
	addr := strings.Repeat("b", 40)
	rec := httptest.NewRecorder()
	s.handleFaucet(rec, httptest.NewRequest("POST", "/api/faucet", strings.NewReader(`{"address":"`+addr+`","amount":999999999}`)))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"amount":200000`) || !strings.Contains(rec.Body.String(), "local test funds in CNPY") {
		t.Fatalf("code %d body %s", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	s.handleFaucet(rec, httptest.NewRequest("POST", "/api/faucet", strings.NewReader(`{"address":"`+addr+`"}`)))
	if rec.Code != 429 {
		t.Fatalf("cooldown code %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	s.handleFaucet(rec, httptest.NewRequest("POST", "/api/faucet", strings.NewReader(`{"address":"xyz"}`)))
	if rec.Code != 400 {
		t.Fatalf("bad addr code %d", rec.Code)
	}
}
