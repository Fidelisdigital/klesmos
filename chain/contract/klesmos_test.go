package contract

import (
	"bytes"
	"testing"

	"google.golang.org/protobuf/types/known/anypb"
)

type fakeStore struct{ m map[string][]byte }

func (f *fakeStore) read(keys [][]byte) (map[string][]byte, *PluginError) {
	out := map[string][]byte{}
	for _, k := range keys {
		if v, ok := f.m[string(k)]; ok {
			out[string(k)] = v
		}
	}
	return out, nil
}
func (f *fakeStore) readRange(prefix []byte, limit uint64) (map[string][]byte, *PluginError) {
	out := map[string][]byte{}
	for k, v := range f.m {
		if bytes.HasPrefix([]byte(k), prefix) {
			out[k] = v
		}
	}
	return out, nil
}
func (f *fakeStore) write(sets map[string][]byte) *PluginError {
	for k, v := range sets {
		f.m[k] = v
	}
	return nil
}

func addr(b byte) []byte { return bytes.Repeat([]byte{b}, 20) }

var (
	creator = addr(1)
	alice   = addr(2)
	bobo    = addr(3)
	second  = addr(4) // creator second wallet
)

const fee = 10

func setup(t *testing.T) (*Contract, *fakeStore) {
	t.Helper()
	fs := &fakeStore{m: map[string][]byte{}}
	c := &Contract{Config: Config{ChainId: 1}, state: fs}
	seed := func(key []byte, msg interface{ ProtoReflect() interface{} }) {}
	_ = seed
	put := func(key []byte, raw []byte) { fs.m[string(key)] = raw }
	for a, amt := range map[string]uint64{string(creator): 10000, string(alice): 10000, string(bobo): 10000, string(second): 10000} {
		raw, err := Marshal(&Account{Address: []byte(a), Amount: amt})
		if err != nil {
			t.Fatal(err)
		}
		put(KeyForAccount([]byte(a)), raw)
	}
	raw, _ := Marshal(&FeeParams{SendFee: fee})
	put(KeyForFeeParams(), raw)
	raw, _ = Marshal(&Pool{Id: 1})
	put(KeyForFeePool(1), raw)
	return c, fs
}

func balance(t *testing.T, fs *fakeStore, a []byte) uint64 {
	t.Helper()
	acct := &Account{}
	if err := Unmarshal(fs.m[string(KeyForAccount(a))], acct); err != nil {
		t.Fatal(err)
	}
	return acct.Amount
}

func mustOK(t *testing.T, r *PluginDeliverResponse) {
	t.Helper()
	if r.Error != nil {
		t.Fatalf("deliver error: %v", r.Error)
	}
}
func mustErr(t *testing.T, r *PluginDeliverResponse) {
	t.Helper()
	if r.Error == nil {
		t.Fatal("expected error, got success")
	}
}

// registered creator with bond id 1: B=1000 C=800 posted h=100 term 1000 interval 100
func withBond(t *testing.T) (*Contract, *fakeStore) {
	t.Helper()
	c, fs := setup(t)
	mustOK(t, c.DeliverMessageRegisterCreator(&MessageRegisterCreator{CreatorAddress: creator, Handle: "creator"}, fee, 100))
	mustOK(t, c.DeliverMessagePostBond(&MessagePostBond{CreatorAddress: creator, Amount: 1000, RefundCap: 800, TermEndHeight: 1000, HeartbeatInterval: 100}, fee, 100))
	return c, fs
}

func TestRegisterAndDuplicateRejected(t *testing.T) {
	c, _ := setup(t)
	mustOK(t, c.DeliverMessageRegisterCreator(&MessageRegisterCreator{CreatorAddress: creator, Handle: "c"}, fee, 1))
	mustErr(t, c.DeliverMessageRegisterCreator(&MessageRegisterCreator{CreatorAddress: creator, Handle: "c2"}, fee, 2))
}

