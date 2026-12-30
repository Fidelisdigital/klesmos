package main

// Abuse/edge tests: malformed input must be rejected before it reaches
// an upstream, and a broken upstream must never be dressed up as data.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type countingUpstream struct {
	*httptest.Server
	mu     sync.Mutex
	counts map[string]int
	lastID string
}

func newCountingUpstream(t *testing.T) *countingUpstream {
	t.Helper()
	c := &countingUpstream{counts: map[string]int{}}
	mux := http.NewServeMux()
	handle := func(path, body string) {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			c.mu.Lock()
			c.counts[path]++
			if path == "/v1/query/bond" {
				c.lastID = r.URL.Query().Get("id")
			}
			c.mu.Unlock()
			_, _ = w.Write([]byte(body))
		})
	}
	handle("/v1/query/bonds", `{"bonds":[{"id":1,"creatorAddress":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","amount":250,"refundCap":250,"raiseCap":250,"coveragePercent":100,"termEndHeight":1000,"heartbeatInterval":100,"lastHeartbeatHeight":100}]}`)
	handle("/v1/query/bond", `{"bond":{"id":1},"deposits":[]}`)
	handle("/v1/query/height", `{"height":42}`)
	handle("/v1/query/account", `{"amount":12345}`)
	handle("/v1/query/tx-by-hash", `{"height":0,"committed":false}`)
	handle("/v1/query/failed-txs", `{"results":[]}`)
	handle("/v1/query/fee-pool", feePoolBody)
	handle("/v1/query/stake", stakeBody)
	handle("/v1/query/receipts", receiptsBody)
	handle("/v1/query/listings", listingsBody)
	handle("/v1/tx", `"abc123"`)
	c.Server = httptest.NewServer(mux)
	t.Cleanup(c.Close)
	return c
}

func (c *countingUpstream) count(path string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.counts[path]
}

func (c *countingUpstream) total() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, v := range c.counts {
		n += v
	}
	return n
}

func do(s *server, method, path, body, contentType string) *httptest.ResponseRecorder {
	var rdr *strings.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	} else {
		rdr = strings.NewReader("")
	}
	req := httptest.NewRequest(method, path, rdr)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	return rec
}

func validTx(typ string) string {
	return fmt.Sprintf(`{"type":%q,"msg":{"bondId":1,"amount":5},"signature":{"publicKey":%q,"signature":%q},"time":1,"createdHeight":1,"fee":10000,"memo":"","networkID":1,"chainID":1}`,
		typ, strings.Repeat("a", 64), strings.Repeat("b", 128))
}

func TestAbuseWrongMethods(t *testing.T) {
	up := newCountingUpstream(t)
	s := &server{pluginRPC: up.URL, nodeRPC: up.URL, client: &http.Client{Timeout: time.Second}}
	reads := []string{"/health", "/api/status", "/api/bonds", "/api/bonds/1", "/api/badge/1",
		"/api/badge/1.svg", "/api/alerts", "/api/account?address=" + strings.Repeat("a", 40),
		"/api/tx/status?hash=" + strings.Repeat("a", 64),
		"/api/fee-pool", "/api/stake?address=" + strings.Repeat("a", 40),
		"/api/receipts", "/api/listings"}
	for _, path := range reads {
		for _, method := range []string{"POST", "PUT", "DELETE", "PATCH"} {
			rec := do(s, method, path, `{}`, "application/json")
			if rec.Code != 405 || !strings.Contains(rec.Header().Get("Allow"), "GET") {
				t.Errorf("%s %s = %d allow=%q", method, path, rec.Code, rec.Header().Get("Allow"))
			}
		}
	}
	if up.total() != 0 {
		t.Fatalf("wrong-method requests reached upstream %d times", up.total())
	}
	for _, method := range []string{"GET", "PUT", "DELETE", "PATCH"} {
		rec := do(s, method, "/api/tx/submit", validTx("back"), "application/json")
		if rec.Code != 405 || rec.Header().Get("Allow") != "POST" {
			t.Errorf("%s /api/tx/submit = %d allow=%q", method, rec.Code, rec.Header().Get("Allow"))
		}
	}
	if up.count("/v1/tx") != 0 {
		t.Fatal("wrong-method tx reached upstream")
	}
	if rec := do(s, "HEAD", "/health", "", ""); rec.Code != 200 {
		t.Fatalf("HEAD /health = %d", rec.Code)
	}
}

