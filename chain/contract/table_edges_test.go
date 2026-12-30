package contract

import (
	"math"
	"reflect"
	"strings"
	"testing"
)

// Table edges: amounts 0/1/9999/10000/10001/cap/cap+1/maxuint, fee edges at
// 9999/10000/10001, heights deadline-1/on/+1 and term-1/on/+1, proof
// lengths/schemes, and register handle/address/profile edges.

func tableBigSetup(t *testing.T) (*Contract, *fakeStore) {
	t.Helper()
	c, fs := setup(t)
	for _, a := range [][]byte{creator, alice, bobo, second} {
		setBalance(t, fs, a, 10_000_000)
	}
	return c, fs
}

// tableBond registers creator and posts bond id 1 at height h.
func tableBond(t *testing.T, amount, capAmt, term, interval, h uint64) (*Contract, *fakeStore) {
	t.Helper()
	c, fs := tableBigSetup(t)
	mustOK(t, c.DeliverMessageRegisterCreator(&MessageRegisterCreator{CreatorAddress: creator, Handle: "creator"}, fee, h))
	mustOK(t, c.DeliverMessagePostBond(&MessagePostBond{CreatorAddress: creator, Amount: amount, RefundCap: capAmt, TermEndHeight: term, HeartbeatInterval: interval}, fee, h))
	return c, fs
}

func tableSetPool(t *testing.T, fs *fakeStore, amt uint64) {
	t.Helper()
	raw, err := Marshal(&Pool{Id: 1, Amount: amt})
	if err != nil {
		t.Fatal(err)
	}
	fs.m[string(KeyForFeePool(1))] = raw
}

func TestTableRegisterHandleEdges(t *testing.T) {
	cases := []struct {
		name       string
		addrLen    int
		handle     string
		profileLen int
		wantOK     bool
	}{
		{"handle empty", 20, "", 0, false},
		{"handle 1", 20, "c", 0, true},
		{"handle 63", 20, strings.Repeat("h", 63), 0, true},
		{"handle 64", 20, strings.Repeat("h", 64), 0, true},
		{"handle 65", 20, strings.Repeat("h", 65), 0, false},
		{"handle 128", 20, strings.Repeat("h", 128), 0, false},
		{"handle 32 two-byte runes = 64 bytes", 20, strings.Repeat("é", 32), 0, true},
		{"handle 33 two-byte runes = 66 bytes", 20, strings.Repeat("é", 33), 0, false},
		{"handle 16 emoji = 64 bytes", 20, strings.Repeat("🙂", 16), 0, true},
		{"handle 17 emoji = 68 bytes", 20, strings.Repeat("🙂", 17), 0, false},
		{"addr 0", 0, "c", 0, false},
		{"addr 19", 19, "c", 0, false},
		{"addr 21", 21, "c", 0, false},
		{"addr 32", 32, "c", 0, false},
		{"profile 32 hash", 20, "c", 32, true},
		{"profile 64", 20, "c", 64, true},
		{"profile 65", 20, "c", 65, false},
		{"profile 1000", 20, "c", 1000, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, fs := setup(t)
			addrBytes := make([]byte, tc.addrLen)
			copy(addrBytes, creator)
			m := &MessageRegisterCreator{CreatorAddress: addrBytes, Handle: tc.handle, ProfileHash: make([]byte, tc.profileLen)}
			if resp := c.CheckMessageRegisterCreator(m); (resp.Error == nil) != tc.wantOK {
				t.Fatalf("check err=%v wantOK=%v", resp.Error, tc.wantOK)
			}
			before := propSnapshot(fs)
			resp := c.DeliverMessageRegisterCreator(m, fee, 7)
			if (resp.Error == nil) != tc.wantOK {
				t.Fatalf("deliver err=%v wantOK=%v", resp.Error, tc.wantOK)
			}
			if tc.wantOK {
				if got := balance(t, fs, creator); got != 10000-fee {
					t.Fatalf("balance %d want %d (fee once)", got, 10000-fee)
				}
				rec := &CreatorRecord{}
				if err := Unmarshal(fs.m[string(KeyForCreator(creator))], rec); err != nil {
					t.Fatal(err)
				}
				if rec.Handle != tc.handle || rec.RegisteredHeight != 7 || len(rec.ProfileHash) != tc.profileLen {
					t.Fatalf("record drift: %+v", rec)
				}
				// Duplicate registration fails and charges nothing.
				snap := propSnapshot(fs)
				mustErr(t, c.DeliverMessageRegisterCreator(m, fee, 8))
				if !reflect.DeepEqual(snap, propSnapshot(fs)) {
					t.Fatal("duplicate register mutated state")
				}
			} else if !reflect.DeepEqual(before, propSnapshot(fs)) {
				t.Fatal("rejected register mutated state")
			}
		})
	}
	// Register with balance below fee fails, nothing stored.
	c, fs := setup(t)
	setBalance(t, fs, creator, fee-1)
	mustErr(t, c.DeliverMessageRegisterCreator(&MessageRegisterCreator{CreatorAddress: creator, Handle: "c"}, fee, 1))
	if _, ok := fs.m[string(KeyForCreator(creator))]; ok {
		t.Fatal("creator stored despite insufficient fee balance")
	}
	setBalance(t, fs, creator, fee) // exactly the fee: succeeds, ends at 0
	mustOK(t, c.DeliverMessageRegisterCreator(&MessageRegisterCreator{CreatorAddress: creator, Handle: "c"}, fee, 1))
	if got := balance(t, fs, creator); got != 0 {
		t.Fatalf("balance %d want 0", got)
	}
}