func TestPostBondEscrowsBalance(t *testing.T) {
	_, fs := withBond(t)
	if got := balance(t, fs, creator); got != 10000-2*fee-1000-5 { // bond fee 0.5% of 1000 = 5 on top
		t.Fatalf("creator balance %d, want %d", got, 10000-2*fee-1000-5)
	}
	bond := &BondRecord{}
	if err := Unmarshal(fs.m[string(KeyForBond(1))], bond); err != nil || bond.Amount != 1000 {
		t.Fatalf("bond record %+v err %v", bond, err)
	}
}

func TestPostBondUnregisteredRejected(t *testing.T) {
	c, _ := setup(t)
	mustErr(t, c.DeliverMessagePostBond(&MessagePostBond{CreatorAddress: alice, Amount: 10, RefundCap: 10, TermEndHeight: 100, HeartbeatInterval: 10}, fee, 1))
}

func TestPostBondCapAboveBondCheckRejected(t *testing.T) {
	c, _ := setup(t)
	if r := c.CheckMessagePostBond(&MessagePostBond{CreatorAddress: creator, Amount: 10, RefundCap: 11, TermEndHeight: 100, HeartbeatInterval: 10}); r.Error == nil {
		t.Fatal("cap above bond passed check")
	}
}

func TestBackPaysCreatorAndRecords(t *testing.T) {
	c, fs := withBond(t)
	before := balance(t, fs, creator)
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 300}, fee, 150))
	if got := balance(t, fs, creator); got != before+300 {
		t.Fatalf("creator %d want %d", got, before+300)
	}
	if got := balance(t, fs, alice); got != 10000-300-fee-3 { // backing fee 1% of 300 = 3 on top
		t.Fatalf("alice %d", got)
	}
}

func TestBackCapCrossingRejectedWhole(t *testing.T) {
	c, fs := withBond(t)
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 700}, fee, 150))
	mustErr(t, c.DeliverMessageBack(&MessageBack{BackerAddress: bobo, BondId: 1, Amount: 101}, fee, 150))
	if got := balance(t, fs, bobo); got != 10000 {
		t.Fatalf("rejected deposit charged bobo: %d", got)
	}
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: bobo, BondId: 1, Amount: 100}, fee, 150))
}

func TestSecondWalletCannotDilute(t *testing.T) {
	c, fs := withBond(t)
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 100}, fee, 150))
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: second, BondId: 1, Amount: 700}, fee, 150))
	mustOK(t, c.DeliverMessageSettle(&MessageSettle{CallerAddress: alice, BondId: 1}, fee, 201))
	before := balance(t, fs, alice)
	mustOK(t, c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: alice, BondId: 1}, fee, 202))
	if got := balance(t, fs, alice); got != before+100-fee {
		t.Fatalf("alice refund diluted: %d want %d", got, before+100-fee)
	}
}

func TestSelfBackingRejected(t *testing.T) {
	c, _ := withBond(t)
	mustErr(t, c.DeliverMessageBack(&MessageBack{BackerAddress: creator, BondId: 1, Amount: 10}, fee, 150))
}

func TestBackAfterMissedDeadlineRejected(t *testing.T) {
	c, _ := withBond(t)
	mustErr(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 10}, fee, 201))
}

func TestHeartbeatAtDeadlinePassesLateFails(t *testing.T) {
	c, _ := withBond(t)
	mustOK(t, c.DeliverMessageHeartbeat(&MessageHeartbeat{CreatorAddress: creator, BondId: 1, Proof: "https://example.com/u"}, fee, 200))
	mustErr(t, c.DeliverMessageHeartbeat(&MessageHeartbeat{CreatorAddress: creator, BondId: 1, Proof: "https://example.com/u"}, fee, 301))
}

func TestStrangerHeartbeatRejected(t *testing.T) {
	c, _ := withBond(t)
	mustErr(t, c.DeliverMessageHeartbeat(&MessageHeartbeat{CreatorAddress: alice, BondId: 1, Proof: "https://example.com/u"}, fee, 150))
}

func TestSettleTooEarlyRejected(t *testing.T) {
	c, _ := withBond(t)
	mustErr(t, c.DeliverMessageSettle(&MessageSettle{CallerAddress: alice, BondId: 1}, fee, 200))
}

