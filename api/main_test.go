package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func fakeUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/query/bonds", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"bonds":[]}`))
	})
	mux.HandleFunc("/v1/query/bond", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("id") != "1" {
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"error":"bond not found"}`))
			return
		}
		_, _ = w.Write([]byte(`{"bond":{"id":1},"deposits":[]}`))
	})
	mux.HandleFunc("/v1/query/height", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"height":42}`))
	})
	return httptest.NewServer(mux)
}

func TestHealthVersion(t *testing.T) {
	s := &server{client: &http.Client{Timeout: time.Second}}
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, httptest.NewRequest("GET", "/health", nil))
	if rec.Code != 200 {
		t.Fatal(rec.Code)
	}
}

func TestStatusRealHeightAndEmptyBonds(t *testing.T) {
	up := fakeUpstream(t)
	defer up.Close()
	s := &server{pluginRPC: up.URL, nodeRPC: up.URL, client: &http.Client{Timeout: time.Second}}
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, httptest.NewRequest("GET", "/api/status", nil))
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["height"] != float64(42) || out["nodeUp"] != true || out["pluginUp"] != true {
		t.Fatalf("status %+v", out)
	}
	rec = httptest.NewRecorder()
	s.routes().ServeHTTP(rec, httptest.NewRequest("GET", "/api/bonds", nil))
	if rec.Body.String() != "{\"bonds\":[]}" {
		t.Fatalf("empty bonds not honest: %s", rec.Body.String())
	}
}

func TestOfflineIsExplicitNotFake(t *testing.T) {
	s := &server{pluginRPC: "http://127.0.0.1:1", nodeRPC: "http://127.0.0.1:1", client: &http.Client{Timeout: time.Second}}
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, httptest.NewRequest("GET", "/api/bonds", nil))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("offline code %d body %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	s.routes().ServeHTTP(rec, httptest.NewRequest("GET", "/api/status", nil))
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["nodeUp"] != false || out["height"] != nil {
		t.Fatalf("offline status invented height: %+v", out)
	}
}