func TestAbuseTxBadJSONAndShape(t *testing.T) {
	up := newCountingUpstream(t)
	s := &server{pluginRPC: up.URL, nodeRPC: up.URL, client: &http.Client{Timeout: time.Second}}
	pub, sig := strings.Repeat("a", 64), strings.Repeat("b", 128)
	bad := map[string]string{
		"empty": "", "space": "  ", "open brace": "{", "trailing garbage": validTx("back") + "x",
		"array": "[]", "string": `"back"`, "number": "42", "null": "null", "bool": "true",
		"bom":              "\ufeff" + validTx("back"),
		"unsigned":         `{"type":"back","msg":{"bondId":1}}`,
		"null signature":   `{"type":"back","msg":{"bondId":1},"signature":null}`,
		"string signature": `{"type":"back","msg":{"bondId":1},"signature":"bb"}`,
		"array signature":  `{"type":"back","msg":{"bondId":1},"signature":[]}`,
		"empty pubkey":     fmt.Sprintf(`{"type":"back","msg":{"bondId":1},"signature":{"publicKey":"","signature":%q}}`, sig),
		"short pubkey":     fmt.Sprintf(`{"type":"back","msg":{"bondId":1},"signature":{"publicKey":"aa","signature":%q}}`, sig),
		"long pubkey":      fmt.Sprintf(`{"type":"back","msg":{"bondId":1},"signature":{"publicKey":%q,"signature":%q}}`, pub+"a", sig),
		"nonhex pubkey":    fmt.Sprintf(`{"type":"back","msg":{"bondId":1},"signature":{"publicKey":%q,"signature":%q}}`, strings.Repeat("g", 64), sig),
		"numeric pubkey":   fmt.Sprintf(`{"type":"back","msg":{"bondId":1},"signature":{"publicKey":7,"signature":%q}}`, sig),
		"empty sig":        fmt.Sprintf(`{"type":"back","msg":{"bondId":1},"signature":{"publicKey":%q,"signature":""}}`, pub),
		"short sig":        fmt.Sprintf(`{"type":"back","msg":{"bondId":1},"signature":{"publicKey":%q,"signature":"bb"}}`, pub),
		"long sig":         fmt.Sprintf(`{"type":"back","msg":{"bondId":1},"signature":{"publicKey":%q,"signature":%q}}`, pub, sig+"b"),
		"nonhex sig":       fmt.Sprintf(`{"type":"back","msg":{"bondId":1},"signature":{"publicKey":%q,"signature":%q}}`, pub, strings.Repeat("z", 128)),
		"unknown type":     validTx("rug_pull"),
		"send type":        validTx("send"),
		"empty type":       validTx(""),
		"numeric type":     strings.Replace(validTx("back"), `"back"`, "7", 1),
		"missing msg":      fmt.Sprintf(`{"type":"back","signature":{"publicKey":%q,"signature":%q}}`, pub, sig),
		"null msg":         fmt.Sprintf(`{"type":"back","msg":null,"signature":{"publicKey":%q,"signature":%q}}`, pub, sig),
		"array msg":        fmt.Sprintf(`{"type":"back","msg":[],"signature":{"publicKey":%q,"signature":%q}}`, pub, sig),
		"string msg":       fmt.Sprintf(`{"type":"back","msg":"x","signature":{"publicKey":%q,"signature":%q}}`, pub, sig),
		"empty msg":        fmt.Sprintf(`{"type":"back","msg":{},"signature":{"publicKey":%q,"signature":%q}}`, pub, sig),
		"negative fee":     strings.Replace(validTx("back"), `"fee":10000`, `"fee":-1`, 1),
		"string fee":       strings.Replace(validTx("back"), `"fee":10000`, `"fee":"10000"`, 1),
		"float fee":        strings.Replace(validTx("back"), `"fee":10000`, `"fee":1.5`, 1),
		"string time":      strings.Replace(validTx("back"), `"time":1`, `"time":"1"`, 1),
		"negative height":  strings.Replace(validTx("back"), `"createdHeight":1`, `"createdHeight":-1`, 1),
		"numeric memo":     strings.Replace(validTx("back"), `"memo":""`, `"memo":7`, 1),
		"string network":   strings.Replace(validTx("back"), `"networkID":1`, `"networkID":"1"`, 1),
	}
	for name, body := range bad {
		rec := do(s, "POST", "/api/tx/submit", body, "application/json")
		if rec.Code != 400 {
			t.Errorf("%s: code %d body %s", name, rec.Code, rec.Body)
		}
	}
	if up.count("/v1/tx") != 0 {
		t.Fatalf("malformed tx reached upstream %d times", up.count("/v1/tx"))
	}
	// Wrong or missing content type is rejected before parsing.
	for _, ct := range []string{"", "text/plain", "application/x-www-form-urlencoded"} {
		if rec := do(s, "POST", "/api/tx/submit", validTx("back"), ct); rec.Code != 415 {
			t.Errorf("content-type %q = %d", ct, rec.Code)
		}
	}
	if rec := do(s, "POST", "/api/tx/submit", validTx("back"), "application/json; charset=utf-8"); rec.Code != 200 {
		t.Fatalf("json charset = %d %s", rec.Code, rec.Body)
	}
	// All fourteen wallet tx types pass shape validation.
	for _, typ := range []string{"register_creator", "post_bond", "back", "heartbeat", "settle", "claim_refund", "claim_bond_back",
		"klesmos_stake", "claim_fee_rewards", "begin_unstake", "claim_unstaked",
		"list_backing_receipt", "cancel_receipt_listing", "buy_backing_receipt"} {
		if rec := do(s, "POST", "/api/tx/submit", validTx(typ), "application/json"); rec.Code != 200 {
			t.Errorf("valid %s = %d %s", typ, rec.Code, rec.Body)
		}
	}
}