func TestTablePostBondAmounts(t *testing.T) {
	cases := []struct {
		name            string
		amount, capAmt  uint64
		raise           uint64
		term, interval  uint64
		h               uint64
		wantOK, checkOK bool
	}{
		{"zero bond", 0, 0, 0, 1000, 100, 100, false, false},
		{"zero cap", 1000, 0, 0, 1000, 100, 100, false, false},
		{"one one", 1, 1, 0, 1000, 100, 100, true, true},
		{"9999 cap 9999", 9999, 9999, 0, 1000, 100, 100, true, true},
		{"10000 cap 10000", 10000, 10000, 10000, 1000, 100, 100, true, true},
		{"10001 cap 10000", 10001, 10000, 0, 1000, 100, 100, true, true},
		{"10000 cap 10001 cap over bond", 10000, 10001, 0, 1000, 100, 100, false, false},
		{"cap plus one", 1000, 1001, 0, 1000, 100, 100, false, false},
		{"raise cap minus one", 10000, 10000, 9999, 1000, 100, 100, false, false},
		{"raise cap plus one", 10000, 10000, 10001, 1000, 100, 100, false, false},
		{"raise one", 10000, 10000, 1, 1000, 100, 100, false, false},
		{"raise maxuint", 10000, 10000, math.MaxUint64, 1000, 100, 100, false, false},
		{"bond maxuint insufficient", math.MaxUint64, math.MaxUint64, 0, 1000, 100, 100, false, true},
		{"bond maxuint cap one insufficient", math.MaxUint64, 1, 0, 1000, 100, 100, false, true},
		{"interval zero", 1000, 800, 0, 1000, 0, 100, false, false},
		{"term zero", 1000, 800, 0, 0, 100, 100, false, false},
		{"term equals height", 1000, 800, 0, 100, 100, 100, false, true},
		{"term before height", 1000, 800, 0, 99, 100, 100, false, true},
		{"term height plus one", 1000, 800, 0, 101, 100, 100, true, true},
		{"deadline exactly maxuint", 1000, 800, 0, math.MaxUint64, 10, math.MaxUint64 - 10, true, true},
		{"deadline past maxuint", 1000, 800, 0, math.MaxUint64, 10, math.MaxUint64 - 9, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, fs := tableBigSetup(t)
			mustOK(t, c.DeliverMessageRegisterCreator(&MessageRegisterCreator{CreatorAddress: creator, Handle: "c"}, fee, 1))
			m := &MessagePostBond{CreatorAddress: creator, Amount: tc.amount, RefundCap: tc.capAmt, RaiseCap: tc.raise, TermEndHeight: tc.term, HeartbeatInterval: tc.interval}
			if resp := c.CheckMessagePostBond(m); (resp.Error == nil) != tc.checkOK {
				t.Fatalf("check err=%v wantCheckOK=%v", resp.Error, tc.checkOK)
			}
			before := propSnapshot(fs)
			balBefore := balance(t, fs, creator)
			resp := c.DeliverMessagePostBond(m, fee, tc.h)
			if (resp.Error == nil) != tc.wantOK {
				t.Fatalf("deliver err=%v wantOK=%v", resp.Error, tc.wantOK)
			}
			if tc.wantOK {
				wantFee := specBondFee(tc.amount, tc.term-tc.h)
				if got := balance(t, fs, creator); got != balBefore-tc.amount-fee-wantFee {
					t.Fatalf("escrow debit wrong: balance %d want %d", got, balBefore-tc.amount-fee-wantFee)
				}
				if bondFeePaid := func() uint64 { b := &BondRecord{}; _ = Unmarshal(fs.m[string(KeyForBond(1))], b); return b.BondFeePaid }(); bondFeePaid != wantFee {
					t.Fatalf("bond fee paid %d want %d", bondFeePaid, wantFee)
				}
				bond := &BondRecord{}
				if err := Unmarshal(fs.m[string(KeyForBond(1))], bond); err != nil {
					t.Fatal(err)
				}
				wantRaise := tc.raise
				if wantRaise == 0 {
					wantRaise = tc.capAmt
				}
				if bond.Amount != tc.amount || bond.RefundCap != tc.capAmt || bond.RaiseCap != wantRaise ||
					bond.LastHeartbeatHeight != tc.h || bond.PostedHeight != tc.h || bond.TotalDeposits != 0 {
					t.Fatalf("bond record drift: %+v", bond)
				}
			} else if !reflect.DeepEqual(before, propSnapshot(fs)) {
				t.Fatal("rejected post mutated state")
			}
		})
	}
	// Exact-balance edges at fee 10000: balance == B+fee+bondFee passes, one less fails.
	// Bond fees (term 900, tier 1): B=10000 -> 50, 9999 -> 50, 10001 -> 51, 1 -> 1.
	for _, tc := range []struct {
		amount, bal uint64
		wantOK      bool
	}{
		{10000, 20050, true}, {10000, 20049, false},
		{9999, 20049, true}, {9999, 20048, false},
		{10001, 20052, true}, {10001, 20051, false},
		{1, 10002, true}, {1, 10001, false},
	} {
		c, fs := tableBigSetup(t)
		mustOK(t, c.DeliverMessageRegisterCreator(&MessageRegisterCreator{CreatorAddress: creator, Handle: "c"}, fee, 1))
		setBalance(t, fs, creator, tc.bal)
		resp := c.DeliverMessagePostBond(&MessagePostBond{CreatorAddress: creator, Amount: tc.amount, RefundCap: tc.amount, TermEndHeight: 1000, HeartbeatInterval: 100}, 10000, 100)
		if (resp.Error == nil) != tc.wantOK {
			t.Fatalf("post B=%d bal=%d fee=10000 err=%v wantOK=%v", tc.amount, tc.bal, resp.Error, tc.wantOK)
		}
		if tc.wantOK && balance(t, fs, creator) != 0 {
			t.Fatalf("post B=%d bal=%d left %d want 0", tc.amount, tc.bal, balance(t, fs, creator))
		}
	}
	// Unregistered poster and bad-address poster fail without state change.
	c, fs := tableBigSetup(t)
	before := propSnapshot(fs)
	mustErr(t, c.DeliverMessagePostBond(&MessagePostBond{CreatorAddress: alice, Amount: 10, RefundCap: 10, TermEndHeight: 100, HeartbeatInterval: 10}, fee, 1))
	mustErr(t, c.DeliverMessagePostBond(&MessagePostBond{CreatorAddress: creator[:19], Amount: 10, RefundCap: 10, TermEndHeight: 100, HeartbeatInterval: 10}, fee, 1))
	if !reflect.DeepEqual(before, propSnapshot(fs)) {
		t.Fatal("rejected posts mutated state")
	}
}

