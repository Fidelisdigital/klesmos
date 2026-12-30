// fund sends smallest units from the local validator keystore (admin 50003,
// local test only) to an address given as argv[1], amount argv[2].
package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"io"
	"klesmos/chain/contract"
	"klesmos/chain/crypto"
	"net/http"
	"os"
	"strconv"
	"time"
)

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}
func post(url, body string) []byte {
	r, e := http.Post(url, "application/json", bytes.NewBufferString(body))
	if e != nil {
		panic(e)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	if r.StatusCode >= 400 {
		panic(string(b))
	}
	return b
}
func nodePassword() string {
	v := os.Getenv("KLESMOS_NODE_PASSWORD")
	if v == "" {
		panic("set KLESMOS_NODE_PASSWORD (local node keystore password, see README)")
	}
	return v
}
func main() {
	to, amtS := os.Args[1], os.Args[2]
	amt, _ := strconv.ParseUint(amtS, 10, 64)
	var gen struct {
		Validators []struct {
			Address string `json:"address"`
		} `json:"validators"`
	}
	gb, _ := os.ReadFile(envOr("GENESIS", os.ExpandEnv("$HOME/workspace/klesmos/live/data/genesis.json")))
	_ = json.Unmarshal(gb, &gen)
	// genesis shape fallback: find validator via live-proof accounts
	validator := os.Getenv("VALIDATOR_ADDR")
	if validator == "" && len(gen.Validators) > 0 {
		validator = gen.Validators[0].Address
	}
	b := post(envOr("ADMIN_RPC", "http://localhost:50003")+"/v1/admin/keystore-get", fmt.Sprintf(`{"address":"%s","password":"%s"}`, validator, nodePassword()))
	var kg struct{ PublicKey, PrivateKey string }
	_ = json.Unmarshal(b, &kg)
	var h struct{ Height uint64 }
	_ = json.Unmarshal(post(envOr("NODE_RPC", "http://localhost:50002")+"/v1/query/height", "{}"), &h)
	fromB, _ := hex.DecodeString(validator)
	toB, _ := hex.DecodeString(to)
	msg := &contract.MessageSend{FromAddress: fromB, ToAddress: toB, Amount: amt}
	mb, _ := proto.Marshal(msg)
	t := uint64(time.Now().UnixMicro())
	sb, e := crypto.GetSignBytes("send", &anypb.Any{TypeUrl: "type.googleapis.com/types.MessageSend", Value: mb}, t, h.Height, 10000, "", 1, 1)
	if e != nil {
		panic(e)
	}
	priv, e := crypto.StringToBLS12381PrivateKey(kg.PrivateKey)
	if e != nil {
		panic(e)
	}
	tx := map[string]any{"type": "send", "msg": map[string]any{"fromAddress": validator, "toAddress": to, "amount": amt},
		"signature": map[string]string{"publicKey": kg.PublicKey, "signature": hex.EncodeToString(priv.Sign(sb))},
		"time":      t, "createdHeight": h.Height, "fee": 10000, "memo": "", "networkID": 1, "chainID": 1}
	jb, _ := json.Marshal(tx)
	fmt.Println(string(post(envOr("NODE_RPC", "http://localhost:50002")+"/v1/tx", string(jb))))
}
