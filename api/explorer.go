package main

// Explorer indexer endpoints: real node RPC (50002) + plugin reads (50010)
// only. No fake data: upstream down => 502, empty => empty lists.
// Admin/keystore RPC is never called or proxied here.

import (
	"bytes"
	"encoding/json"
	"net/http"
	"sort"
	"strconv"
	"strings"
)

func (s *server) nodePost(path string, body any) (int, []byte, bool) {
	b, _ := json.Marshal(body)
	resp, err := s.client.Post(s.nodeRPC+path, "application/json", bytes.NewReader(b))
	if err != nil {
		return 0, nil, false
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(resp.Body); err != nil || buf.Len() > 4<<20 {
		return resp.StatusCode, nil, false
	}
	return resp.StatusCode, buf.Bytes(), json.Valid(buf.Bytes())
}

func pageLimit(r *http.Request) (int, int, bool) {
	page, limit := 1, 20
	if v := r.URL.Query().Get("page"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 1000 {
			return 0, 0, false
		}
		page = n
	}
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return 0, 0, false
		}
		limit = n
		if limit > 50 {
			limit = 50 // pagination/limit safe cap
		}
	}
	return page, limit, true
}

type txView struct {
	Hash      string          `json:"hash"`
	Type      string          `json:"type"`
	Height    uint64          `json:"height"`
	Sender    string          `json:"sender"`
	Recipient string          `json:"recipient,omitempty"`
	Amount    *uint64         `json:"amount,omitempty"`
	Fee       uint64          `json:"fee"`
	Status    string          `json:"status"`
	Error     string          `json:"error,omitempty"`
	Msg       json.RawMessage `json:"msg,omitempty"`
}

func getStr(m map[string]json.RawMessage, keys ...string) string {
	for _, k := range keys {
		if raw, ok := m[k]; ok {
			var v string
			if json.Unmarshal(raw, &v) == nil && v != "" {
				return v
			}
		}
	}
	return ""
}
func getUint(m map[string]json.RawMessage, keys ...string) (uint64, bool) {
	for _, k := range keys {
		if raw, ok := m[k]; ok {
			var v uint64
			if json.Unmarshal(raw, &v) == nil {
				return v, true
			}
		}
	}
	return 0, false
}

func parseTx(raw json.RawMessage, fallbackHeight uint64, fallbackStatus string) (txView, bool) {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return txView{}, false
	}
	// tx may be nested under "tx" / "transaction"
	inner := m
	for _, k := range []string{"tx", "transaction"} {
		if v, ok := m[k]; ok {
			var sub map[string]json.RawMessage
			if json.Unmarshal(v, &sub) == nil && len(sub) > 0 {
				inner = sub
			}
		}
	}
	hash := getStr(m, "txHash", "hash", "TxHash")
	if hash == "" {
		hash = getStr(inner, "txHash", "hash")
	}
	typ := getStr(inner, "messageType", "type", "message_type")
	if typ == "" {
		typ = getStr(m, "messageType", "type")
	}
	height, _ := getUint(m, "height")
	if height == 0 {
		height = fallbackHeight
	}
	fee, _ := getUint(inner, "fee")
	sender := getStr(m, "sender", "senderAddress", "fromAddress")
	recipient := getStr(m, "recipient", "recipientAddress", "toAddress")
	var msgRaw json.RawMessage
	var msg map[string]json.RawMessage
	if v, ok := inner["msg"]; ok {
		msgRaw = v
		_ = json.Unmarshal(v, &msg)
	}
	if msg != nil {
		if sender == "" {
			sender = getStr(msg, "creatorAddress", "backerAddress", "callerAddress", "stakerAddress",
				"holderAddress", "buyerAddress", "fromAddress", "address")
		}
		if recipient == "" {
			recipient = getStr(msg, "toAddress")
		}
	}
	var amount *uint64
	if msg != nil {
		if v, ok := getUint(msg, "amount", "price"); ok {
			amount = &v
		}
	}
	status := fallbackStatus
	if rawC, ok := m["committed"]; ok {
		var c bool
		if json.Unmarshal(rawC, &c) == nil {
			if c {
				status = "confirmed"
			} else if status == "" {
				status = "pending"
			}
		}
	}
	errMsg := ""
	if v, ok := m["error"]; ok {
		var em map[string]json.RawMessage
		if json.Unmarshal(v, &em) == nil {
			errMsg = getStr(em, "msg", "message")
		} else {
			_ = json.Unmarshal(v, &errMsg)
		}
		if errMsg != "" {
			status = "failed"
		}
	}
	if status == "" {
		status = "confirmed"
	}
	return txView{Hash: strings.ToLower(hash), Type: typ, Height: height, Sender: strings.ToLower(sender),
		Recipient: strings.ToLower(recipient), Amount: amount, Fee: fee, Status: status, Error: errMsg, Msg: msgRaw}, hash != "" || typ != ""
}