func TestTableBackAmounts(t *testing.T) {
	// B=10001 C=10000 posted h=100 deadline 200 term 1000.
	single := []struct {
		amount uint64
		wantOK bool
	}{{0, false}, {1, true}, {9999, true}, {10000, true}, {10001, false}, {math.MaxUint64, false}}
	for _, tc := range single {
		c, fs := tableBond(t, 10001, 10000, 1000, 100, 100)
		creatorBefore, aliceBefore, poolBefore := balance(t, fs, creator), balance(t, fs, alice), poolBalance(t, fs)
		kpoolBefore := klesmosPoolHeld(t, fs)
		before := propSnapshot(fs)
		resp := c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: tc.amount}, fee, 150)
		if (resp.Error == nil) != tc.wantOK {
			t.Fatalf("back %d err=%v wantOK=%v", tc.amount, resp.Error, tc.wantOK)
		}
		if tc.wantOK {
			if balance(t, fs, creator) != creatorBefore+tc.amount ||
				balance(t, fs, alice) != aliceBefore-tc.amount-fee-specBackingFee(tc.amount) ||
				poolBalance(t, fs) != poolBefore+fee ||
				klesmosPoolHeld(t, fs) != kpoolBefore+specBackingFee(tc.amount) {
				t.Fatal("back money movement wrong")
			}
			dep := &DepositRecord{}
			if err := Unmarshal(fs.m[string(KeyForDeposit(1, alice))], dep); err != nil || dep.Amount != tc.amount || dep.CoveredAmount != tc.amount {
				t.Fatalf("deposit record %+v err %v", dep, err)
			}
		} else if !reflect.DeepEqual(before, propSnapshot(fs)) {
			t.Fatalf("rejected back %d mutated state", tc.amount)
		}
		if resp := c.CheckMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: tc.amount}); (resp.Error == nil) != (tc.amount > 0) {
			t.Fatalf("check back %d err=%v", tc.amount, resp.Error)
		}
	}
	// Cumulative cap edges, rejected whole.
	c, fs := tableBond(t, 10001, 10000, 1000, 100, 100)
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 9999}, fee, 150))
	before := propSnapshot(fs)
	mustErr(t, c.DeliverMessageBack(&MessageBack{BackerAddress: bobo, BondId: 1, Amount: 2}, fee, 150))
	if !reflect.DeepEqual(before, propSnapshot(fs)) {
		t.Fatal("cap-crossing back partially applied")
	}
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: bobo, BondId: 1, Amount: 1}, fee, 150)) // D = cap exactly
	mustErr(t, c.DeliverMessageBack(&MessageBack{BackerAddress: second, BondId: 1, Amount: 1}, fee, 150))
	// Exact-balance back at fee 10000 incl. 1% backing fee (9999->100, 10000->100, 1->1).
	for _, tc := range []struct {
		amount, bal uint64
		wantOK      bool
	}{{9999, 20099, true}, {9999, 20098, false}, {10000, 20100, true}, {10000, 20099, false}, {1, 10002, true}, {1, 10001, false}} {
		c, fs := tableBond(t, 20000, 10000, 1000, 100, 100)
		setBalance(t, fs, alice, tc.bal)
		resp := c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: tc.amount}, 10000, 150)
		if (resp.Error == nil) != tc.wantOK {
			t.Fatalf("back amount=%d bal=%d fee=10000 err=%v wantOK=%v", tc.amount, tc.bal, resp.Error, tc.wantOK)
		}
		if tc.wantOK && balance(t, fs, alice) != 0 {
			t.Fatalf("back left alice %d want 0", balance(t, fs, alice))
		}
	}
	// Wrong bond ids and self-back.
	c, _ = tableBond(t, 10001, 10000, 1000, 100, 100)
	for _, id := range []uint64{0, 2, math.MaxUint64} {
		mustErr(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: id, Amount: 10}, fee, 150))
	}
	mustErr(t, c.DeliverMessageBack(&MessageBack{BackerAddress: creator, BondId: 1, Amount: 10}, fee, 150))
	mustErr(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice[:19], BondId: 1, Amount: 10}, fee, 150))
}