func TestAbuseTxOversized(t *testing.T) {
	up := newCountingUpstream(t)
	s := &server{pluginRPC: up.URL, nodeRPC: up.URL, client: &http.Client{Timeout: time.Second}}
	base := validTx("back")
	exact := base + strings.Repeat(" ", 65536-len(base))
	if rec := do(s, "POST", "/api/tx/submit", exact, "application/json"); rec.Code != 200 {
		t.Fatalf("exactly 65536 = %d %s", rec.Code, rec.Body)
	}
	for name, body := range map[string]string{
		"one over":     exact + " ",
		"padded valid": base + strings.Repeat(" ", 200000),
		"huge garbage": strings.Repeat("x", 200000),
		"huge msg":     strings.Replace(base, `"amount":5`, `"amount":5,"pad":"`+strings.Repeat("p", 100000)+`"`, 1),
	} {
		if rec := do(s, "POST", "/api/tx/submit", body, "application/json"); rec.Code != 413 {
			t.Errorf("%s = %d, want 413", name, rec.Code)
		}
	}
	if up.count("/v1/tx") != 1 {
		t.Fatalf("oversized tx reached upstream, count %d", up.count("/v1/tx"))
	}
}

func TestAbuseInvalidIDs(t *testing.T) {
	up := newCountingUpstream(t)
	s := &server{pluginRPC: up.URL, nodeRPC: up.URL, client: &http.Client{Timeout: time.Second}}
	for _, id := range []string{"0", "-1", "+1", "abc", "1.5", "1e3", "0x1", "1;drop",
		"1%26admin%3D1", "1%3Fx%3D1", "1%2F2", "%20", "99999999999999999999999999", "1%00"} {
		if rec := do(s, "GET", "/api/bonds/"+id, "", ""); rec.Code != 400 {
			t.Errorf("bond id %q = %d", id, rec.Code)
		}
	}
	if up.count("/v1/query/bond") != 0 {
		t.Fatal("invalid bond id reached upstream")
	}
	// Leading zeros are canonicalised before proxying.
	if rec := do(s, "GET", "/api/bonds/001", "", ""); rec.Code != 200 || up.lastID != "1" {
		t.Fatalf("bond 001 = %d upstream id %q", rec.Code, up.lastID)
	}
	for _, id := range []string{"", "0", "-1", "+1", "abc", "1.json", "1.svg.svg", ".svg",
		"1/", "1%2F2", "99999999999999999999999999", "1.5", "0.svg"} {
		if rec := do(s, "GET", "/api/badge/"+id, "", ""); rec.Code != 400 {
			t.Errorf("badge id %q = %d", id, rec.Code)
		}
	}
	for _, addr := range []string{"", strings.Repeat("a", 39), strings.Repeat("a", 41),
		strings.Repeat("g", 40), "0x" + strings.Repeat("a", 38), strings.Repeat("a", 39) + "%20"} {
		if rec := do(s, "GET", "/api/account?address="+addr, "", ""); rec.Code != 400 {
			t.Errorf("address %q = %d", addr, rec.Code)
		}
	}
	if up.count("/v1/query/account") != 0 {
		t.Fatal("invalid address reached upstream")
	}
	if rec := do(s, "GET", "/api/account?address="+strings.Repeat("A", 40), "", ""); rec.Code != 200 {
		t.Fatalf("uppercase hex address = %d", rec.Code)
	}
	for _, window := range []string{"-1", "abc", "1.5", "", "100001", "+5", "99999999999999999999999"} {
		if rec := do(s, "GET", "/api/alerts?window="+window, "", ""); rec.Code != 400 {
			t.Errorf("window %q = %d", window, rec.Code)
		}
	}
	for _, window := range []string{"0", "00", "20", "100000"} {
		if rec := do(s, "GET", "/api/alerts?window="+window, "", ""); rec.Code != 200 {
			t.Errorf("window %q = %d", window, rec.Code)
		}
	}
	for _, q := range []string{"", "?hash=", "?hash=" + strings.Repeat("a", 63),
		"?hash=" + strings.Repeat("a", 65), "?hash=" + strings.Repeat("g", 64),
		"?hash=" + strings.Repeat("a", 64) + "&sender=bad",
		"?hash=" + strings.Repeat("a", 64) + "&sender=" + strings.Repeat("g", 40)} {
		if rec := do(s, "GET", "/api/tx/status"+q, "", ""); rec.Code != 400 {
			t.Errorf("tx status %q = %d", q, rec.Code)
		}
	}
}

