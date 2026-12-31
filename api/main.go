// Klesmos API: thin read layer over plugin QueryState RPC (50010) and node
// RPC height (50002 POST /v1/query/height, shape from upstream tutorial test).
// No fake data: upstream down => explicit offline error, empty chain => [].
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

const Version = "klesmos build 2026-12-31.2"

type server struct {
	pluginRPC string
	nodeRPC   string
	client    *http.Client
}

func blockTimeMS() uint64 { if n,err:=strconv.ParseUint(os.Getenv("KLESMOS_BLOCK_TIME_MS"),10,64); err==nil && n>0 {return n}; return 20000 }
func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// getOnly rejects wrong methods on read routes instead of serving them.
func getOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET only"})
			return
		}
		h(w, r)
	}
}

func isHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

// parseID accepts only a plain decimal id > 0 (no sign, spaces, hex, or
// query-injection characters) and returns its canonical form.
func parseID(s string) (uint64, bool) {
	if s == "" {
		return 0, false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	id, err := strconv.ParseUint(s, 10, 64)
	return id, err == nil && id > 0
}

// decodeUpstream reads a whole upstream JSON body (capped) and unmarshals
// it, so oversized bodies and trailing garbage are rejected rather than
// silently truncated to the first JSON value.
func decodeUpstream(resp *http.Response, out any) bool {
	body, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	return err == nil && len(body) <= 1<<20 && json.Unmarshal(body, out) == nil
}

// relayUpstream forwards an upstream JSON body verbatim. A non-JSON or
// oversized body means we are not talking to the expected service, so it
// is reported as a bad gateway instead of being dressed up as real data.
func relayUpstream(w http.ResponseWriter, resp *http.Response, valid func([]byte) bool) {
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if err != nil || len(body) > 1<<20 || !json.Valid(body) || (valid != nil && resp.StatusCode == http.StatusOK && !valid(body)) {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "upstream malformed"})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)
}

// Shape checks for 200 responses: a wrong service answering valid JSON
// of the wrong shape must not be shown to the web app as chain data.
func validBondsBody(b []byte) bool {
	var out struct {
		Bonds *[]json.RawMessage `json:"bonds"`
	}
	return json.Unmarshal(b, &out) == nil && out.Bonds != nil
}
func validBondBody(b []byte) bool {
	var out struct {
		Bond     *map[string]json.RawMessage `json:"bond"`
		Deposits *[]json.RawMessage          `json:"deposits"`
	}
	return json.Unmarshal(b, &out) == nil && out.Bond != nil && out.Deposits != nil
}
func validTxBody(b []byte) bool {
	var hash string
	if json.Unmarshal(b, &hash) == nil {
		return hash != ""
	}
	var obj map[string]json.RawMessage
	return json.Unmarshal(b, &obj) == nil && len(obj) > 0
}

func validFeePoolBody(b []byte) bool {
	var out struct {
		Pool            *map[string]json.RawMessage `json:"pool"`
		MinStakeAmount  *uint64                     `json:"minStakeAmount"`
		UnbondingBlocks *uint64                     `json:"unbondingBlocks"`
		BackingFeeBps   *uint64                     `json:"backingFeeBps"`
		BondFeeBps      *map[string]uint64          `json:"bondFeeBps"`
	}
	if json.Unmarshal(b, &out) != nil || out.Pool == nil || out.MinStakeAmount == nil ||
		out.UnbondingBlocks == nil || out.BackingFeeBps == nil || out.BondFeeBps == nil {
		return false
	}
	for _, k := range []string{"totalStaked", "undistributed", "feesIn", "distributed", "rewardsClaimed", "held", "accPerShare"} {
		if _, ok := (*out.Pool)[k]; !ok {
			return false
		}
	}
	for _, k := range []string{"tier1", "tier2", "tier3"} {
		if _, ok := (*out.BondFeeBps)[k]; !ok {
			return false
		}
	}
	return true
}
func validStakeBody(b []byte) bool {
	var out struct {
		Address          string                      `json:"address"`
		Amount           *uint64                     `json:"amount"`
		ClaimableRewards *uint64                     `json:"claimableRewards"`
		Unbonds          *[]json.RawMessage          `json:"unbonds"`
		Pool             *map[string]json.RawMessage `json:"pool"`
	}
	return json.Unmarshal(b, &out) == nil && isHex(out.Address, 40) && out.Amount != nil &&
		out.ClaimableRewards != nil && out.Unbonds != nil && out.Pool != nil
}
func validReceiptsBody(b []byte) bool {
	var out struct {
		Receipts *[]json.RawMessage `json:"receipts"`
	}
	return json.Unmarshal(b, &out) == nil && out.Receipts != nil
}
func validStakeReceiptsBody(b []byte) bool {
	var out struct {
		StakeReceipts *[]json.RawMessage `json:"stakeReceipts"`
	}
	return json.Unmarshal(b, &out) == nil && out.StakeReceipts != nil
}
func validStakeListingsBody(b []byte) bool {
	var out struct {
		StakeListings *[]json.RawMessage `json:"stakeListings"`
	}
	return json.Unmarshal(b, &out) == nil && out.StakeListings != nil
}
func validListingsBody(b []byte) bool {
	var out struct {
		Listings *[]json.RawMessage `json:"listings"`
	}
	return json.Unmarshal(b, &out) == nil && out.Listings != nil
}

