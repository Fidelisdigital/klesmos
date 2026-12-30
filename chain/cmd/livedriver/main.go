// livedriver runs the Klesmos live lifecycle against a local Canopy node +
// Klesmos plugin and prints a JSON proof record. Signing follows the upstream
// tutorial pattern (plugin/go/tutorial/rpc_test.go): keystore on admin RPC
// 50003 (local only), BLS sign over deterministic proto bytes, submit to
// POST /v1/tx on 50002 using msgBytes+msgTypeUrl so signed bytes match
// exactly what the node executes (lib/tx.go UnmarshalJSON raw-Any route).
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"

	"klesmos/chain/contract"
	"klesmos/chain/crypto"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/anypb"
)

const (
	queryURL  = "http://localhost:50002"
	adminURL  = "http://localhost:50003"
	pluginURL = "http://localhost:50010"
	fee       = uint64(10000)
)

var password string // KLESMOS_NODE_PASSWORD, local keystore only

type keyGroup struct {
	Address    string `json:"address"`
	PublicKey  string `json:"publicKey"`
	PrivateKey string `json:"privateKey"`
}

type step struct {
	Name     string            `json:"name"`
	TxHash   string            `json:"txHash,omitempty"`
	Height   uint64            `json:"height,omitempty"`
	Balances map[string]uint64 `json:"balances,omitempty"`
	Detail   string            `json:"detail,omitempty"`
	OK       bool              `json:"ok"`
}

var steps []step
var checks, passed int

func record(s step) {
	steps = append(steps, s)
	checks++
	if s.OK {
		passed++
	}
	fmt.Printf("[%s] ok=%v height=%d hash=%s %s balances=%v\n", s.Name, s.OK, s.Height, s.TxHash, s.Detail, s.Balances)
}

func post(url, body string) ([]byte, error) {
	resp, err := http.Post(url, "application/json", bytes.NewBufferString(body))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return b, fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(b))
	}
	return b, nil
}

func get(url string) ([]byte, error) {
	resp, err := http.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return b, fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(b))
	}
	return b, nil
}

func height() (uint64, error) {
	b, err := post(queryURL+"/v1/query/height", "{}")
	if err != nil {
		return 0, err
	}
	var r struct {
		Height uint64 `json:"height"`
	}
	err = json.Unmarshal(b, &r)
	return r.Height, err
}

func balance(addr string) uint64 {
	b, err := post(queryURL+"/v1/query/account", fmt.Sprintf(`{"address":"%s"}`, addr))
	if err != nil {
		return 0
	}
	var r struct {
		Amount uint64 `json:"amount"`
	}
	_ = json.Unmarshal(b, &r)
	return r.Amount
}

func waitHeight(target uint64, timeout time.Duration) (uint64, error) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		h, err := height()
		if err == nil && h >= target {
			return h, nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	h, _ := height()
	return h, fmt.Errorf("height %d did not reach %d", h, target)
}

func newKey(nick string) (*keyGroup, error) {
	b, err := post(adminURL+"/v1/admin/keystore-new-key", fmt.Sprintf(`{"nickname":"%s","password":"%s"}`, nick, password))
	if err != nil {
		return nil, err
	}
	var addr string
	if err := json.Unmarshal(b, &addr); err != nil {
		return nil, fmt.Errorf("parse addr: %v body=%s", err, b)
	}
	return getKey(addr)
}

func getKey(addr string) (*keyGroup, error) {
	b, err := post(adminURL+"/v1/admin/keystore-get", fmt.Sprintf(`{"address":"%s","password":"%s"}`, addr, password))
	if err != nil {
		return nil, err
	}
	var kg keyGroup
	if err := json.Unmarshal(b, &kg); err != nil {
		return nil, err
	}
	if kg.Address == "" {
		kg.Address = addr
	}
	return &kg, nil
}

func addrBytes(hexAddr string) []byte {
	b, _ := hex.DecodeString(hexAddr)
	return b
}

