package main

// Stage 3: fee-pool / stake / receipts / listings proxy tests, including
// abuse cases. Upstream shapes mirror the plugin RPC exactly.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const feePoolBody = `{"pool":{"totalStaked":5000,"undistributed":10,"feesIn":500,"distributed":490,"rewardsClaimed":100,"held":400,"accPerShare":"123"},"minStakeAmount":100,"unbondingBlocks":30240,"backingFeeBps":100,"bondFeeBps":{"tier1":50,"tier2":25,"tier3":10}}`
const stakeBody = `{"address":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","amount":5000,"bankedRewards":3,"claimableRewards":42,"sinceHeight":10,"unbonds":[{"id":1,"ownerAddress":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","amount":700,"startedHeight":20,"maturityHeight":30260,"claimed":false}],"minStakeAmount":100,"unbondingBlocks":30240,"pool":{"totalStaked":5000,"undistributed":10,"feesIn":500,"distributed":490,"rewardsClaimed":100,"held":400,"accPerShare":"123"}}`
const receiptsBody = `{"receipts":[{"id":1,"bondId":2,"amount":20000,"holderAddress":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","originalBackerAddress":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","claimed":false,"listingPrice":19000,"createdHeight":30}]}`
const listingsBody = `{"listings":[{"id":1,"bondId":2,"amount":20000,"holderAddress":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","originalBackerAddress":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","claimed":false,"listingPrice":19000,"createdHeight":30}]}`

type stakingUpstream struct {
	*httptest.Server
	mu      sync.Mutex
	queries map[string]string
	counts  map[string]int
}