// singleParam rejects duplicated query params (ambiguous which value the
// caller meant) and returns the sole value, or "" when absent.
func singleParam(r *http.Request, name string) (string, bool) {
	vals, present := r.URL.Query()[name]
	if !present {
		return "", true
	}
	if len(vals) != 1 {
		return "", false
	}
	return vals[0], true
}

func (s *server) proxy(w http.ResponseWriter, url string, valid func([]byte) bool) {
	resp, err := s.client.Get(url)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "plugin rpc offline", "detail": err.Error()})
		return
	}
	relayUpstream(w, resp, valid)
}

func (s *server) postProxy(w http.ResponseWriter, url string, body []byte, valid func([]byte) bool) {
	resp, err := s.client.Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "node unreachable", "detail": err.Error()})
		return
	}
	relayUpstream(w, resp, valid)
}

func (s *server) height() (uint64, bool) {
	resp, err := s.client.Post(s.nodeRPC+"/v1/query/height", "application/json", strings.NewReader("{}"))
	if err != nil {
		return 0, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, false
	}
	var out struct {
		Height *uint64 `json:"height"`
	}
	if !decodeUpstream(resp, &out) || out.Height == nil {
		return 0, false
	}
	return *out.Height, true
}

func (s *server) pluginUp() bool {
	// Validate the bonds payload shape, not just a 200 from any service.
	_, err := s.fetchBonds()
	return err == nil
}

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", getOnly(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true, "version": Version})
	}))
	mux.HandleFunc("/api/status", getOnly(func(w http.ResponseWriter, r *http.Request) {
		h, nodeUp := s.height()
		var height any
		if nodeUp {
			height = h
		}
		writeJSON(w, 200, map[string]any{
			"version": Version, "nodeUp": nodeUp, "height": height,
			"pluginUp": s.pluginUp(), "faucetEnabled": faucetEnabled(), "faucetAmount": faucetAmount(), "unit": "CNPY", "blockTimeMs": blockTimeMS(), "pitch": "Capped refund if a bonded creator stops checking in. Testing CNPY-denominated bonds.",
		})
	}))
	mux.HandleFunc("/api/bonds", getOnly(func(w http.ResponseWriter, r *http.Request) {
		s.proxy(w, s.pluginRPC+"/v1/query/bonds", validBondsBody)
	}))
	// Browser-signed tx proxy: signed tx only, keys never reach API,
	// admin RPC 50003 is never proxied.
	mux.HandleFunc("/api/tx/submit", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			writeJSON(w, 405, map[string]string{"error": "POST only"})
			return
		}
		if ct := r.Header.Get("Content-Type"); ct != "application/json" && !strings.HasPrefix(ct, "application/json;") {
			writeJSON(w, 415, map[string]string{"error": "application/json required"})
			return
		}
		// Read one byte past the cap so an oversized body is rejected
		// outright, never silently truncated into a valid-looking tx.
		body, err := io.ReadAll(io.LimitReader(r.Body, 65537))
		if err == nil && len(body) > 65536 {
			writeJSON(w, 413, map[string]string{"error": "tx too large"})
			return
		}
		if err != nil || !json.Valid(body) {
			writeJSON(w, 400, map[string]string{"error": "invalid tx json"})
			return
		}
		var probe struct {
			Type      string          `json:"type"`
			Msg       json.RawMessage `json:"msg"`
			Signature *struct {
				PublicKey string `json:"publicKey"`
				Signature string `json:"signature"`
			} `json:"signature"`
			Time          uint64 `json:"time"`
			CreatedHeight uint64 `json:"createdHeight"`
			Fee           uint64 `json:"fee"`
			Memo          string `json:"memo"`
			NetworkID     uint64 `json:"networkID"`
			ChainID       uint64 `json:"chainID"`
		}
		// Only the seventeen Klesmos tx types the browser wallet signs; this
		// endpoint is not a generic signed-tx relay. Ed25519 public keys
		// are 32 bytes and signatures 64 bytes, hex encoded.
		known := map[string]bool{"register_creator": true, "post_bond": true, "back": true,
			"heartbeat": true, "settle": true, "claim_refund": true, "claim_bond_back": true,
			"klesmos_stake": true, "claim_fee_rewards": true, "begin_unstake": true,
			"claim_unstaked": true, "list_backing_receipt": true,
			"cancel_receipt_listing": true, "buy_backing_receipt": true,
			"list_stake_receipt": true, "cancel_stake_receipt_listing": true, "buy_stake_receipt": true}
		msgObj := map[string]json.RawMessage{}
		if json.Unmarshal(body, &probe) != nil || !known[probe.Type] ||
			json.Unmarshal(probe.Msg, &msgObj) != nil || len(msgObj) == 0 ||
			probe.Signature == nil || !isHex(probe.Signature.PublicKey, 64) || !isHex(probe.Signature.Signature, 128) {
			writeJSON(w, 400, map[string]string{"error": "signed tx required"})
			return
		}
		s.postProxy(w, s.nodeRPC+"/v1/tx", body, validTxBody)
	})
	mux.HandleFunc("/api/tx/status", getOnly(func(w http.ResponseWriter, r *http.Request) {
		hash := strings.ToLower(r.URL.Query().Get("hash"))
		sender := strings.ToLower(r.URL.Query().Get("sender"))
		if !isHex(hash, 64) {
			writeJSON(w, 400, map[string]string{"error": "64-hex hash required"})
			return
		}
		if sender != "" && !isHex(sender, 40) {
			writeJSON(w, 400, map[string]string{"error": "40-hex sender required"})
			return
		}
		body, _ := json.Marshal(map[string]string{"hash": hash})
		resp, err := s.client.Post(s.nodeRPC+"/v1/query/tx-by-hash", "application/json", bytes.NewReader(body))
		if err != nil {
			writeJSON(w, 502, map[string]string{"error": "node unreachable"})
			return
		}
		defer resp.Body.Close()
		var q struct {
			Height    uint64 `json:"height"`
			Committed bool   `json:"committed"`
			Error     string `json:"error"`
		}
		decoded := decodeUpstream(resp, &q)
		// The node answers 404 "transaction not found" for a tx that has
		// not landed yet: that is pending (or failed, checked below), not
		// a broken upstream. Anything else non-200/undecodable is malformed.
		notFound := resp.StatusCode == http.StatusNotFound && decoded &&
			strings.Contains(strings.ToLower(q.Error), "not found")
		if !notFound && (resp.StatusCode != http.StatusOK || !decoded) {
			writeJSON(w, 502, map[string]string{"error": "node malformed"})
			return
		}
		state := "pending"
		if q.Committed {
			state = "confirmed"
		}
		if state == "pending" && sender != "" {
			fb, _ := json.Marshal(map[string]any{"address": sender, "perPage": 20})
			fr, ferr := s.client.Post(s.nodeRPC+"/v1/query/failed-txs", "application/json", bytes.NewReader(fb))
			if ferr != nil {
				writeJSON(w, 502, map[string]string{"error": "node unreachable"})
				return
			}
			defer fr.Body.Close()
			var fq struct {
				Results []struct {
					TxHash string `json:"txHash"`
					Error  struct {
						Msg string `json:"msg"`
					} `json:"error"`
				} `json:"results"`
			}
			if fr.StatusCode != http.StatusOK || !decodeUpstream(fr, &fq) {
				writeJSON(w, 502, map[string]string{"error": "node malformed"})
				return
			}
			for _, res := range fq.Results {
				if strings.EqualFold(res.TxHash, hash) {
					writeJSON(w, 200, map[string]any{"hash": hash, "state": "failed", "height": q.Height, "error": res.Error.Msg})
					return
				}
			}
		}
		writeJSON(w, 200, map[string]any{"hash": hash, "state": state, "height": q.Height})
	}))
	mux.HandleFunc("/api/account", getOnly(func(w http.ResponseWriter, r *http.Request) {
		addr := strings.ToLower(r.URL.Query().Get("address"))
		if !isHex(addr, 40) {
			writeJSON(w, 400, map[string]string{"error": "40-hex address required"})
			return
		}
		body, _ := json.Marshal(map[string]string{"address": addr})
		s.postProxy(w, s.nodeRPC+"/v1/query/account", body, nil)
	}))
	mux.HandleFunc("/api/fee-pool", getOnly(func(w http.ResponseWriter, r *http.Request) {
		s.proxy(w, s.pluginRPC+"/v1/query/fee-pool", validFeePoolBody)
	}))
	mux.HandleFunc("/api/stake", getOnly(func(w http.ResponseWriter, r *http.Request) {
		addr, ok := singleParam(r, "address")
		addr = strings.ToLower(addr)
		if !ok || !isHex(addr, 40) {
			writeJSON(w, 400, map[string]string{"error": "40-hex address required"})
			return
		}
		s.proxy(w, s.pluginRPC+"/v1/query/stake?address="+addr, validStakeBody)
	}))
	mux.HandleFunc("/api/receipts", getOnly(func(w http.ResponseWriter, r *http.Request) {
		addr, okAddr := singleParam(r, "address")
		bondID, okBond := singleParam(r, "bondId")
		if !okAddr || !okBond {
			writeJSON(w, 400, map[string]string{"error": "duplicate query parameter"})
			return
		}
		q := []string{}
		if addr != "" {
			// Plugin holder filter is case-sensitive; canonicalise.
			addr = strings.ToLower(addr)
			if !isHex(addr, 40) {
				writeJSON(w, 400, map[string]string{"error": "40-hex address required"})
				return
			}
			q = append(q, "address="+addr)
		}
		if bondID != "" {
			id, ok := parseID(bondID)
			if !ok {
				writeJSON(w, 400, map[string]string{"error": "bond id required"})
				return
			}
			q = append(q, "bondId="+strconv.FormatUint(id, 10))
		}
		url := s.pluginRPC + "/v1/query/receipts"
		if len(q) > 0 {
			url += "?" + strings.Join(q, "&")
		}
		s.proxy(w, url, validReceiptsBody)
	}))
	mux.HandleFunc("/api/listings", getOnly(func(w http.ResponseWriter, r *http.Request) {
		s.proxy(w, s.pluginRPC+"/v1/query/listings", validListingsBody)
	}))
	mux.HandleFunc("/api/stake-receipts", getOnly(func(w http.ResponseWriter, r *http.Request) {
		addr, ok := singleParam(r, "address")
		if !ok {
			writeJSON(w, 400, map[string]string{"error": "duplicate query parameter"})
			return
		}
		url := s.pluginRPC + "/v1/query/stake-receipts"
		if addr != "" {
			addr = strings.ToLower(addr)
			if !isHex(addr, 40) {
				writeJSON(w, 400, map[string]string{"error": "40-hex address required"})
				return
			}
			url += "?address=" + addr
		}
		s.proxy(w, url, validStakeReceiptsBody)
	}))
	mux.HandleFunc("/api/stake-listings", getOnly(func(w http.ResponseWriter, r *http.Request) {
		s.proxy(w, s.pluginRPC+"/v1/query/stake-listings", validStakeListingsBody)
	}))
	mux.HandleFunc("/api/faucet", s.handleFaucet)
	mux.HandleFunc("/api/explorer/status", getOnly(s.explorerStatus))
	mux.HandleFunc("/api/explorer/blocks", getOnly(s.explorerBlocks))
	mux.HandleFunc("/api/explorer/txs", getOnly(s.explorerTxs))
	mux.HandleFunc("/api/explorer/tx", getOnly(s.explorerTx))
	mux.HandleFunc("/api/explorer/search", getOnly(s.explorerSearch))
	mux.HandleFunc("/api/badge/", getOnly(s.handleBadge))
	mux.HandleFunc("/api/alerts", getOnly(s.handleAlerts))
	mux.HandleFunc("/api/bonds/", getOnly(func(w http.ResponseWriter, r *http.Request) {
		id, ok := parseID(strings.TrimPrefix(r.URL.Path, "/api/bonds/"))
		if !ok {
			writeJSON(w, 400, map[string]string{"error": "bond id required"})
			return
		}
		s.proxy(w, s.pluginRPC+"/v1/query/bond?id="+strconv.FormatUint(id, 10), validBondBody)
	}))
	// Everything else, admin/keystore paths included, is a plain 404.
	// The admin RPC is never proxied and no route reaches it.
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 404, map[string]string{"error": "not found"})
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Reject traversal spellings before the mux can clean/redirect
		// them into a real route.
		if strings.Contains(r.URL.Path, "..") || strings.Contains(r.URL.Path, "\\") ||
			strings.Contains(r.URL.Path, "//") || r.URL.Path == "/api/badge" {
			writeJSON(w, 404, map[string]string{"error": "not found"})
			return
		}
		mux.ServeHTTP(w, r)
	})
}