// send signs and submits one tx; returns hash. Inclusion checked separately.
func send(signer *keyGroup, msgType, typeURL string, msg proto.Message) (string, error) {
	h, err := height()
	if err != nil {
		return "", err
	}
	msgBytes, err := proto.Marshal(msg)
	if err != nil {
		return "", err
	}
	txTime := uint64(time.Now().UnixMicro())
	signBytes, err := crypto.GetSignBytes(msgType, &anypb.Any{TypeUrl: typeURL, Value: msgBytes}, txTime, h, fee, "", 1, 1)
	if err != nil {
		return "", err
	}
	priv, err := crypto.StringToBLS12381PrivateKey(signer.PrivateKey)
	if err != nil {
		return "", err
	}
	msgJSON, err := msgToJSON(msg)
	if err != nil {
		return "", err
	}
	tx := map[string]any{
		"type": msgType, "msg": msgJSON,
		"signature":     map[string]string{"publicKey": signer.PublicKey, "signature": hex.EncodeToString(priv.Sign(signBytes))},
		"time":          txTime,
		"createdHeight": h,
		"fee":           fee,
		"memo":          "",
		"networkID":     1,
		"chainID":       1,
	}
	jb, _ := json.Marshal(tx)
	b, err := post(queryURL+"/v1/tx", string(jb))
	if err != nil {
		return "", err
	}
	var hash string
	if err := json.Unmarshal(b, &hash); err != nil {
		return "", fmt.Errorf("parse hash: %v body=%s", err, b)
	}
	return hash, nil
}

// msgToJSON converts a proto message to the node's JSON form: bytes fields
// as hex strings, uint64 as numbers (lib/codec.go hexToBase64 route).
func msgToJSON(msg proto.Message) (map[string]any, error) {
	b, err := protojson.Marshal(msg)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	fields := msg.ProtoReflect().Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		f := fields.Get(i)
		name := f.JSONName()
		v, ok := m[name]
		if !ok {
			continue
		}
		switch f.Kind() {
		case protoreflect.BytesKind:
			raw, err := base64.StdEncoding.DecodeString(v.(string))
			if err != nil {
				return nil, err
			}
			m[name] = hex.EncodeToString(raw)
		case protoreflect.Uint64Kind:
			n, err := strconv.ParseUint(v.(string), 10, 64)
			if err != nil {
				return nil, err
			}
			m[name] = n
		}
	}
	return m, nil
}

func txHeight(sender, hash string) (uint64, bool) {
	b, err := post(queryURL+"/v1/query/txs-by-sender", fmt.Sprintf(`{"address":"%s","perPage":50}`, sender))
	if err != nil {
		return 0, false
	}
	var r struct {
		Results []struct {
			TxHash string `json:"txHash"`
			Height uint64 `json:"height"`
		} `json:"results"`
	}
	if json.Unmarshal(b, &r) != nil {
		return 0, false
	}
	for _, t := range r.Results {
		if t.TxHash == hash {
			return t.Height, true
		}
	}
	return 0, false
}

func failedCount(sender string) int {
	b, err := post(queryURL+"/v1/query/failed-txs", fmt.Sprintf(`{"address":"%s","perPage":50}`, sender))
	if err != nil {
		return -1
	}
	var r struct {
		TotalCount int `json:"totalCount"`
	}
	_ = json.Unmarshal(b, &r)
	return r.TotalCount
}

// submitAndWait expects success inclusion.
func submitAndWait(name string, signer *keyGroup, msgType, typeURL string, msg proto.Message, watch map[string]string) uint64 {
	hash, err := send(signer, msgType, typeURL, msg)
	if err != nil {
		record(step{Name: name, OK: false, Detail: "submit error: " + err.Error()})
		return 0
	}
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		if h, found := txHeight(signer.Address, hash); found {
			bals := map[string]uint64{}
			for label, addr := range watch {
				bals[label] = balance(addr)
			}
			record(step{Name: name, TxHash: hash, Height: h, Balances: bals, OK: true})
			return h
		}
		time.Sleep(500 * time.Millisecond)
	}
	record(step{Name: name, TxHash: hash, OK: false, Detail: fmt.Sprintf("not included in 90s; failedTxs=%d", failedCount(signer.Address))})
	return 0
}