func TestTableHeightsContract(t *testing.T) {
	// withBond: B=1000 C=800 posted h=100 interval 100 deadline 200 term 1000.
	for _, tc := range []struct {
		h      uint64
		wantOK bool
	}{{99, false}, {100, true}, {199, true}, {200, true}, {201, false}, {1000, false}} {
		c, _ := withBond(t)
		resp := c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 10}, fee, tc.h)
		if (resp.Error == nil) != tc.wantOK {
			t.Fatalf("back h=%d err=%v wantOK=%v", tc.h, resp.Error, tc.wantOK)
		}
		c, _ = withBond(t)
		resp = c.DeliverMessageHeartbeat(&MessageHeartbeat{CreatorAddress: creator, BondId: 1, Proof: "https://example.com/u"}, fee, tc.h)
		// Heartbeat at 1000 is past the 200 deadline, so same table holds.
		if (resp.Error == nil) != tc.wantOK {
			t.Fatalf("heartbeat h=%d err=%v wantOK=%v", tc.h, resp.Error, tc.wantOK)
		}
	}
	for _, tc := range []struct {
		h        uint64
		wantOK   bool
		wantMiss bool
	}{{199, false, false}, {200, false, false}, {201, true, true}, {999, true, true}, {1000, true, true}, {1001, true, true}} {
		c, fs := withBond(t)
		resp := c.DeliverMessageSettle(&MessageSettle{CallerAddress: alice, BondId: 1}, fee, tc.h)
		if (resp.Error == nil) != tc.wantOK {
			t.Fatalf("settle h=%d err=%v wantOK=%v", tc.h, resp.Error, tc.wantOK)
		}
		if tc.wantOK {
			bond := &BondRecord{}
			_ = Unmarshal(fs.m[string(KeyForBond(1))], bond)
			if bond.Missed != tc.wantMiss || !bond.Settled {
				t.Fatalf("settle h=%d settled=%v missed=%v", tc.h, bond.Settled, bond.Missed)
			}
		}
	}
	// Walk to deadline == term (last heartbeat 900).
	walked := func(t *testing.T) (*Contract, *fakeStore) {
		t.Helper()
		c, fs := withBond(t)
		for h := uint64(200); h <= 900; h += 100 {
			mustOK(t, c.DeliverMessageHeartbeat(&MessageHeartbeat{CreatorAddress: creator, BondId: 1, Proof: "https://example.com/u"}, fee, h))
		}
		return c, fs
	}
	for _, h := range []uint64{900, 999, 1000} {
		c, _ := walked(t)
		mustErr(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 10}, fee, h))
	}
	for _, tc := range []struct {
		h      uint64
		wantOK bool
	}{{999, true}, {1000, true}, {1001, false}} {
		c, _ := walked(t)
		resp := c.DeliverMessageHeartbeat(&MessageHeartbeat{CreatorAddress: creator, BondId: 1, Proof: "https://example.com/u"}, fee, tc.h)
		if (resp.Error == nil) != tc.wantOK {
			t.Fatalf("term-edge heartbeat h=%d err=%v wantOK=%v", tc.h, resp.Error, tc.wantOK)
		}
	}
	for _, tc := range []struct {
		h      uint64
		wantOK bool
	}{{999, false}, {1000, false}, {1001, true}} {
		c, fs := walked(t)
		resp := c.DeliverMessageSettle(&MessageSettle{CallerAddress: alice, BondId: 1}, fee, tc.h)
		if (resp.Error == nil) != tc.wantOK {
			t.Fatalf("met settle h=%d err=%v wantOK=%v", tc.h, resp.Error, tc.wantOK)
		}
		if tc.wantOK {
			bond := &BondRecord{}
			_ = Unmarshal(fs.m[string(KeyForBond(1))], bond)
			if bond.Missed {
				t.Fatal("met settle marked missed")
			}
		}
	}
	// Deadline = term-1 (posted 899, interval 100, term 1000).
	c, fs := tableBond(t, 1000, 800, 1000, 100, 899)
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 10}, fee, 999))
	mustErr(t, c.DeliverMessageSettle(&MessageSettle{CallerAddress: alice, BondId: 1}, fee, 999))
	mustOK(t, c.DeliverMessageSettle(&MessageSettle{CallerAddress: alice, BondId: 1}, fee, 1000))
	bond := &BondRecord{}
	_ = Unmarshal(fs.m[string(KeyForBond(1))], bond)
	if !bond.Missed {
		t.Fatal("deadline term-1 settle at term should be missed")
	}
	// Same-height heartbeat repeats; out-of-order fails.
	c, _ = withBond(t)
	mustOK(t, c.DeliverMessageHeartbeat(&MessageHeartbeat{CreatorAddress: creator, BondId: 1, Proof: "https://example.com/u"}, fee, 200))
	mustOK(t, c.DeliverMessageHeartbeat(&MessageHeartbeat{CreatorAddress: creator, BondId: 1, Proof: "https://example.com/u2"}, fee, 200))
	mustErr(t, c.DeliverMessageHeartbeat(&MessageHeartbeat{CreatorAddress: creator, BondId: 1, Proof: "https://example.com/u"}, fee, 199))
	mustErr(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 10}, fee, 199))
}