func TestAbuseAdminRoutes404(t *testing.T) {
	up := newCountingUpstream(t)
	s := &server{pluginRPC: up.URL, nodeRPC: up.URL, client: &http.Client{Timeout: time.Second}}
	paths := []string{"/", "/admin", "/admin/", "/api/admin", "/api/admin/keystore-get",
		"/v1/admin/keystore-get", "/v1/admin", "/api/keystore", "/keystore", "/.env",
		"/api/tx/../admin", "/api/bonds/../../admin", "/%2e%2e/admin", "/api/%2e%2e/admin",
		"/50003/v1/admin/keystore-get", "/api/admin%2fkeystore-get", "/API/ADMIN",
		"/api/bondsx", "/api/status/extra", "/healthz", "/api/tx", "/api/tx/submit/extra",
		"/api/badge", "/api/alerts/1", "/api/account/extra", "//admin", "/api//admin", "/api/bonds//1"}
	for _, path := range paths {
		for _, method := range []string{"GET", "POST"} {
			rec := do(s, method, path, `{"address":"x"}`, "application/json")
			if rec.Code != 404 {
				t.Errorf("%s %s = %d body %s", method, path, rec.Code, rec.Body)
			}
			var out map[string]any
			if json.Unmarshal(rec.Body.Bytes(), &out) != nil || out["error"] != "not found" {
				t.Errorf("%s %s non-JSON 404: %s", method, path, rec.Body)
			}
		}
	}
	if up.total() != 0 {
		t.Fatalf("admin/unknown routes reached upstream %d times", up.total())
	}
}