// submitExpectReject expects the tx to be rejected at submit or land in failed-txs.
func submitExpectReject(name string, signer *keyGroup, msgType, typeURL string, msg proto.Message) {
	before := failedCount(signer.Address)
	hash, err := send(signer, msgType, typeURL, msg)
	if err != nil {
		record(step{Name: name, OK: true, Detail: "rejected at submit: " + err.Error()})
		return
	}
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if _, found := txHeight(signer.Address, hash); found {
			record(step{Name: name, TxHash: hash, OK: false, Detail: "tx was INCLUDED but should have been rejected"})
			return
		}
		if fc := failedCount(signer.Address); fc > before {
			h, _ := height()
			record(step{Name: name, TxHash: hash, Height: h, OK: true, Detail: fmt.Sprintf("landed in failed-txs (count %d->%d)", before, fc)})
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	record(step{Name: name, TxHash: hash, OK: false, Detail: "neither included nor failed within 60s"})
}

func main() {
	password = os.Getenv("KLESMOS_NODE_PASSWORD")
	if password == "" {
		fmt.Println("KLESMOS_NODE_PASSWORD env required (see README)")
		os.Exit(2)
	}
	validatorAddr := os.Getenv("VALIDATOR_ADDR")
	if validatorAddr == "" {
		fmt.Println("VALIDATOR_ADDR env required")
		os.Exit(2)
	}
	suffix := fmt.Sprintf("%d", time.Now().Unix())
	h0, err := height()
	if err != nil {
		fmt.Println("height error:", err)
		os.Exit(1)
	}
	record(step{Name: "node height readable", Height: h0, OK: h0 > 0, Detail: fmt.Sprintf("validator=%s balance=%d", validatorAddr, balance(validatorAddr))})

	validator, err := getKey(validatorAddr)
	if err != nil {
		fmt.Println("validator keystore-get error:", err)
		os.Exit(1)
	}
	creator, err1 := newKey("klesmos_creator_" + suffix)
	backer1, err2 := newKey("klesmos_backer1_" + suffix)
	backer2, err3 := newKey("klesmos_backer2_" + suffix)
	if err1 != nil || err2 != nil || err3 != nil {
		fmt.Println("keystore errors:", err1, err2, err3)
		os.Exit(1)
	}
	record(step{Name: "keystore accounts created", OK: true, Detail: fmt.Sprintf("creator=%s backer1=%s backer2=%s", creator.Address, backer1.Address, backer2.Address)})

	watch := map[string]string{"creator": creator.Address, "backer1": backer1.Address, "backer2": backer2.Address}
	// Fund from validator (genesis + block mint). Amounts in smallest units.
	submitAndWait("fund creator 500000", validator, "send", "type.googleapis.com/types.MessageSend",
		&contract.MessageSend{FromAddress: addrBytes(validator.Address), ToAddress: addrBytes(creator.Address), Amount: 500000}, watch)
	submitAndWait("fund backer1 200000", validator, "send", "type.googleapis.com/types.MessageSend",
		&contract.MessageSend{FromAddress: addrBytes(validator.Address), ToAddress: addrBytes(backer1.Address), Amount: 200000}, watch)
	submitAndWait("fund backer2 200000", validator, "send", "type.googleapis.com/types.MessageSend",
		&contract.MessageSend{FromAddress: addrBytes(validator.Address), ToAddress: addrBytes(backer2.Address), Amount: 200000}, watch)

	profileHash := sha256.Sum256([]byte("klesmos live creator profile"))
	submitAndWait("register_creator", creator, "register_creator", "type.googleapis.com/types.MessageRegisterCreator",
		&contract.MessageRegisterCreator{CreatorAddress: addrBytes(creator.Address), Handle: "klesmos-live-creator", ProfileHash: profileHash[:]}, watch)

	// Bond 1 (missed): B=100000 C=80000, interval=3, term=+40
	hNow, _ := height()
	term1 := hNow + 40
	postH := submitAndWait("post_bond bond1 B=100000 C=80000 interval=3", creator, "post_bond", "type.googleapis.com/types.MessagePostBond",
		&contract.MessagePostBond{CreatorAddress: addrBytes(creator.Address), Amount: 100000, RefundCap: 80000, TermEndHeight: term1, HeartbeatInterval: 3}, watch)

	submitAndWait("back bond1 backer1 30000", backer1, "back", "type.googleapis.com/types.MessageBack",
		&contract.MessageBack{BackerAddress: addrBytes(backer1.Address), BondId: 1, Amount: 30000}, watch)
	submitAndWait("back bond1 backer2 20000", backer2, "back", "type.googleapis.com/types.MessageBack",
		&contract.MessageBack{BackerAddress: addrBytes(backer2.Address), BondId: 1, Amount: 20000}, watch)

	// cap-cross: D=50000, C=80000, 30001 crosses -> reject whole
	submitExpectReject("negative cap-cross back 30001", backer1, "back", "type.googleapis.com/types.MessageBack",
		&contract.MessageBack{BackerAddress: addrBytes(backer1.Address), BondId: 1, Amount: 30001})

	// QueryState live
	if b, err := get(pluginURL + "/v1/query/bonds"); err == nil {
		record(step{Name: "QueryState GET /v1/query/bonds", OK: bytes.Contains(b, []byte(`"id":1`)), Detail: string(b)})
	} else {
		record(step{Name: "QueryState GET /v1/query/bonds", OK: false, Detail: err.Error() + " " + string(b)})
	}
	if b, err := get(pluginURL + "/v1/query/bond?id=1"); err == nil {
		record(step{Name: "QueryState GET /v1/query/bond?id=1", OK: bytes.Contains(b, []byte(`"totalDeposits":50000`)), Detail: string(b)})
	} else {
		record(step{Name: "QueryState GET /v1/query/bond?id=1", OK: false, Detail: err.Error() + " " + string(b)})
	}

	// Wait past deadline (posted+3), then late back must reject, settle missed.
	if _, err := waitHeight(postH+5, 180*time.Second); err != nil {
		record(step{Name: "wait past bond1 deadline", OK: false, Detail: err.Error()})
	} else {
		h, _ := height()
		record(step{Name: "wait past bond1 deadline", Height: h, OK: true, Detail: fmt.Sprintf("posted=%d deadline=%d", postH, postH+3)})
	}
	submitExpectReject("negative late back after missed deadline", backer1, "back", "type.googleapis.com/types.MessageBack",
		&contract.MessageBack{BackerAddress: addrBytes(backer1.Address), BondId: 1, Amount: 1000})

	submitAndWait("settle bond1 (missed)", backer1, "settle", "type.googleapis.com/types.MessageSettle",
		&contract.MessageSettle{CallerAddress: addrBytes(backer1.Address), BondId: 1}, watch)
	submitAndWait("claim_refund backer1 exact 30000", backer1, "claim_refund", "type.googleapis.com/types.MessageClaimRefund",
		&contract.MessageClaimRefund{BackerAddress: addrBytes(backer1.Address), BondId: 1}, watch)
	submitAndWait("claim_refund backer2 exact 20000", backer2, "claim_refund", "type.googleapis.com/types.MessageClaimRefund",
		&contract.MessageClaimRefund{BackerAddress: addrBytes(backer2.Address), BondId: 1}, watch)
	submitExpectReject("negative double claim_refund backer1", backer1, "claim_refund", "type.googleapis.com/types.MessageClaimRefund",
		&contract.MessageClaimRefund{BackerAddress: addrBytes(backer1.Address), BondId: 1})
	submitAndWait("claim_bond_back bond1 unused B-D=50000", creator, "claim_bond_back", "type.googleapis.com/types.MessageClaimBondBack",
		&contract.MessageClaimBondBack{CreatorAddress: addrBytes(creator.Address), BondId: 1}, watch)

	// Bond 2 (met): B=60000 C=50000 interval=100 term=+6, heartbeat, settle after term.
	hNow, _ = height()
	term2 := hNow + 6
	submitAndWait("post_bond bond2 B=60000 C=50000 interval=100", creator, "post_bond", "type.googleapis.com/types.MessagePostBond",
		&contract.MessagePostBond{CreatorAddress: addrBytes(creator.Address), Amount: 60000, RefundCap: 50000, TermEndHeight: term2, HeartbeatInterval: 100}, watch)
	submitAndWait("heartbeat bond2", creator, "heartbeat", "type.googleapis.com/types.MessageHeartbeat",
		&contract.MessageHeartbeat{CreatorAddress: addrBytes(creator.Address), BondId: 2}, watch)
	if _, err := waitHeight(term2+1, 180*time.Second); err != nil {
		record(step{Name: "wait past bond2 term end", OK: false, Detail: err.Error()})
	} else {
		h, _ := height()
		record(step{Name: "wait past bond2 term end", Height: h, OK: true, Detail: fmt.Sprintf("termEnd=%d", term2)})
	}
	submitAndWait("settle bond2 (met)", creator, "settle", "type.googleapis.com/types.MessageSettle",
		&contract.MessageSettle{CallerAddress: addrBytes(creator.Address), BondId: 2}, watch)
	submitAndWait("claim_bond_back bond2 full B=60000", creator, "claim_bond_back", "type.googleapis.com/types.MessageClaimBondBack",
		&contract.MessageClaimBondBack{CreatorAddress: addrBytes(creator.Address), BondId: 2}, watch)

	if b, err := get(pluginURL + "/v1/query/bonds"); err == nil {
		record(step{Name: "QueryState bonds final (2 bonds settled)", OK: bytes.Contains(b, []byte(`"id":2`)), Detail: string(b)})
	} else {
		record(step{Name: "QueryState bonds final", OK: false, Detail: err.Error()})
	}

	out := map[string]any{
		"validator": validatorAddr, "creator": creator.Address, "backer1": backer1.Address, "backer2": backer2.Address,
		"checks": checks, "passed": passed, "steps": steps,
		"finalHeight": func() uint64 { h, _ := height(); return h }(),
	}
	jb, _ := json.MarshalIndent(out, "", "  ")
	_ = os.WriteFile("live-proof.json", jb, 0o644)
	fmt.Printf("\nLIVE CHECKS: %d/%d passed. Proof written to live-proof.json\n", passed, checks)
	if passed != checks {
		os.Exit(1)
	}
}