type bondView struct {
	ID                  uint64 `json:"id"`
	CreatorAddress      string `json:"creatorAddress"`
	Amount              uint64 `json:"amount"`
	RefundCap           uint64 `json:"refundCap"`
	RaiseCap            uint64 `json:"raiseCap"`
	TotalDeposits       uint64 `json:"totalDeposits"`
	TotalCovered        uint64 `json:"totalCovered"`
	CoveragePercent     uint64 `json:"coveragePercent"`
	TermEndHeight       uint64 `json:"termEndHeight"`
	HeartbeatInterval   uint64 `json:"heartbeatInterval"`
	LastHeartbeatHeight uint64 `json:"lastHeartbeatHeight"`
	Settled             bool   `json:"settled"`
	Missed              bool   `json:"missed"`
}

func (s *server) fetchBonds() ([]bondView, error) {
	resp, err := s.client.Get(s.pluginRPC + "/v1/query/bonds")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("plugin status %d", resp.StatusCode)
	}
	// Pointer so a payload with no bonds field is malformed upstream,
	// not an invented empty chain. The plugin always sends [] when empty.
	var out struct {
		Bonds *[]bondView `json:"bonds"`
	}
	if !decodeUpstream(resp, &out) {
		return nil, fmt.Errorf("plugin bonds malformed")
	}
	if out.Bonds == nil {
		return nil, fmt.Errorf("plugin bonds missing")
	}
	return *out.Bonds, nil
}