func TestTableProofContract(t *testing.T) {
	hex := func(n int) string { return strings.Repeat("aF09", n/4+1)[:n] }
	https := func(total int) string { return "https://" + strings.Repeat("x", total-len("https://")) }
	cases := []struct {
		name   string
		proof  string
		wantOK bool
	}{
		{"empty", "", false},
		{"hex 31", hex(31), false},
		{"hex 32", hex(32), true},
		{"hex 128", hex(128), true},
		{"hex 129", hex(129), false},
		{"https bare", "https://", false},
		{"https one char", "https://a", true},
		{"https 512", https(512), true},
		{"https 513", https(513), false},
		{"http", "http://example.com/u", false},
		{"uppercase scheme", "HTTPS://example.com/u", false},
		{"javascript", "javascript:alert(1)", false},
		{"data", "data:text/html,x", false},
		{"html", "<script>alert(1)</script>", false},
		{"space", "https://example.com/a b", false},
		{"newline", "https://example.com/a\nb", false},
		{"angle", "https://example.com/<b>", false},
		{"dquote", `https://example.com/"x"`, false},
		{"squote", "https://example.com/'x'", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, fs := withBond(t)
			m := &MessageHeartbeat{CreatorAddress: creator, BondId: 1, Proof: tc.proof}
			if resp := c.CheckMessageHeartbeat(m); (resp.Error == nil) != tc.wantOK {
				t.Fatalf("check err=%v wantOK=%v", resp.Error, tc.wantOK)
			}
			before := propSnapshot(fs)
			resp := c.DeliverMessageHeartbeat(m, fee, 150)
			if (resp.Error == nil) != tc.wantOK {
				t.Fatalf("deliver err=%v wantOK=%v", resp.Error, tc.wantOK)
			}
			if tc.wantOK {
				bond := &BondRecord{}
				_ = Unmarshal(fs.m[string(KeyForBond(1))], bond)
				if len(bond.Checkins) != 1 || bond.Checkins[0].Proof != tc.proof || bond.Checkins[0].Height != 150 || bond.LastProof != tc.proof {
					t.Fatalf("check-in not stored: %+v", bond.Checkins)
				}
			} else if !reflect.DeepEqual(before, propSnapshot(fs)) {
				t.Fatal("rejected proof mutated state")
			}
		})
	}
	// Multiple check-ins append in height order.
	c, fs := withBond(t)
	for _, h := range []uint64{150, 200, 300} {
		mustOK(t, c.DeliverMessageHeartbeat(&MessageHeartbeat{CreatorAddress: creator, BondId: 1, Proof: "https://example.com/u"}, fee, h))
	}
	bond := &BondRecord{}
	_ = Unmarshal(fs.m[string(KeyForBond(1))], bond)
	if len(bond.Checkins) != 3 || bond.Checkins[2].Height != 300 || bond.LastHeartbeatHeight != 300 {
		t.Fatalf("checkins drift: %+v", bond.Checkins)
	}
}

func TestTableClaimFeeEdges10000(t *testing.T) {
	// Refund vs fee 10000, backer balance set after settle.
	for _, tc := range []struct {
		dep, bal uint64
		wantOK   bool
		wantBal  uint64
	}{
		{9999, 0, false, 0}, {9999, 1, true, 0}, {9999, 10000, true, 9999},
		{10000, 0, true, 0}, {10000, 1, true, 1},
		{10001, 0, true, 1}, {1, 9999, true, 0}, {1, 9998, false, 9998},
	} {
		c, fs := tableBond(t, 20000, 10001, 1000, 100, 100)
		mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: tc.dep}, fee, 150))
		mustOK(t, c.DeliverMessageSettle(&MessageSettle{CallerAddress: bobo, BondId: 1}, fee, 201))
		setBalance(t, fs, alice, tc.bal)
		before := propSnapshot(fs)
		resp := c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: alice, BondId: 1}, 10000, 202)
		if (resp.Error == nil) != tc.wantOK {
			t.Fatalf("claim dep=%d bal=%d fee=10000 err=%v wantOK=%v", tc.dep, tc.bal, resp.Error, tc.wantOK)
		}
		if tc.wantOK {
			if got := balance(t, fs, alice); got != tc.wantBal {
				t.Fatalf("claim dep=%d bal=%d left %d want %d", tc.dep, tc.bal, got, tc.wantBal)
			}
			mustErr(t, c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: alice, BondId: 1}, 10000, 203))
		} else {
			if !reflect.DeepEqual(before, propSnapshot(fs)) {
				t.Fatal("failed claim mutated state / consumed claim")
			}
			setBalance(t, fs, alice, 10000) // top up: claim still there
			mustOK(t, c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: alice, BondId: 1}, 10000, 203))
		}
	}
	// Bond-back payout vs fee 10000 (missed, payout = B - D).
	for _, tc := range []struct {
		bondAmt, dep, bal uint64
		wantOK            bool
		wantBal           uint64
	}{
		{10000, 1, 0, false, 0},        // payout 9999 < fee, empty balance
		{10000, 1, 1, true, 0},         // payout 9999 + 1 = fee
		{10000, 0, 0, true, 0},         // payout 10000 = fee
		{10001, 0, 0, true, 1},         // payout 10001
		{10001, 10001, 10000, true, 0}, // payout 0, fee from balance
		{10001, 10001, 9999, false, 9999},
	} {
		c, fs := tableBond(t, tc.bondAmt, tc.bondAmt, 1000, 100, 100)
		if tc.dep > 0 {
			mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: tc.dep}, fee, 150))
		}
		mustOK(t, c.DeliverMessageSettle(&MessageSettle{CallerAddress: bobo, BondId: 1}, fee, 201))
		setBalance(t, fs, creator, tc.bal)
		before := propSnapshot(fs)
		resp := c.DeliverMessageClaimBondBack(&MessageClaimBondBack{CreatorAddress: creator, BondId: 1}, 10000, 202)
		if (resp.Error == nil) != tc.wantOK {
			t.Fatalf("bondback B=%d dep=%d bal=%d fee=10000 err=%v wantOK=%v", tc.bondAmt, tc.dep, tc.bal, resp.Error, tc.wantOK)
		}
		if tc.wantOK {
			if got := balance(t, fs, creator); got != tc.wantBal {
				t.Fatalf("bondback B=%d dep=%d bal=%d left %d want %d", tc.bondAmt, tc.dep, tc.bal, got, tc.wantBal)
			}
			mustErr(t, c.DeliverMessageClaimBondBack(&MessageClaimBondBack{CreatorAddress: creator, BondId: 1}, 10000, 203))
		} else if !reflect.DeepEqual(before, propSnapshot(fs)) {
			t.Fatal("failed bond back mutated state / consumed return")
		}
	}
}