func TestMissedLifecycleExactRefundsAndUnusedBond(t *testing.T) {
	c, fs := withBond(t)
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 300}, fee, 150))
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: bobo, BondId: 1, Amount: 200}, fee, 150))
	mustOK(t, c.DeliverMessageSettle(&MessageSettle{CallerAddress: alice, BondId: 1}, fee, 201))
	a0, b0, c0 := balance(t, fs, alice), balance(t, fs, bobo), balance(t, fs, creator)
	mustOK(t, c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: alice, BondId: 1}, fee, 202))
	mustOK(t, c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: bobo, BondId: 1}, fee, 202))
	mustOK(t, c.DeliverMessageClaimBondBack(&MessageClaimBondBack{CreatorAddress: creator, BondId: 1}, fee, 203))
	if balance(t, fs, alice) != a0+300-fee || balance(t, fs, bobo) != b0+200-fee {
		t.Fatal("exact refunds failed")
	}
	if got := balance(t, fs, creator); got != c0+500-fee {
		t.Fatalf("unused bond %d want %d", got, c0+500-fee)
	}
}

func TestMetLifecycleFullBondBackNoRefund(t *testing.T) {
	c, fs := withBond(t)
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 300}, fee, 150))
	for h := uint64(200); h <= 1000; h += 100 {
		mustOK(t, c.DeliverMessageHeartbeat(&MessageHeartbeat{CreatorAddress: creator, BondId: 1, Proof: "https://example.com/u"}, fee, h))
	}
	mustErr(t, c.DeliverMessageSettle(&MessageSettle{CallerAddress: alice, BondId: 1}, fee, 1000))
	mustOK(t, c.DeliverMessageSettle(&MessageSettle{CallerAddress: alice, BondId: 1}, fee, 1001))
	mustErr(t, c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: alice, BondId: 1}, fee, 1002))
	c0 := balance(t, fs, creator)
	mustOK(t, c.DeliverMessageClaimBondBack(&MessageClaimBondBack{CreatorAddress: creator, BondId: 1}, fee, 1002))
	if got := balance(t, fs, creator); got != c0+1000-fee {
		t.Fatalf("full bond back %d want %d", got, c0+1000-fee)
	}
}

func TestDoubleClaimRejected(t *testing.T) {
	c, _ := withBond(t)
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 100}, fee, 150))
	mustOK(t, c.DeliverMessageSettle(&MessageSettle{CallerAddress: alice, BondId: 1}, fee, 201))
	mustOK(t, c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: alice, BondId: 1}, fee, 202))
	mustErr(t, c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: alice, BondId: 1}, fee, 203))
	mustOK(t, c.DeliverMessageClaimBondBack(&MessageClaimBondBack{CreatorAddress: creator, BondId: 1}, fee, 203))
	mustErr(t, c.DeliverMessageClaimBondBack(&MessageClaimBondBack{CreatorAddress: creator, BondId: 1}, fee, 204))
}

func TestClaimBeforeSettleRejected(t *testing.T) {
	c, _ := withBond(t)
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 100}, fee, 150))
	mustErr(t, c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: alice, BondId: 1}, fee, 160))
	mustErr(t, c.DeliverMessageClaimBondBack(&MessageClaimBondBack{CreatorAddress: creator, BondId: 1}, fee, 160))
}

func TestSettleAtTermEndCatchesEarlierMiss(t *testing.T) {
	c, fs := withBond(t)
	mustOK(t, c.DeliverMessageSettle(&MessageSettle{CallerAddress: alice, BondId: 1}, fee, 5000))
	bond := &BondRecord{}
	_ = Unmarshal(fs.m[string(KeyForBond(1))], bond)
	if !bond.Missed {
		t.Fatal("earlier miss not caught")
	}
}

func TestInsufficientFundsRejected(t *testing.T) {
	c, _ := setup(t)
	mustOK(t, c.DeliverMessageRegisterCreator(&MessageRegisterCreator{CreatorAddress: creator, Handle: "c"}, fee, 1))
	mustErr(t, c.DeliverMessagePostBond(&MessagePostBond{CreatorAddress: creator, Amount: 99999, RefundCap: 10, TermEndHeight: 100, HeartbeatInterval: 10}, fee, 1))
}

