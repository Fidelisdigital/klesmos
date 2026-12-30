package main

// Browser funding faucet: LOCAL/DEV ONLY. Clearly labelled test funds.
// Disabled unless KLESMOS_FAUCET_ENABLED=1 and KLESMOS_NETWORK != mainnet.
// The API host runs the local fund helper (KLESMOS_FUND_BIN) with the node
// password/genesis from its own environment; the admin keystore (50003)
// and validator key never reach the browser. Amount is server-fixed.
// Per-address cooldown in memory; restart resets it (local dev only).

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

func faucetEnabled() bool {
	return os.Getenv("KLESMOS_FAUCET_ENABLED") == "1" &&
		!strings.EqualFold(os.Getenv("KLESMOS_NETWORK"), "mainnet") &&
		os.Getenv("KLESMOS_FUND_BIN") != ""
}

func faucetAmount() uint64 {
	if v := os.Getenv("KLESMOS_FAUCET_AMOUNT"); v != "" {
		if n, err := strconv.ParseUint(v, 10, 64); err == nil && n > 0 && n <= 1_000_000 {
			return n
		}
	}
	return 200_000
}

var (
	faucetMu   sync.Mutex
	faucetLast = map[string]time.Time{}
)

func (s *server) handleFaucet(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeJSON(w, 405, map[string]string{"error": "POST only"})
		return
	}
	if !faucetEnabled() {
		writeJSON(w, 404, map[string]string{"error": "faucet disabled (local/dev only)"})
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 4097))
	if err != nil || len(body) > 4096 {
		writeJSON(w, 400, map[string]string{"error": "invalid faucet request"})
		return
	}
	var req struct {
		Address string `json:"address"`
	}
	addr := ""
	if json.Unmarshal(body, &req) == nil {
		addr = strings.ToLower(strings.TrimSpace(req.Address))
	}
	if !isHex(addr, 40) {
		writeJSON(w, 400, map[string]string{"error": "40-hex address required"})
		return
	}
	faucetMu.Lock()
	if last, ok := faucetLast[addr]; ok && time.Since(last) < time.Minute {
		faucetMu.Unlock()
		writeJSON(w, 429, map[string]string{"error": "faucet cooldown: wait a minute"})
		return
	}
	faucetLast[addr] = time.Now()
	faucetMu.Unlock()

	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	amount := faucetAmount()
	cmd := exec.CommandContext(ctx, os.Getenv("KLESMOS_FUND_BIN"), addr, strconv.FormatUint(amount, 10))
	cmd.Env = os.Environ()
	out, err := cmd.Output()
	if err != nil {
		writeJSON(w, 502, map[string]string{"error": "faucet funding failed (local validator may be offline or out of funds)"})
		return
	}
	hash := strings.Trim(strings.TrimSpace(string(out)), "\"")
	writeJSON(w, 200, map[string]any{
		"address": addr, "amount": amount, "txHash": hash,
		"label": "local test funds in CNPY (local testnet; denomination route being tested)",
	})
}