func TestTableRejectedOpsLeaveStateUnchanged(t *testing.T) {
	c, fs := withBond(t)
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 300}, fee, 150))
	rejected := []struct {
		name string
		call func() *PluginDeliverResponse
	}{
		{"duplicate register", func() *PluginDeliverResponse {
			return c.DeliverMessageRegisterCreator(&MessageRegisterCreator{CreatorAddress: creator, Handle: "again"}, fee, 151)
		}},
		{"register profile too long", func() *PluginDeliverResponse {
			return c.DeliverMessageRegisterCreator(&MessageRegisterCreator{CreatorAddress: bobo, Handle: "b", ProfileHash: make([]byte, 65)}, fee, 151)
		}},
		{"post cap over bond", func() *PluginDeliverResponse {
			return c.DeliverMessagePostBond(&MessagePostBond{CreatorAddress: creator, Amount: 10, RefundCap: 11, TermEndHeight: 1000, HeartbeatInterval: 100}, fee, 151)
		}},
		{"post raise mismatch", func() *PluginDeliverResponse {
			return c.DeliverMessagePostBond(&MessagePostBond{CreatorAddress: creator, Amount: 1000, RefundCap: 250, RaiseCap: 1000, TermEndHeight: 1000, HeartbeatInterval: 100}, fee, 151)
		}},
		{"back zero", func() *PluginDeliverResponse {
			return c.DeliverMessageBack(&MessageBack{BackerAddress: bobo, BondId: 1, Amount: 0}, fee, 151)
		}},
		{"back self", func() *PluginDeliverResponse {
			return c.DeliverMessageBack(&MessageBack{BackerAddress: creator, BondId: 1, Amount: 10}, fee, 151)
		}},
		{"back cap crossing", func() *PluginDeliverResponse {
			return c.DeliverMessageBack(&MessageBack{BackerAddress: bobo, BondId: 1, Amount: 501}, fee, 151)
		}},
		{"back maxuint", func() *PluginDeliverResponse {
			return c.DeliverMessageBack(&MessageBack{BackerAddress: bobo, BondId: 1, Amount: math.MaxUint64}, fee, 151)
		}},
		{"back late", func() *PluginDeliverResponse {
			return c.DeliverMessageBack(&MessageBack{BackerAddress: bobo, BondId: 1, Amount: 10}, fee, 201)
		}},
		{"back bad addr", func() *PluginDeliverResponse {
			return c.DeliverMessageBack(&MessageBack{BackerAddress: bobo[:19], BondId: 1, Amount: 10}, fee, 151)
		}},
		{"heartbeat stranger", func() *PluginDeliverResponse {
			return c.DeliverMessageHeartbeat(&MessageHeartbeat{CreatorAddress: alice, BondId: 1, Proof: "https://example.com/u"}, fee, 151)
		}},
		{"heartbeat bad proof", func() *PluginDeliverResponse {
			return c.DeliverMessageHeartbeat(&MessageHeartbeat{CreatorAddress: creator, BondId: 1, Proof: "javascript:alert(1)"}, fee, 151)
		}},
		{"heartbeat late", func() *PluginDeliverResponse {
			return c.DeliverMessageHeartbeat(&MessageHeartbeat{CreatorAddress: creator, BondId: 1, Proof: "https://example.com/u"}, fee, 201)
		}},
		{"heartbeat bad addr", func() *PluginDeliverResponse {
			return c.DeliverMessageHeartbeat(&MessageHeartbeat{CreatorAddress: creator[:19], BondId: 1, Proof: "https://example.com/u"}, fee, 151)
		}},
		{"settle early", func() *PluginDeliverResponse {
			return c.DeliverMessageSettle(&MessageSettle{CallerAddress: alice, BondId: 1}, fee, 200)
		}},
		{"settle bad addr zero fee", func() *PluginDeliverResponse {
			return c.DeliverMessageSettle(&MessageSettle{CallerAddress: alice[:19], BondId: 1}, 0, 201)
		}},
		{"settle missing bond", func() *PluginDeliverResponse {
			return c.DeliverMessageSettle(&MessageSettle{CallerAddress: alice, BondId: 99}, fee, 201)
		}},
		{"claim refund before settle", func() *PluginDeliverResponse {
			return c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: alice, BondId: 1}, fee, 151)
		}},
		{"claim bond back before settle", func() *PluginDeliverResponse {
			return c.DeliverMessageClaimBondBack(&MessageClaimBondBack{CreatorAddress: creator, BondId: 1}, fee, 151)
		}},
	}
	for _, tc := range rejected {
		before := propSnapshot(fs)
		mustErr(t, tc.call())
		if !reflect.DeepEqual(before, propSnapshot(fs)) {
			t.Fatalf("rejected %s mutated state", tc.name)
		}
	}
	// Settle missed, then claim-side rejections.
	mustOK(t, c.DeliverMessageSettle(&MessageSettle{CallerAddress: alice, BondId: 1}, fee, 201))
	for _, tc := range []struct {
		name string
		call func() *PluginDeliverResponse
	}{
		{"second settle", func() *PluginDeliverResponse {
			return c.DeliverMessageSettle(&MessageSettle{CallerAddress: alice, BondId: 1}, fee, 202)
		}},
		{"claim other backer", func() *PluginDeliverResponse {
			return c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: bobo, BondId: 1}, fee, 202)
		}},
		{"claim bad addr", func() *PluginDeliverResponse {
			return c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: alice[:19], BondId: 1}, fee, 202)
		}},
		{"bond back wrong caller", func() *PluginDeliverResponse {
			return c.DeliverMessageClaimBondBack(&MessageClaimBondBack{CreatorAddress: alice, BondId: 1}, fee, 202)
		}},
		{"back after settle", func() *PluginDeliverResponse {
			return c.DeliverMessageBack(&MessageBack{BackerAddress: bobo, BondId: 1, Amount: 10}, fee, 150)
		}},
		{"heartbeat after settle", func() *PluginDeliverResponse {
			return c.DeliverMessageHeartbeat(&MessageHeartbeat{CreatorAddress: creator, BondId: 1, Proof: "https://example.com/u"}, fee, 150)
		}},
	} {
		before := propSnapshot(fs)
		mustErr(t, tc.call())
		if !reflect.DeepEqual(before, propSnapshot(fs)) {
			t.Fatalf("rejected %s mutated state", tc.name)
		}
	}
	mustOK(t, c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: alice, BondId: 1}, fee, 202))
	before := propSnapshot(fs)
	mustErr(t, c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: alice, BondId: 1}, fee, 203))
	if !reflect.DeepEqual(before, propSnapshot(fs)) {
		t.Fatal("double claim mutated state")
	}
}