func parseTxPage(body []byte, fallbackHeight uint64, status string) []txView {
	var page struct {
		Results []json.RawMessage `json:"results"`
	}
	out := []txView{}
	if json.Unmarshal(body, &page) != nil {
		return out
	}
	for _, raw := range page.Results {
		if tx, ok := parseTx(raw, fallbackHeight, status); ok {
			out = append(out, tx)
		}
	}
	return out
}

func (s *server) explorerStatus(w http.ResponseWriter, r *http.Request) {
	h, nodeUp := s.height()
	var height any
	if nodeUp {
		height = h
	}
	out := map[string]any{"version": Version, "nodeUp": nodeUp, "pluginUp": s.pluginUp(),
		"height": height, "unit": "CNPY",
		"terminalNote": "Local/testnet chain status from real node RPC. Terminal/mainnet denomination not proven yet."}
	if nodeUp {
		if code, body, ok := s.nodePost("/v1/query/supply", map[string]any{}); ok && code == 200 {
			var supply json.RawMessage = body
			out["supply"] = supply
		}
		if code, body, ok := s.nodePost("/v1/query/pending", map[string]any{"perPage": 1}); ok && code == 200 {
			var p struct {
				TotalCount uint64 `json:"totalCount"`
				Count      uint64 `json:"count"`
			}
			if json.Unmarshal(body, &p) == nil {
				out["pendingCount"] = p.TotalCount
			}
		}
		if code, body, ok := s.nodePost("/v1/query/validators", map[string]any{"perPage": 10}); ok && code == 200 {
			var v struct {
				TotalCount uint64 `json:"totalCount"`
			}
			if json.Unmarshal(body, &v) == nil {
				out["validatorCount"] = v.TotalCount
			}
		}
	}
	writeJSON(w, 200, out)
}

func (s *server) explorerBlocks(w http.ResponseWriter, r *http.Request) {
	page, limit, ok := pageLimit(r)
	if !ok {
		writeJSON(w, 400, map[string]string{"error": "invalid page/limit"})
		return
	}
	code, body, valid := s.nodePost("/v1/query/blocks", map[string]any{"pageNumber": page, "perPage": limit})
	if !valid || code != 200 {
		writeJSON(w, 502, map[string]string{"error": "node rpc offline or malformed"})
		return
	}
	var resp struct {
		Results []struct {
			BlockHeader struct {
				Height          uint64 `json:"height"`
				Hash            string `json:"hash"`
				Time            uint64 `json:"time"`
				LastBlockHash   string `json:"lastBlockHash"`
				ProposerAddress string `json:"proposerAddress"`
			} `json:"blockHeader"`
			Events []json.RawMessage `json:"events"`
			Meta   struct {
				Size uint64 `json:"size"`
			} `json:"meta"`
		} `json:"results"`
		TotalCount uint64 `json:"totalCount"`
	}
	if json.Unmarshal(body, &resp) != nil {
		writeJSON(w, 502, map[string]string{"error": "node malformed"})
		return
	}
	blocks := []map[string]any{}
	for _, b := range resp.Results {
		blocks = append(blocks, map[string]any{
			"height": b.BlockHeader.Height, "hash": b.BlockHeader.Hash, "time": b.BlockHeader.Time,
			"lastBlockHash": b.BlockHeader.LastBlockHash, "proposerAddress": b.BlockHeader.ProposerAddress,
			"eventCount": len(b.Events), "size": b.Meta.Size,
		})
	}
	writeJSON(w, 200, map[string]any{"blocks": blocks, "page": page, "limit": limit, "totalCount": resp.TotalCount})
}