func TestCheckTxRoutesAndFeeGate(t *testing.T) {
	c, _ := setup(t)
	anyMsg, err := anypb.New(&MessagePostBond{CreatorAddress: creator, Amount: 100, RefundCap: 50, TermEndHeight: 100, HeartbeatInterval: 10})
	if err != nil {
		t.Fatal(err)
	}
	if r := c.CheckTx(&PluginCheckRequest{Tx: &Transaction{Msg: anyMsg, Fee: fee}, Height: 1}); r.Error != nil {
		t.Fatalf("checktx: %v", r.Error)
	}
	if r := c.CheckTx(&PluginCheckRequest{Tx: &Transaction{Msg: anyMsg, Fee: fee - 1}, Height: 1}); r.Error == nil {
		t.Fatal("below-min-fee passed")
	}
}

func TestPrefixesDeclaredOutsideReserved(t *testing.T) {
	if len(ContractConfig.CustomStatePrefixes) != 9 {
		t.Fatal("prefixes not declared")
	}
	for _, p := range ContractConfig.CustomStatePrefixes {
		if len(p) != 1 || p[0] <= 15 {
			t.Fatalf("reserved prefix declared: %v", p)
		}
	}
	if len(ContractConfig.SupportedTransactions) != 18 {
		t.Fatal("expected send + seven bond + ten staking/trading transactions")
	}
}

// Full coverage only: any raise cap != refund cap is rejected in Check and Deliver.
func TestPartialCoverageRejected(t *testing.T) {
	c, _ := setup(t)
	mustOK(t, c.DeliverMessageRegisterCreator(&MessageRegisterCreator{CreatorAddress: creator, Handle: "creator"}, fee, 100))
	for _, r := range []uint64{200, 1000} {
		m := &MessagePostBond{CreatorAddress: creator, Amount: 1000, RefundCap: 250, RaiseCap: r, TermEndHeight: 1000, HeartbeatInterval: 100}
		if resp := c.CheckMessagePostBond(m); resp.Error == nil {
			t.Fatalf("partial R=%d passed check", r)
		}
		mustErr(t, c.DeliverMessagePostBond(m, fee, 100))
	}
	mustOK(t, c.DeliverMessagePostBond(&MessagePostBond{CreatorAddress: creator, Amount: 1000, RefundCap: 250, RaiseCap: 250, TermEndHeight: 1000, HeartbeatInterval: 100}, fee, 100))
}
func TestHeartbeatProofStoredAndValidated(t *testing.T) {
	c, fs := withBond(t)
	mustOK(t, c.DeliverMessageHeartbeat(&MessageHeartbeat{CreatorAddress: creator, BondId: 1, Proof: "https://example.com/update-1"}, fee, 150))
	bond := &BondRecord{}
	_ = Unmarshal(fs.m[string(KeyForBond(1))], bond)
	if len(bond.Checkins) != 1 || bond.Checkins[0].Proof != "https://example.com/update-1" || bond.LastProof == "" {
		t.Fatalf("checkins %+v", bond.Checkins)
	}
	for _, bad := range []string{"", "has space", "javascript:alert(1)", "<script>alert(1)</script>", "data:text/html,x", "http://example.com", string(make([]byte, 600))} {
		if r := c.CheckMessageHeartbeat(&MessageHeartbeat{CreatorAddress: creator, BondId: 1, Proof: bad}); r.Error == nil {
			t.Fatalf("bad proof passed: %q", bad)
		}
	}
}
func TestFullCoverageUnchanged(t *testing.T) {
	c, fs := withBond(t) // B=1000 C=800 R defaults 800
	mustErr(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 801}, fee, 150))
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 800}, fee, 150))
	mustOK(t, c.DeliverMessageSettle(&MessageSettle{CallerAddress: alice, BondId: 1}, fee, 201))
	a0 := balance(t, fs, alice)
	mustOK(t, c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: alice, BondId: 1}, fee, 202))
	if balance(t, fs, alice)-a0 != 800-fee {
		t.Fatal("full coverage refund changed")
	}
}