func TestTableOverflowGuards(t *testing.T) {
	// Fee pool near maxuint: fee that would wrap the pool is rejected whole.
	c, fs := withBond(t)
	tableSetPool(t, fs, math.MaxUint64-5)
	before := propSnapshot(fs)
	mustErr(t, c.DeliverMessageHeartbeat(&MessageHeartbeat{CreatorAddress: creator, BondId: 1, Proof: "https://example.com/u"}, fee, 150))
	if !reflect.DeepEqual(before, propSnapshot(fs)) {
		t.Fatal("pool-overflow heartbeat mutated state")
	}
	tableSetPool(t, fs, math.MaxUint64-fee) // exactly fits
	mustOK(t, c.DeliverMessageHeartbeat(&MessageHeartbeat{CreatorAddress: creator, BondId: 1, Proof: "https://example.com/u"}, fee, 150))
	if got := poolBalance(t, fs); got != math.MaxUint64 {
		t.Fatalf("pool %d want maxuint", got)
	}
	mustErr(t, c.DeliverMessageHeartbeat(&MessageHeartbeat{CreatorAddress: creator, BondId: 1, Proof: "https://example.com/u"}, fee, 160))

	// Claim payout that would wrap the backer balance: rejected, not consumed.
	c, fs = withBond(t)
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 100}, fee, 150))
	mustOK(t, c.DeliverMessageSettle(&MessageSettle{CallerAddress: bobo, BondId: 1}, fee, 201))
	setBalance(t, fs, alice, math.MaxUint64-50)
	before = propSnapshot(fs)
	mustErr(t, c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: alice, BondId: 1}, fee, 202))
	if !reflect.DeepEqual(before, propSnapshot(fs)) {
		t.Fatal("overflow claim mutated state")
	}
	setBalance(t, fs, alice, 0)
	mustOK(t, c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: alice, BondId: 1}, fee, 202))
	if got := balance(t, fs, alice); got != 100-fee {
		t.Fatalf("claim after overflow rejection balance %d want %d", got, 100-fee)
	}

	// Bond-back payout wrapping creator balance.
	setBalance(t, fs, creator, math.MaxUint64-50) // payout would be 900
	before = propSnapshot(fs)
	mustErr(t, c.DeliverMessageClaimBondBack(&MessageClaimBondBack{CreatorAddress: creator, BondId: 1}, fee, 203))
	if !reflect.DeepEqual(before, propSnapshot(fs)) {
		t.Fatal("overflow bond back mutated state")
	}

	// Back paying a creator whose balance would wrap.
	c, fs = withBond(t)
	setBalance(t, fs, creator, math.MaxUint64-50)
	before = propSnapshot(fs)
	mustErr(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 100}, fee, 150))
	if !reflect.DeepEqual(before, propSnapshot(fs)) {
		t.Fatal("creator-overflow back mutated state")
	}
	setBalance(t, fs, creator, math.MaxUint64-100) // exactly fits
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 100}, fee, 150))
	if got := balance(t, fs, creator); got != math.MaxUint64 {
		t.Fatalf("creator balance %d want maxuint", got)
	}
}