// deadlineOf saturates instead of wrapping on malformed upstream heights.
func deadlineOf(b bondView) uint64 {
	if b.LastHeartbeatHeight > math.MaxUint64-b.HeartbeatInterval {
		return math.MaxUint64
	}
	return b.LastHeartbeatHeight + b.HeartbeatInterval
}
func shortAddr(a string) string {
	if len(a) < 13 {
		return a
	}
	return a[:8] + "..." + a[len(a)-4:]
}
func bondStatus(b bondView) string {
	if b.Settled && b.Missed {
		return "missed - covered refunds open"
	}
	if b.Settled {
		return "term met"
	}
	return "active"
}

// Badge from real bond state only. /api/badge/{id}.svg or /api/badge/{id} (JSON)
func (s *server) handleBadge(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/badge/")
	svg := strings.HasSuffix(rest, ".svg")
	idStr := strings.TrimSuffix(rest, ".svg")
	id, ok := parseID(idStr)
	if !ok {
		writeJSON(w, 400, map[string]string{"error": "bond id required"})
		return
	}
	bonds, err := s.fetchBonds()
	if err != nil {
		writeJSON(w, 502, map[string]string{"error": "plugin rpc offline"})
		return
	}
	for _, b := range bonds {
		if b.ID != id {
			continue
		}
		deadline := deadlineOf(b)
		if !svg {
			writeJSON(w, 200, map[string]any{"bondId": b.ID, "creator": b.CreatorAddress, "bond": b.Amount,
				"refundCap": b.RefundCap, "raiseCap": b.RaiseCap, "coveragePercent": b.CoveragePercent,
				"deadlineHeight": deadline, "status": bondStatus(b),
				"note": "Missed check-in protection only. Proof link is not delivery proof."})
			return
		}
		w.Header().Set("Content-Type", "image/svg+xml")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		fmt.Fprintf(w, `<svg xmlns="http://www.w3.org/2000/svg" width="360" height="92"><rect width="360" height="92" rx="10" fill="#111827"/><text x="14" y="24" fill="#fff" font-family="sans-serif" font-size="15" font-weight="bold">Klesmos Bonded #%d</text><text x="14" y="46" fill="#d1d5db" font-family="sans-serif" font-size="12">creator %s</text><text x="14" y="64" fill="#d1d5db" font-family="sans-serif" font-size="12">bond %d - coverage %d%% - deadline %d</text><text x="14" y="82" fill="#9ca3af" font-family="sans-serif" font-size="11">%s - missed check-in only</text></svg>`,
			b.ID, html.EscapeString(shortAddr(b.CreatorAddress)),
			b.Amount, b.CoveragePercent, deadline, html.EscapeString(bondStatus(b)))
		return
	}
	writeJSON(w, 404, map[string]string{"error": "bond not found"})
}