func (s *server) explorerTxs(w http.ResponseWriter, r *http.Request) {
	page, limit, ok := pageLimit(r)
	if !ok {
		writeJSON(w, 400, map[string]string{"error": "invalid page/limit"})
		return
	}
	addr := strings.ToLower(r.URL.Query().Get("address"))
	heightQ := r.URL.Query().Get("height")
	txs := []txView{}
	if addr != "" {
		if !isHex(addr, 40) {
			writeJSON(w, 400, map[string]string{"error": "40-hex address required"})
			return
		}
		code, body, valid := s.nodePost("/v1/query/txs-by-sender", map[string]any{"address": addr, "pageNumber": page, "perPage": limit})
		if !valid || code != 200 {
			writeJSON(w, 502, map[string]string{"error": "node rpc offline or malformed"})
			return
		}
		txs = parseTxPage(body, 0, "confirmed")
		// failed txs for this sender, merged honestly labelled
		if code2, body2, valid2 := s.nodePost("/v1/query/failed-txs", map[string]any{"address": addr, "perPage": limit}); valid2 && code2 == 200 {
			txs = append(txs, parseTxPage(body2, 0, "failed")...)
		}
	} else if heightQ != "" {
		h, err := strconv.ParseUint(heightQ, 10, 64)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": "height required"})
			return
		}
		code, body, valid := s.nodePost("/v1/query/txs-by-height", map[string]any{"height": h, "pageNumber": page, "perPage": limit})
		if !valid || code != 200 {
			writeJSON(w, 502, map[string]string{"error": "node rpc offline or malformed"})
			return
		}
		txs = parseTxPage(body, h, "confirmed")
	} else {
		h, nodeUp := s.height()
		if !nodeUp {
			writeJSON(w, 502, map[string]string{"error": "node rpc offline"})
			return
		}
		// scan recent heights descending, bounded
		skip := (page - 1) * limit
		scanned := 0
		for height := h; height >= 1 && len(txs) < skip+limit && scanned < 200; height-- {
			scanned++
			code, body, valid := s.nodePost("/v1/query/txs-by-height", map[string]any{"height": height, "perPage": 50})
			if !valid || code != 200 {
				continue
			}
			txs = append(txs, parseTxPage(body, height, "confirmed")...)
			if height == 1 {
				break
			}
		}
		sort.SliceStable(txs, func(i, j int) bool { return txs[i].Height > txs[j].Height })
		if skip >= len(txs) {
			txs = []txView{}
		} else {
			txs = txs[skip:]
			if len(txs) > limit {
				txs = txs[:limit]
			}
		}
	}
	if txs == nil {
		txs = []txView{}
	}
	writeJSON(w, 200, map[string]any{"txs": txs, "page": page, "limit": limit,
		"unit": "CNPY"})
}

func (s *server) explorerTx(w http.ResponseWriter, r *http.Request) {
	hash := strings.ToLower(r.URL.Query().Get("hash"))
	if !isHex(hash, 64) {
		writeJSON(w, 400, map[string]string{"error": "64-hex hash required"})
		return
	}
	code, body, valid := s.nodePost("/v1/query/tx-by-hash", map[string]any{"hash": hash})
	if valid && code == 404 {
		writeJSON(w, 404, map[string]string{"error": "transaction not found on chain"})
		return
	}
	if !valid || code != 200 {
		writeJSON(w, 502, map[string]string{"error": "node rpc offline or malformed"})
		return
	}
	tx, ok := parseTx(body, 0, "")
	if !ok {
		writeJSON(w, 502, map[string]string{"error": "node malformed"})
		return
	}
	if tx.Hash == "" {
		tx.Hash = hash
	}
	writeJSON(w, 200, map[string]any{"tx": tx, "unit": "CNPY"})
}

func (s *server) explorerSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(strings.ToLower(r.URL.Query().Get("q")))
	if q == "" || len(q) > 128 {
		writeJSON(w, 400, map[string]string{"error": "search query required"})
		return
	}
	switch {
	case isHex(q, 64):
		r2 := r.Clone(r.Context())
		u := *r.URL
		qq := u.Query()
		qq.Set("hash", q)
		u.RawQuery = qq.Encode()
		r2.URL = &u
		s.explorerTx(w, r2)
	case isHex(q, 40):
		code, body, valid := s.nodePost("/v1/query/account", map[string]any{"address": q})
		if !valid || code != 200 {
			writeJSON(w, 502, map[string]string{"error": "node rpc offline or malformed"})
			return
		}
		var acct json.RawMessage = body
		txs := []txView{}
		if code2, body2, valid2 := s.nodePost("/v1/query/txs-by-sender", map[string]any{"address": q, "perPage": 20}); valid2 && code2 == 200 {
			txs = parseTxPage(body2, 0, "confirmed")
		}
		writeJSON(w, 200, map[string]any{"kind": "address", "address": q, "account": acct, "txs": txs,
			"unit": "CNPY"})
	default:
		if id, ok := parseID(q); ok {
			// numeric: bond id via plugin, plus block at that height
			out := map[string]any{"kind": "bondOrHeight", "id": id}
			resp, err := s.client.Get(s.pluginRPC + "/v1/query/bond?id=" + strconv.FormatUint(id, 10))
			if err == nil {
				defer resp.Body.Close()
				var buf bytes.Buffer
				_, _ = buf.ReadFrom(resp.Body)
				if resp.StatusCode == 200 && json.Valid(buf.Bytes()) {
					var bond json.RawMessage = buf.Bytes()
					out["bond"] = bond
				} else {
					out["bond"] = nil
				}
			} else {
				out["bond"] = nil
			}
			if code, body, valid := s.nodePost("/v1/query/txs-by-height", map[string]any{"height": id, "perPage": 20}); valid && code == 200 {
				out["txsAtHeight"] = parseTxPage(body, id, "confirmed")
			} else {
				out["txsAtHeight"] = []txView{}
			}
			writeJSON(w, 200, out)
			return
		}
		writeJSON(w, 400, map[string]string{"error": "search by 64-hex tx hash, 40-hex address, or numeric bond id / height"})
	}
}