func TestBondProxyAndBadID(t *testing.T) {
	up := fakeUpstream(t)
	defer up.Close()
	s := &server{pluginRPC: up.URL, nodeRPC: up.URL, client: &http.Client{Timeout: time.Second}}
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, httptest.NewRequest("GET", "/api/bonds/1", nil))
	if rec.Code != 200 {
		t.Fatal(rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	s.routes().ServeHTTP(rec, httptest.NewRequest("GET", "/api/bonds/", nil))
	if rec.Code != 400 {
		t.Fatal(rec.Code)
	}
}

func TestTxProxyStatusAccount(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/tx", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`"abc123"`)) })
	mux.HandleFunc("/v1/query/tx-by-hash", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"height":77,"committed":true}`))
	})
	mux.HandleFunc("/v1/query/account", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"amount":12345}`))
	})
	up := httptest.NewServer(mux)
	defer up.Close()
	s := &server{pluginRPC: up.URL, nodeRPC: up.URL, client: &http.Client{Timeout: time.Second}}
	// unsigned rejected before proxy
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/tx/submit", strings.NewReader(`{"type":"back"}`))
	req.Header.Set("Content-Type", "application/json")
	s.routes().ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Fatalf("unsigned accepted %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest("POST", "/api/tx/submit",
		strings.NewReader(`{"type":"back","msg":{"bondId":1,"amount":5},"signature":{"publicKey":"`+strings.Repeat("a", 64)+`","signature":"`+strings.Repeat("b", 128)+`"}}`))
	req.Header.Set("Content-Type", "application/json")
	s.routes().ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "abc123") {
		t.Fatalf("submit %d %s", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	s.routes().ServeHTTP(rec, httptest.NewRequest("GET", "/api/tx/status?hash="+strings.Repeat("a", 64), nil))
	if !strings.Contains(rec.Body.String(), `"confirmed"`) || !strings.Contains(rec.Body.String(), "77") {
		t.Fatalf("status %s", rec.Body)
	}
	rec = httptest.NewRecorder()
	s.routes().ServeHTTP(rec, httptest.NewRequest("GET", "/api/account?address="+strings.Repeat("a", 40), nil))
	if !strings.Contains(rec.Body.String(), "12345") {
		t.Fatalf("account %s", rec.Body)
	}
	rec = httptest.NewRecorder()
	s.routes().ServeHTTP(rec, httptest.NewRequest("GET", "/api/account?address=bad", nil))
	if rec.Code != 400 {
		t.Fatalf("bad address %d", rec.Code)
	}
}

func TestBadgeAndAlerts(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/query/bonds", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"bonds":[{"id":1,"creatorAddress":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","amount":250,"refundCap":250,"raiseCap":250,"totalCovered":250,"coveragePercent":100,"termEndHeight":1000,"heartbeatInterval":100,"lastHeartbeatHeight":100,"settled":false,"missed":false},{"id":2,"creatorAddress":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","amount":100,"refundCap":100,"raiseCap":100,"coveragePercent":100,"termEndHeight":1000,"heartbeatInterval":10,"lastHeartbeatHeight":100,"settled":true,"missed":true}]}`))
	})
	mux.HandleFunc("/v1/query/height", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"height":190}`)) })
	up := httptest.NewServer(mux)
	defer up.Close()
	s := &server{pluginRPC: up.URL, nodeRPC: up.URL, client: &http.Client{Timeout: time.Second}}
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, httptest.NewRequest("GET", "/api/badge/1.svg", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "coverage 100%") || !strings.Contains(rec.Header().Get("Content-Type"), "svg") {
		t.Fatalf("badge %d %s", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	s.routes().ServeHTTP(rec, httptest.NewRequest("GET", "/api/badge/1", nil))
	if !strings.Contains(rec.Body.String(), `"coveragePercent":100`) {
		t.Fatalf("badge json %s", rec.Body)
	}
	rec = httptest.NewRecorder()
	s.routes().ServeHTTP(rec, httptest.NewRequest("GET", "/api/alerts?window=20", nil))
	// bond1 deadline 200 within window at h190; bond2 claim-open
	if !strings.Contains(rec.Body.String(), "deadline-approaching") || !strings.Contains(rec.Body.String(), "claim-open") {
		t.Fatalf("alerts %s", rec.Body)
	}
	rec = httptest.NewRecorder()
	s.routes().ServeHTTP(rec, httptest.NewRequest("GET", "/api/badge/99.svg", nil))
	if rec.Code != 404 {
		t.Fatalf("missing badge %d", rec.Code)
	}
}

// Admin/keystore must never be reachable through the public API.
func TestAdminNeverProxied(t *testing.T) {
	s := &server{pluginRPC: "http://127.0.0.1:1", nodeRPC: "http://127.0.0.1:1", client: &http.Client{Timeout: time.Second}}
	for _, path := range []string{"/v1/admin/keystore-get", "/api/admin/keystore-get", "/api/tx/submit/../admin", "/50003/v1/admin/keystore-get"} {
		rec := httptest.NewRecorder()
		s.routes().ServeHTTP(rec, httptest.NewRequest("POST", path, strings.NewReader(`{"address":"x"}`)))
		if rec.Code == 200 {
			t.Fatalf("admin path %s returned 200: %s", path, rec.Body)
		}
	}
	// unsigned tx rejected before proxying
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/tx/submit", strings.NewReader(`{"type":"back","msg":{}}`))
	req.Header.Set("Content-Type", "application/json")
	s.routes().ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Fatalf("unsigned tx code %d", rec.Code)
	}
}

func TestTxStatusNotFoundIsPendingOrFailed(t *testing.T) {
	hash := strings.Repeat("a", 64)
	sender := strings.Repeat("b", 40)
	for _, tc := range []struct {
		name       string
		failedBody string
		wantState  string
	}{
		{"pending", `{"results":[]}`, "pending"},
		{"failed", `{"results":[{"txHash":"` + hash + `","error":{"msg":"cap exceeded"}}]}`, "failed"},
	} {
		mux := http.NewServeMux()
		mux.HandleFunc("/v1/query/tx-by-hash", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"error":"transaction not found"}`))
		})
		mux.HandleFunc("/v1/query/failed-txs", func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(tc.failedBody))
		})
		up := httptest.NewServer(mux)
		s := &server{pluginRPC: up.URL, nodeRPC: up.URL, client: &http.Client{Timeout: time.Second}}
		rec := httptest.NewRecorder()
		s.routes().ServeHTTP(rec, httptest.NewRequest("GET", "/api/tx/status?hash="+hash+"&sender="+sender, nil))
		up.Close()
		var out map[string]any
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil || out["state"] != tc.wantState {
			t.Fatalf("%s: code %d body %s", tc.name, rec.Code, rec.Body.String())
		}
	}
}
