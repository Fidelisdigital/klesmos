package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func explorerStub(t *testing.T) *server {
	t.Helper()
	hash := strings.Repeat("a", 64)
	addr := strings.Repeat("b", 40)
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/query/height", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"height":12}`)) })
	mux.HandleFunc("/v1/query/blocks", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"results":[{"blockHeader":{"height":12,"hash":"` + hash + `","time":123,"lastBlockHash":"x","proposerAddress":"` + addr + `"},"events":[],"meta":{"size":10}}],"totalCount":12}`))
	})
	txJSON := `{"txHash":"` + hash + `","height":12,"sender":"` + addr + `","committed":true,"tx":{"messageType":"klesmos_stake","fee":10000,"msg":{"stakerAddress":"` + addr + `","amount":50000}}}`
	mux.HandleFunc("/v1/query/txs-by-height", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"results":[` + txJSON + `]}`))
	})
	mux.HandleFunc("/v1/query/txs-by-sender", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"results":[` + txJSON + `]}`))
	})
	mux.HandleFunc("/v1/query/failed-txs", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"results":[]}`)) })
	mux.HandleFunc("/v1/query/tx-by-hash", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(txJSON)) })
	mux.HandleFunc("/v1/query/account", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"address":"` + addr + `","amount":123}`))
	})
	mux.HandleFunc("/v1/query/supply", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"total":1000,"staked":900}`)) })
	mux.HandleFunc("/v1/query/pending", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"totalCount":2}`)) })
	mux.HandleFunc("/v1/query/validators", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"totalCount":1}`)) })
	mux.HandleFunc("/v1/query/bonds", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"bonds":[]}`)) })
	mux.HandleFunc("/v1/query/bond", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"bond":{"id":1},"deposits":[]}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &server{pluginRPC: srv.URL, nodeRPC: srv.URL, client: srv.Client()}
}

func TestExplorerEndpointsRealShapes(t *testing.T) {
	s := explorerStub(t)
	h := s.routes()
	addr := strings.Repeat("b", 40)
	hash := strings.Repeat("a", 64)
	for path, want := range map[string]string{
		"/api/explorer/status":              `"height":12`,
		"/api/explorer/blocks?limit=5":      `"height":12`,
		"/api/explorer/txs?limit=5":         `"type":"klesmos_stake"`,
		"/api/explorer/txs?address=" + addr: `"amount":50000`,
		"/api/explorer/tx?hash=" + hash:     `"status":"confirmed"`,
		"/api/explorer/search?q=" + addr:    `"kind":"address"`,
		"/api/explorer/search?q=1":          `"kind":"bondOrHeight"`,
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("%s code %d body %s", path, rec.Code, rec.Body)
		}
	}
	// limit cap + bad inputs + admin never exposed
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/explorer/txs?limit=9999", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"limit":50`) {
		t.Fatalf("limit cap %d %s", rec.Code, rec.Body)
	}
	for _, path := range []string{"/api/explorer/tx?hash=xyz", "/api/explorer/search?q=hello", "/api/explorer/blocks?limit=0", "/api/admin/keystore-get"} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code == 200 {
			t.Fatalf("%s should not be 200", path)
		}
	}
}

func TestExplorerOfflineHonest(t *testing.T) {
	s := &server{pluginRPC: "http://127.0.0.1:1", nodeRPC: "http://127.0.0.1:1", client: http.DefaultClient}
	h := s.routes()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/explorer/blocks", nil))
	if rec.Code != 502 {
		t.Fatalf("offline blocks code %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/explorer/status", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"nodeUp":false`) || !strings.Contains(rec.Body.String(), `"height":null`) {
		t.Fatalf("offline status %d %s", rec.Code, rec.Body)
	}
}