// stubUpstream serves fixed bodies per path; missing paths 404.
func stubUpstream(t *testing.T, bodies map[string]struct {
	code int
	body string
}) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, ok := bodies[r.URL.Path]
		if !ok {
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"error":"nope"}`))
			return
		}
		if b.code != 0 {
			w.WriteHeader(b.code)
		}
		_, _ = w.Write([]byte(b.body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

const oneBond = `{"bonds":[{"id":1,"creatorAddress":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","amount":250,"refundCap":250,"raiseCap":250,"coveragePercent":100,"termEndHeight":1000,"heartbeatInterval":100,"lastHeartbeatHeight":100}]}`

func TestAbuseOfflineCombinations(t *testing.T) {
	down := "http://127.0.0.1:1"
	client := &http.Client{Timeout: time.Second}
	plugin := stubUpstream(t, map[string]struct {
		code int
		body string
	}{"/v1/query/bonds": {200, oneBond}, "/v1/query/bond": {200, `{"bond":{"id":1},"deposits":[]}`}})
	node := stubUpstream(t, map[string]struct {
		code int
		body string
	}{"/v1/query/height": {200, `{"height":42}`}, "/v1/query/account": {200, `{"amount":7}`},
		"/v1/query/tx-by-hash": {200, `{"height":0,"committed":false}`}, "/v1/query/failed-txs": {200, `{"results":[]}`},
		"/v1/tx": {200, `"abc"`}})

	status := func(s *server) map[string]any {
		rec := do(s, "GET", "/api/status", "", "")
		if rec.Code != 200 {
			t.Fatalf("status code %d", rec.Code)
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	// Both down: every data route is an explicit 502, status invents nothing.
	s := &server{pluginRPC: down, nodeRPC: down, client: client}
	for _, path := range []string{"/api/bonds", "/api/bonds/1", "/api/badge/1", "/api/badge/1.svg",
		"/api/alerts", "/api/account?address=" + strings.Repeat("a", 40),
		"/api/tx/status?hash=" + strings.Repeat("a", 64),
		"/api/fee-pool", "/api/stake?address=" + strings.Repeat("a", 40),
		"/api/receipts", "/api/listings"} {
		if rec := do(s, "GET", path, "", ""); rec.Code != 502 {
			t.Errorf("both down GET %s = %d", path, rec.Code)
		}
	}
	if rec := do(s, "POST", "/api/tx/submit", validTx("back"), "application/json"); rec.Code != 502 {
		t.Errorf("both down tx submit = %d", rec.Code)
	}
	if st := status(s); st["nodeUp"] != false || st["pluginUp"] != false || st["height"] != nil {
		t.Errorf("both down status %+v", st)
	}

	// Node down, plugin up: bond reads still real, height-dependent routes 502.
	s = &server{pluginRPC: plugin.URL, nodeRPC: down, client: client}
	if st := status(s); st["nodeUp"] != false || st["pluginUp"] != true || st["height"] != nil {
		t.Errorf("node down status %+v", st)
	}
	if rec := do(s, "GET", "/api/bonds", "", ""); rec.Code != 200 {
		t.Errorf("node down bonds = %d", rec.Code)
	}
	if rec := do(s, "GET", "/api/badge/1", "", ""); rec.Code != 200 {
		t.Errorf("node down badge = %d", rec.Code)
	}
	for _, path := range []string{"/api/alerts", "/api/account?address=" + strings.Repeat("a", 40),
		"/api/tx/status?hash=" + strings.Repeat("a", 64)} {
		if rec := do(s, "GET", path, "", ""); rec.Code != 502 {
			t.Errorf("node down GET %s = %d", path, rec.Code)
		}
	}

	// Plugin down, node up.
	s = &server{pluginRPC: down, nodeRPC: node.URL, client: client}
	if st := status(s); st["nodeUp"] != true || st["pluginUp"] != false || st["height"] != float64(42) {
		t.Errorf("plugin down status %+v", st)
	}
	for _, path := range []string{"/api/bonds", "/api/bonds/1", "/api/badge/1", "/api/alerts",
		"/api/fee-pool", "/api/stake?address=" + strings.Repeat("a", 40),
		"/api/receipts", "/api/listings"} {
		if rec := do(s, "GET", path, "", ""); rec.Code != 502 {
			t.Errorf("plugin down GET %s = %d", path, rec.Code)
		}
	}
	if rec := do(s, "GET", "/api/account?address="+strings.Repeat("a", 40), "", ""); rec.Code != 200 {
		t.Errorf("plugin down account = %d", rec.Code)
	}
}

func TestAbuseMalformedUpstream(t *testing.T) {
	client := &http.Client{Timeout: time.Second}
	type resp = struct {
		code int
		body string
	}
	// Bonds payloads that must not be presented as chain data.
	for name, bonds := range map[string]resp{
		"html": {200, "<html>hello</html>"}, "empty": {200, ""}, "no bonds field": {200, `{}`},
		"null bonds": {200, `{"bonds":null}`}, "string bonds": {200, `{"bonds":"x"}`},
		"truncated": {200, `{"bonds":[`}, "array top": {200, `[]`},
		"oversized":        {200, `{"bonds":[]}` + strings.Repeat(" ", (1<<20)+1)},
		"trailing garbage": {200, `{"bonds":[]}x`},
	} {
		up := stubUpstream(t, map[string]resp{
			"/v1/query/bonds": bonds, "/v1/query/height": {200, `{"height":42}`}})
		s := &server{pluginRPC: up.URL, nodeRPC: up.URL, client: client}
		if rec := do(s, "GET", "/api/bonds", "", ""); rec.Code != 502 {
			t.Errorf("bonds %s: /api/bonds = %d", name, rec.Code)
		}
		if rec := do(s, "GET", "/api/badge/1", "", ""); rec.Code != 502 {
			t.Errorf("bonds %s: badge = %d", name, rec.Code)
		}
		if rec := do(s, "GET", "/api/alerts", "", ""); rec.Code != 502 {
			t.Errorf("bonds %s: alerts = %d", name, rec.Code)
		}
		rec := do(s, "GET", "/api/status", "", "")
		var st map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &st)
		if st["pluginUp"] != false {
			t.Errorf("bonds %s: pluginUp = %v", name, st["pluginUp"])
		}
	}
	// Upstream 500 with a valid-looking body: proxy passes the failure
	// status through, derived routes refuse to use the body.
	up := stubUpstream(t, map[string]resp{
		"/v1/query/bonds": {500, oneBond}, "/v1/query/height": {200, `{"height":42}`}})
	s := &server{pluginRPC: up.URL, nodeRPC: up.URL, client: client}
	if rec := do(s, "GET", "/api/bonds", "", ""); rec.Code != 500 {
		t.Errorf("upstream 500 bonds = %d", rec.Code)
	}
	if rec := do(s, "GET", "/api/badge/1", "", ""); rec.Code != 502 {
		t.Errorf("upstream 500 badge = %d", rec.Code)
	}
	// Bond detail wrong shape.
	up = stubUpstream(t, map[string]resp{"/v1/query/bond": {200, `{"bond":null,"deposits":[]}`}})
	s = &server{pluginRPC: up.URL, nodeRPC: up.URL, client: client}
	if rec := do(s, "GET", "/api/bonds/1", "", ""); rec.Code != 502 {
		t.Errorf("null bond detail = %d", rec.Code)
	}
	// Height payloads that must read as node down, never height 0/invented.
	for name, height := range map[string]resp{
		"html": {200, "<html/>"}, "empty": {200, ""}, "no height": {200, `{}`},
		"string height": {200, `{"height":"42"}`}, "500 with height": {500, `{"height":42}`},
		"negative height": {200, `{"height":-1}`}, "trailing garbage": {200, `{"height":42}x`},
	} {
		up := stubUpstream(t, map[string]resp{
			"/v1/query/bonds": {200, oneBond}, "/v1/query/height": height})
		s := &server{pluginRPC: up.URL, nodeRPC: up.URL, client: client}
		rec := do(s, "GET", "/api/status", "", "")
		var st map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &st)
		if st["nodeUp"] != false || st["height"] != nil {
			t.Errorf("height %s: status %+v", name, st)
		}
		if rec := do(s, "GET", "/api/alerts", "", ""); rec.Code != 502 {
			t.Errorf("height %s: alerts = %d", name, rec.Code)
		}
	}
	// Tx status: broken upstream is 502, never a fake "pending".
	hash := strings.Repeat("a", 64)
	for name, byHash := range map[string]resp{
		"html": {200, "<html/>"}, "empty": {200, ""}, "500": {500, `{"height":9,"committed":true}`},
		"string height": {200, `{"height":"9","committed":true}`},
	} {
		up := stubUpstream(t, map[string]resp{"/v1/query/tx-by-hash": byHash})
		s := &server{pluginRPC: up.URL, nodeRPC: up.URL, client: client}
		if rec := do(s, "GET", "/api/tx/status?hash="+hash, "", ""); rec.Code != 502 {
			t.Errorf("tx-by-hash %s = %d body %s", name, rec.Code, rec.Body)
		}
	}
	// Failed-txs broken while pending: unknown state, not pending.
	up = stubUpstream(t, map[string]resp{
		"/v1/query/tx-by-hash": {200, `{"height":0,"committed":false}`},
		"/v1/query/failed-txs": {500, `{"results":[]}`}})
	s = &server{pluginRPC: up.URL, nodeRPC: up.URL, client: client}
	if rec := do(s, "GET", "/api/tx/status?hash="+hash+"&sender="+strings.Repeat("a", 40), "", ""); rec.Code != 502 {
		t.Errorf("failed-txs 500 = %d body %s", rec.Code, rec.Body)
	}
	// Failed match still reports failed with the chain error.
	up = stubUpstream(t, map[string]resp{
		"/v1/query/tx-by-hash": {200, `{"height":0,"committed":false}`},
		"/v1/query/failed-txs": {200, `{"results":[{"txHash":"` + hash + `","error":{"msg":"cap exceeded"}}]}`}})
	s = &server{pluginRPC: up.URL, nodeRPC: up.URL, client: client}
	rec := do(s, "GET", "/api/tx/status?hash="+hash+"&sender="+strings.Repeat("a", 40), "", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"failed"`) || !strings.Contains(rec.Body.String(), "cap exceeded") {
		t.Errorf("failed tx = %d %s", rec.Code, rec.Body)
	}
	// Tx submit upstream answering nonsense JSON is a bad gateway.
	for name, txResp := range map[string]resp{
		"number": {200, `42`}, "array": {200, `[]`}, "empty string": {200, `""`}, "html": {200, `<html/>`},
	} {
		up := stubUpstream(t, map[string]resp{"/v1/tx": txResp})
		s := &server{pluginRPC: up.URL, nodeRPC: up.URL, client: client}
		if rec := do(s, "POST", "/api/tx/submit", validTx("back"), "application/json"); rec.Code != 502 {
			t.Errorf("tx upstream %s = %d", name, rec.Code)
		}
	}
}

func TestAbuseSlowUpstream(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		_, _ = w.Write([]byte(`{"bonds":[]}`))
	}))
	t.Cleanup(slow.Close)
	s := &server{pluginRPC: slow.URL, nodeRPC: slow.URL, client: &http.Client{Timeout: 50 * time.Millisecond}}
	if rec := do(s, "GET", "/api/bonds", "", ""); rec.Code != 502 {
		t.Fatalf("slow bonds = %d", rec.Code)
	}
	rec := do(s, "GET", "/api/status", "", "")
	var st map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &st)
	if st["nodeUp"] != false || st["pluginUp"] != false || st["height"] != nil {
		t.Fatalf("slow status %+v", st)
	}
}

func TestAbuseBadgeMalformedCreatorAndOverflow(t *testing.T) {
	client := &http.Client{Timeout: time.Second}
	type resp = struct {
		code int
		body string
	}
	// Short/empty/hostile creator strings must not panic the SVG badge.
	for _, creator := range []string{"", "ab", "<script>alert(1)</script>", strings.Repeat("a", 40)} {
		bonds := fmt.Sprintf(`{"bonds":[{"id":1,"creatorAddress":%q,"amount":1,"coveragePercent":100,"termEndHeight":10,"heartbeatInterval":5,"lastHeartbeatHeight":1}]}`, creator)
		up := stubUpstream(t, map[string]resp{"/v1/query/bonds": {200, bonds}})
		s := &server{pluginRPC: up.URL, nodeRPC: up.URL, client: client}
		rec := do(s, "GET", "/api/badge/1.svg", "", "")
		if rec.Code != 200 {
			t.Fatalf("creator %q badge = %d", creator, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "<script>") {
			t.Fatalf("creator %q unescaped in svg: %s", creator, rec.Body)
		}
	}
	// Deadline arithmetic saturates instead of wrapping to a small height.
	max := "18446744073709551615"
	bonds := fmt.Sprintf(`{"bonds":[{"id":1,"creatorAddress":%q,"amount":1,"coveragePercent":100,"termEndHeight":%s,"heartbeatInterval":100,"lastHeartbeatHeight":%s}]}`,
		strings.Repeat("a", 40), max, max)
	up := stubUpstream(t, map[string]resp{
		"/v1/query/bonds": {200, bonds}, "/v1/query/height": {200, `{"height":190}`}})
	s := &server{pluginRPC: up.URL, nodeRPC: up.URL, client: client}
	rec := do(s, "GET", "/api/badge/1", "", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"deadlineHeight":`+max) {
		t.Fatalf("overflow badge = %d %s", rec.Code, rec.Body)
	}
	rec = do(s, "GET", "/api/alerts?window=20", "", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"alerts":[]`) {
		t.Fatalf("overflow alerts = %d %s", rec.Code, rec.Body)
	}
}