// Alerts from real height + bonds. Keeper uses this; heartbeat never automated.
func (s *server) handleAlerts(w http.ResponseWriter, r *http.Request) {
	window := uint64(20)
	if r.URL.Query().Has("window") {
		n, ok := parseID(r.URL.Query().Get("window"))
		if strings.Trim(r.URL.Query().Get("window"), "0") == "" && r.URL.Query().Get("window") != "" {
			n, ok = 0, true
		}
		if !ok || n > 100000 {
			writeJSON(w, 400, map[string]string{"error": "window 0-100000 required"})
			return
		}
		window = n
	}
	height, nodeUp := s.height()
	bonds, err := s.fetchBonds()
	if err != nil || !nodeUp {
		writeJSON(w, 502, map[string]string{"error": "node or plugin offline"})
		return
	}
	type alert struct {
		BondID         uint64 `json:"bondId"`
		Kind           string `json:"kind"`
		DeadlineHeight uint64 `json:"deadlineHeight"`
		Height         uint64 `json:"height"`
	}
	alerts := []alert{}
	for _, b := range bonds {
		deadline := deadlineOf(b)
		switch {
		case b.Settled && b.Missed:
			alerts = append(alerts, alert{b.ID, "claim-open", deadline, height})
		case !b.Settled && deadline < b.TermEndHeight && height > deadline:
			alerts = append(alerts, alert{b.ID, "missed-settle-due", deadline, height})
		case !b.Settled && deadline >= height && deadline-height <= window:
			alerts = append(alerts, alert{b.ID, "deadline-approaching", deadline, height})
		}
	}
	writeJSON(w, 200, map[string]any{"height": height, "window": window, "alerts": alerts})
}

func main() {
	s := &server{
		pluginRPC: envOr("KLESMOS_PLUGIN_RPC", "http://localhost:50010"),
		nodeRPC:   envOr("KLESMOS_NODE_RPC", "http://localhost:50002"),
		client:    &http.Client{Timeout: 3 * time.Second},
	}
	addr := envOr("KLESMOS_API_ADDR", ":8080")
	log.Printf("%s api listening on %s plugin=%s node=%s", Version, addr, s.pluginRPC, s.nodeRPC)
	log.Fatal(http.ListenAndServe(addr, s.routes()))
}