func TestTableMultipleBondsIsolation(t *testing.T) {
	c, fs := tableBigSetup(t)
	initial := totalAll(t, fs)
	mustOK(t, c.DeliverMessageRegisterCreator(&MessageRegisterCreator{CreatorAddress: creator, Handle: "creator"}, fee, 100))
	mustOK(t, c.DeliverMessageRegisterCreator(&MessageRegisterCreator{CreatorAddress: alice, Handle: "alice"}, fee, 100))
	mustOK(t, c.DeliverMessagePostBond(&MessagePostBond{CreatorAddress: creator, Amount: 1000, RefundCap: 800, TermEndHeight: 1000, HeartbeatInterval: 100}, fee, 100)) // id 1
	mustOK(t, c.DeliverMessagePostBond(&MessagePostBond{CreatorAddress: alice, Amount: 2000, RefundCap: 500, TermEndHeight: 1000, HeartbeatInterval: 100}, fee, 100))   // id 2
	// Deposits are per-bond; same backer on both.
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: bobo, BondId: 1, Amount: 300}, fee, 150))
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: bobo, BondId: 2, Amount: 200}, fee, 150))
	mustErr(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 2, Amount: 10}, fee, 150)) // self on bond 2
	// Bond 1 misses; bond 2 keeps checking in.
	mustOK(t, c.DeliverMessageHeartbeat(&MessageHeartbeat{CreatorAddress: alice, BondId: 2, Proof: "https://example.com/u"}, fee, 200))
	mustOK(t, c.DeliverMessageSettle(&MessageSettle{CallerAddress: bobo, BondId: 1}, fee, 201))
	mustErr(t, c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: bobo, BondId: 2}, fee, 202)) // bond 2 not settled
	b0 := balance(t, fs, bobo)
	mustOK(t, c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: bobo, BondId: 1}, fee, 202))
	if got := balance(t, fs, bobo); got != b0+300-fee {
		t.Fatalf("bond1 refund balance %d want %d", got, b0+300-fee)
	}
	c0 := balance(t, fs, creator)
	mustOK(t, c.DeliverMessageClaimBondBack(&MessageClaimBondBack{CreatorAddress: creator, BondId: 1}, fee, 203))
	if got := balance(t, fs, creator); got != c0+700-fee {
		t.Fatalf("bond1 bond back %d want %d", got, c0+700-fee)
	}
	// Bond 2 still live: heartbeat + back after bond 1 fully drained.
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: second, BondId: 2, Amount: 100}, fee, 250))
	for h := uint64(300); h <= 1000; h += 100 {
		mustOK(t, c.DeliverMessageHeartbeat(&MessageHeartbeat{CreatorAddress: alice, BondId: 2, Proof: "https://example.com/u"}, fee, h))
	}
	mustOK(t, c.DeliverMessageSettle(&MessageSettle{CallerAddress: bobo, BondId: 2}, fee, 1001))
	mustErr(t, c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: bobo, BondId: 2}, fee, 1002))
	a0 := balance(t, fs, alice)
	mustOK(t, c.DeliverMessageClaimBondBack(&MessageClaimBondBack{CreatorAddress: alice, BondId: 2}, fee, 1002))
	if got := balance(t, fs, alice); got != a0+2000-fee {
		t.Fatalf("bond2 full bond back %d want %d", got, a0+2000-fee)
	}
	// Conservation: balances + pool == initial (escrow fully drained).
	if got := totalAll(t, fs); got != initial {
		t.Fatalf("conservation: total %d want initial %d", got, initial)
	}
	// Next bond gets id 3.
	mustOK(t, c.DeliverMessagePostBond(&MessagePostBond{CreatorAddress: creator, Amount: 10, RefundCap: 10, TermEndHeight: 2000, HeartbeatInterval: 100}, fee, 1100))
	if _, ok := fs.m[string(KeyForBond(3))]; !ok {
		t.Fatal("third bond not stored under id 3")
	}
}

func TestTableLegacyRaiseCapZeroBond(t *testing.T) {
	// A stored bond with RaiseCap 0 (pre-field record) enforces cap = C.
	c, fs := tableBigSetup(t)
	raw, err := Marshal(&BondRecord{Id: 7, CreatorAddress: creator, Amount: 1000, RefundCap: 800, RaiseCap: 0,
		TermEndHeight: 1000, HeartbeatInterval: 100, LastHeartbeatHeight: 100, PostedHeight: 100})
	if err != nil {
		t.Fatal(err)
	}
	fs.m[string(KeyForBond(7))] = raw
	mustErr(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 7, Amount: 801}, fee, 150))
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 7, Amount: 800}, fee, 150))
	mustErr(t, c.DeliverMessageBack(&MessageBack{BackerAddress: bobo, BondId: 7, Amount: 1}, fee, 150))
	mustOK(t, c.DeliverMessageSettle(&MessageSettle{CallerAddress: alice, BondId: 7}, fee, 201))
	a0 := balance(t, fs, alice)
	mustOK(t, c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: alice, BondId: 7}, fee, 202))
	if got := balance(t, fs, alice); got != a0+800-fee {
		t.Fatalf("legacy bond refund %d want %d", got, a0+800-fee)
	}
}

func TestTableCheckAddressGuards(t *testing.T) {
	c, _ := setup(t)
	bad := creator[:19]
	checks := []struct {
		name string
		resp *PluginCheckResponse
	}{
		{"register bad addr", c.CheckMessageRegisterCreator(&MessageRegisterCreator{CreatorAddress: bad, Handle: "c"})},
		{"post bad addr", c.CheckMessagePostBond(&MessagePostBond{CreatorAddress: bad, Amount: 10, RefundCap: 10, TermEndHeight: 100, HeartbeatInterval: 10})},
		{"back bad addr", c.CheckMessageBack(&MessageBack{BackerAddress: bad, BondId: 1, Amount: 10})},
		{"back zero amount", c.CheckMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 0})},
		{"heartbeat bad addr", c.CheckMessageHeartbeat(&MessageHeartbeat{CreatorAddress: bad, BondId: 1, Proof: "https://example.com/u"})},
		{"settle bad addr", c.CheckMessageSettle(&MessageSettle{CallerAddress: bad, BondId: 1})},
		{"claim refund bad addr", c.CheckMessageClaimRefund(&MessageClaimRefund{BackerAddress: bad, BondId: 1})},
		{"claim bond back bad addr", c.CheckMessageClaimBondBack(&MessageClaimBondBack{CreatorAddress: bad, BondId: 1})},
	}
	for _, tc := range checks {
		if tc.resp.Error == nil {
			t.Fatalf("%s passed check", tc.name)
		}
	}
	good := []struct {
		name string
		resp *PluginCheckResponse
	}{
		{"settle good addr", c.CheckMessageSettle(&MessageSettle{CallerAddress: alice, BondId: 1})},
		{"claim refund good addr", c.CheckMessageClaimRefund(&MessageClaimRefund{BackerAddress: alice, BondId: 1})},
		{"claim bond back good addr", c.CheckMessageClaimBondBack(&MessageClaimBondBack{CreatorAddress: creator, BondId: 1})},
	}
	for _, tc := range good {
		if tc.resp.Error != nil {
			t.Fatalf("%s failed check: %v", tc.name, tc.resp.Error)
		}
	}
}