func newStakingUpstream(t *testing.T) *stakingUpstream {
	t.Helper()
	u := &stakingUpstream{queries: map[string]string{}, counts: map[string]int{}}
	bodies := map[string]string{
		"/v1/query/fee-pool": feePoolBody,
		"/v1/query/stake":    stakeBody,
		"/v1/query/receipts": receiptsBody,
		"/v1/query/listings": listingsBody,
		"/v1/tx":             `"abc123"`,
	}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.counts[r.URL.Path]++
		u.queries[r.URL.Path] = r.URL.RawQuery
		u.mu.Unlock()
		body, ok := bodies[r.URL.Path]
		if !ok {
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"error":"nope"}`))
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(u.Close)
	return u
}

func (u *stakingUpstream) total() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	n := 0
	for _, v := range u.counts {
		n += v
	}
	return n
}

func TestStakingEndpointsProxy(t *testing.T) {
	up := newStakingUpstream(t)
	s := &server{pluginRPC: up.URL, nodeRPC: up.URL, client: &http.Client{Timeout: time.Second}}
	addr := strings.Repeat("a", 40)
	for path, want := range map[string]string{
		"/api/fee-pool":                               `"totalStaked":5000`,
		"/api/stake?address=" + addr:                  `"claimableRewards":42`,
		"/api/stake?address=" + strings.ToUpper(addr): `"unbonds"`,
		"/api/receipts":                               `"listingPrice":19000`,
		"/api/listings":                               `"listings"`,
	} {
		rec := do(s, "GET", path, "", "")
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("GET %s = %d %s", path, rec.Code, rec.Body)
		}
	}
	rec := do(s, "GET", "/api/receipts?address="+strings.ToUpper(addr)+"&bondId=002", "", "")
	if rec.Code != 200 {
		t.Fatalf("filtered receipts = %d %s", rec.Code, rec.Body)
	}
	// Address canonicalised to lowercase and bondId to plain decimal
	// before proxying (plugin holder filter is case-sensitive).
	if q := up.queries["/v1/query/receipts"]; q != "address="+addr+"&bondId=2" {
		t.Errorf("receipts upstream query %q", q)
	}
	if q := up.queries["/v1/query/stake"]; q != "address="+addr {
		t.Errorf("stake upstream query %q", q)
	}
	// Version bump is served.
	rec = do(s, "GET", "/health", "", "")
	if !strings.Contains(rec.Body.String(), "klesmos build 2026-12-31.2") {
		t.Errorf("health version %s", rec.Body)
	}
}

func TestStakingAbuseInvalidInput(t *testing.T) {
	up := newStakingUpstream(t)
	s := &server{pluginRPC: up.URL, nodeRPC: up.URL, client: &http.Client{Timeout: time.Second}}
	addr := strings.Repeat("a", 40)
	bad := []string{
		"/api/stake", "/api/stake?address=", "/api/stake?address=bad",
		"/api/stake?address=" + strings.Repeat("a", 39),
		"/api/stake?address=" + strings.Repeat("a", 41),
		"/api/stake?address=" + strings.Repeat("g", 40),
		"/api/stake?address=0x" + strings.Repeat("a", 38),
		"/api/stake?address=" + addr + "&address=" + addr,
		"/api/stake?address=" + addr + "%26admin%3D1",
		"/api/receipts?address=bad",
		"/api/receipts?address=" + strings.Repeat("a", 39),
		"/api/receipts?bondId=0", "/api/receipts?bondId=-1",
		"/api/receipts?bondId=abc", "/api/receipts?bondId=1.5",
		"/api/receipts?bondId=1%26admin%3D1",
		"/api/receipts?bondId=99999999999999999999999999",
		"/api/receipts?bondId=1&bondId=2",
		"/api/receipts?address=" + addr + "&address=" + addr,
	}
	for _, path := range bad {
		if rec := do(s, "GET", path, "", ""); rec.Code != 400 {
			t.Errorf("GET %s = %d, want 400", path, rec.Code)
		}
	}
	if up.total() != 0 {
		t.Fatalf("invalid staking input reached upstream %d times", up.total())
	}
	// Wrong methods on every new read route: 405, nothing upstream.
	reads := []string{"/api/fee-pool", "/api/stake?address=" + addr, "/api/receipts", "/api/listings"}
	for _, path := range reads {
		for _, method := range []string{"POST", "PUT", "DELETE", "PATCH"} {
			rec := do(s, method, path, `{}`, "application/json")
			if rec.Code != 405 || !strings.Contains(rec.Header().Get("Allow"), "GET") {
				t.Errorf("%s %s = %d allow=%q", method, path, rec.Code, rec.Header().Get("Allow"))
			}
		}
	}
	if up.total() != 0 {
		t.Fatalf("wrong-method staking requests reached upstream %d times", up.total())
	}
	// Lookalike / admin paths stay 404.
	for _, path := range []string{"/api/fee-pool/extra", "/api/stake/extra", "/api/receipts/1",
		"/api/listings/extra", "/api/fee_pool", "/api/staking", "/api/admin/fee-pool"} {
		if rec := do(s, "GET", path, "", ""); rec.Code != 404 {
			t.Errorf("GET %s = %d, want 404", path, rec.Code)
		}
	}
	if up.total() != 0 {
		t.Fatalf("lookalike paths reached upstream %d times", up.total())
	}
}

func TestStakingOfflineAndMalformedUpstream(t *testing.T) {
	addr := strings.Repeat("a", 40)
	paths := []string{"/api/fee-pool", "/api/stake?address=" + addr, "/api/receipts", "/api/listings"}
	// Plugin down: explicit 502 on every new route, no invented zeros.
	s := &server{pluginRPC: "http://127.0.0.1:1", nodeRPC: "http://127.0.0.1:1",
		client: &http.Client{Timeout: time.Second}}
	for _, path := range paths {
		if rec := do(s, "GET", path, "", ""); rec.Code != 502 {
			t.Errorf("offline GET %s = %d", path, rec.Code)
		}
	}
	// Wrong-shape 200s must not be dressed up as chain data.
	type resp = struct {
		code int
		body string
	}
	cases := map[string]map[string]resp{
		"fee-pool empty object":  {"/v1/query/fee-pool": {200, `{}`}},
		"fee-pool null pool":     {"/v1/query/fee-pool": {200, `{"pool":null,"minStakeAmount":100,"unbondingBlocks":30240,"backingFeeBps":100,"bondFeeBps":{"tier1":50,"tier2":25,"tier3":10}}`}},
		"fee-pool missing tiers": {"/v1/query/fee-pool": {200, `{"pool":{"totalStaked":0,"undistributed":0,"feesIn":0,"distributed":0,"rewardsClaimed":0,"held":0,"accPerShare":"0"},"minStakeAmount":100,"unbondingBlocks":30240,"backingFeeBps":100,"bondFeeBps":{"tier1":50}}`}},
		"fee-pool html":          {"/v1/query/fee-pool": {200, `<html/>`}},
		"stake missing unbonds":  {"/v1/query/stake": {200, `{"address":"` + addr + `","amount":0,"claimableRewards":0,"pool":{}}`}},
		"stake null unbonds":     {"/v1/query/stake": {200, `{"address":"` + addr + `","amount":0,"claimableRewards":0,"unbonds":null,"pool":{}}`}},
		"stake bad address echo": {"/v1/query/stake": {200, `{"address":"bad","amount":0,"claimableRewards":0,"unbonds":[],"pool":{}}`}},
		"receipts null":          {"/v1/query/receipts": {200, `{"receipts":null}`}},
		"receipts wrong key":     {"/v1/query/receipts": {200, `{"listings":[]}`}},
		"listings null":          {"/v1/query/listings": {200, `{"listings":null}`}},
		"listings string":        {"/v1/query/listings": {200, `{"listings":"x"}`}},
		"listings trailing junk": {"/v1/query/listings": {200, `{"listings":[]}x`}},
	}
	routeFor := map[string]string{
		"/v1/query/fee-pool": "/api/fee-pool",
		"/v1/query/stake":    "/api/stake?address=" + addr,
		"/v1/query/receipts": "/api/receipts",
		"/v1/query/listings": "/api/listings",
	}
	for name, bodies := range cases {
		up := stubUpstream(t, bodies)
		s := &server{pluginRPC: up.URL, nodeRPC: up.URL, client: &http.Client{Timeout: time.Second}}
		for upstreamPath := range bodies {
			if rec := do(s, "GET", routeFor[upstreamPath], "", ""); rec.Code != 502 {
				t.Errorf("%s: GET %s = %d body %s", name, routeFor[upstreamPath], rec.Code, rec.Body)
			}
		}
	}
	// Empty-but-real state passes through honestly.
	up := stubUpstream(t, map[string]resp{
		"/v1/query/receipts": {200, `{"receipts":[]}`},
		"/v1/query/listings": {200, `{"listings":[]}`},
	})
	s = &server{pluginRPC: up.URL, nodeRPC: up.URL, client: &http.Client{Timeout: time.Second}}
	if rec := do(s, "GET", "/api/receipts", "", ""); rec.Code != 200 || rec.Body.String() != `{"receipts":[]}` {
		t.Errorf("empty receipts = %d %s", rec.Code, rec.Body)
	}
	if rec := do(s, "GET", "/api/listings", "", ""); rec.Code != 200 || rec.Body.String() != `{"listings":[]}` {
		t.Errorf("empty listings = %d %s", rec.Code, rec.Body)
	}
}

func TestStakingTxTypesAccepted(t *testing.T) {
	up := newStakingUpstream(t)
	s := &server{pluginRPC: up.URL, nodeRPC: up.URL, client: &http.Client{Timeout: time.Second}}
	// All fourteen wallet tx types pass shape validation.
	for _, typ := range []string{"register_creator", "post_bond", "back", "heartbeat", "settle",
		"claim_refund", "claim_bond_back", "klesmos_stake", "claim_fee_rewards", "begin_unstake",
		"claim_unstaked", "list_backing_receipt", "cancel_receipt_listing", "buy_backing_receipt"} {
		if rec := do(s, "POST", "/api/tx/submit", validTx(typ), "application/json"); rec.Code != 200 {
			t.Errorf("valid %s = %d %s", typ, rec.Code, rec.Body)
		}
	}
	// Near-miss names are still rejected before proxying.
	for _, typ := range []string{"stake", "unstake", "claim_rewards", "list_receipt",
		"buy_receipt", "cancel_listing", "klesmos-stake", "KLESMOS_STAKE"} {
		if rec := do(s, "POST", "/api/tx/submit", validTx(typ), "application/json"); rec.Code != 400 {
			t.Errorf("near-miss %s = %d, want 400", typ, rec.Code)
		}
	}
}
