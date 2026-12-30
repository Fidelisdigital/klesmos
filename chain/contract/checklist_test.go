package contract

import (
	"math"
	"testing"
)

// Pre-submission checklist tests: money accounting, edges, timing.

func poolBalance(t *testing.T, fs *fakeStore) uint64 {
	t.Helper()
	pool := &Pool{}
	if err := Unmarshal(fs.m[string(KeyForFeePool(1))], pool); err != nil {
		t.Fatal(err)
	}
	return pool.Amount
}
func setBalance(t *testing.T, fs *fakeStore, a []byte, amt uint64) {
	t.Helper()
	raw, err := Marshal(&Account{Address: a, Amount: amt})
	if err != nil {
		t.Fatal(err)
	}
	fs.m[string(KeyForAccount(a))] = raw
}

// klesmosPoolHeld is the protocol fee pool balance held for stakers.
func klesmosPoolHeld(t *testing.T, fs *fakeStore) uint64 {
	t.Helper()
	pool := &FeePoolRecord{}
	if raw, ok := fs.m[string(KeyForKlesmosFeePool())]; ok {
		if err := Unmarshal(raw, pool); err != nil {
			t.Fatal(err)
		}
	}
	return pool.FeesIn - pool.RewardsClaimed
}
func totalAll(t *testing.T, fs *fakeStore) uint64 {
	t.Helper()
	return balance(t, fs, creator) + balance(t, fs, alice) + balance(t, fs, bobo) + balance(t, fs, second) + poolBalance(t, fs) + klesmosPoolHeld(t, fs)
}

// Met and missed: every unit accounted (balances + fee pool + escrowed bond).
func TestChecklistMoneyAccountingMetAndMissed(t *testing.T) {
	// missed: escrow 1000, deposits 500, refunds 500, unused 500 back
	c, fs := withBond(t)
	start := totalAll(t, fs) + 1000 // + escrowed bond
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 300}, fee, 150))
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: bobo, BondId: 1, Amount: 200}, fee, 150))
	mustOK(t, c.DeliverMessageSettle(&MessageSettle{CallerAddress: alice, BondId: 1}, fee, 201))
	mustOK(t, c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: alice, BondId: 1}, fee, 202))
	mustOK(t, c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: bobo, BondId: 1}, fee, 202))
	mustOK(t, c.DeliverMessageClaimBondBack(&MessageClaimBondBack{CreatorAddress: creator, BondId: 1}, fee, 203))
	if got := totalAll(t, fs); got != start {
		t.Fatalf("missed accounting: total %d want %d (fees must land in pool)", got, start)
	}
	// met: creator keeps deposits, full bond back, backer gets nothing
	c, fs = withBond(t)
	start = totalAll(t, fs) + 1000
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 300}, fee, 150))
	for h := uint64(200); h <= 1000; h += 100 {
		mustOK(t, c.DeliverMessageHeartbeat(&MessageHeartbeat{CreatorAddress: creator, BondId: 1, Proof: "https://example.com/u"}, fee, h))
	}
	mustOK(t, c.DeliverMessageSettle(&MessageSettle{CallerAddress: alice, BondId: 1}, fee, 1001))
	mustErr(t, c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: alice, BondId: 1}, fee, 1002))
	mustOK(t, c.DeliverMessageClaimBondBack(&MessageClaimBondBack{CreatorAddress: creator, BondId: 1}, fee, 1002))
	if got := totalAll(t, fs); got != start {
		t.Fatalf("met accounting: total %d want %d", got, start)
	}
}

func TestChecklistCapZeroHuge(t *testing.T) {
	c, fs := withBond(t) // cap 800
	mustErr(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 0}, fee, 150))
	if r := c.CheckMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 0}); r.Error == nil {
		t.Fatal("zero back passed check")
	}
	mustErr(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: math.MaxUint64}, fee, 150))
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 800}, fee, 150)) // exact cap
	mustErr(t, c.DeliverMessageBack(&MessageBack{BackerAddress: bobo, BondId: 1, Amount: 1}, fee, 150))   // cap+1
	if balance(t, fs, bobo) != 10000 {
		t.Fatal("rejected cap+1 charged bobo")
	}
	// huge bond / overflow amounts rejected, no wraparound
	c2, _ := setup(t)
	mustOK(t, c2.DeliverMessageRegisterCreator(&MessageRegisterCreator{CreatorAddress: creator, Handle: "c"}, fee, 1))
	mustErr(t, c2.DeliverMessagePostBond(&MessagePostBond{CreatorAddress: creator, Amount: math.MaxUint64, RefundCap: math.MaxUint64, TermEndHeight: 100, HeartbeatInterval: 10}, fee, 1))
	mustErr(t, c2.DeliverMessagePostBond(&MessagePostBond{CreatorAddress: creator, Amount: 0, RefundCap: 0, TermEndHeight: 100, HeartbeatInterval: 10}, fee, 1))
}

func TestChecklistClaimOtherAndBondBackOrder(t *testing.T) {
	for _, bondBackFirst := range []bool{true, false} {
		c, fs := withBond(t)
		mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 300}, fee, 150))
		mustOK(t, c.DeliverMessageSettle(&MessageSettle{CallerAddress: alice, BondId: 1}, fee, 201))
		mustErr(t, c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: bobo, BondId: 1}, fee, 202)) // other's refund
		mustErr(t, c.DeliverMessageClaimBondBack(&MessageClaimBondBack{CreatorAddress: alice, BondId: 1}, fee, 202))
		claim := func() {
			a0 := balance(t, fs, alice)
			mustOK(t, c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: alice, BondId: 1}, fee, 203))
			if balance(t, fs, alice)-a0 != 300-fee {
				t.Fatal("refund wrong regardless of order")
			}
		}
		bondBack := func() {
			c0 := balance(t, fs, creator)
			mustOK(t, c.DeliverMessageClaimBondBack(&MessageClaimBondBack{CreatorAddress: creator, BondId: 1}, fee, 203))
			if balance(t, fs, creator)-c0 != 700-fee { // B - totalCovered, reserved either way
				t.Fatal("bond back wrong regardless of order")
			}
		}
		if bondBackFirst {
			bondBack()
			claim()
		} else {
			claim()
			bondBack()
		}
	}
}

// Creator backs own bond from second wallet, misses: combined creator+second
// must not gain versus never backing (they lose fees only).
func TestChecklistSelfBackSecondWalletNoGain(t *testing.T) {
	c, fs := withBond(t)
	before := balance(t, fs, creator) + balance(t, fs, second)
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: second, BondId: 1, Amount: 800}, fee, 150))
	mustOK(t, c.DeliverMessageSettle(&MessageSettle{CallerAddress: second, BondId: 1}, fee, 201))
	mustOK(t, c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: second, BondId: 1}, fee, 202))
	mustOK(t, c.DeliverMessageClaimBondBack(&MessageClaimBondBack{CreatorAddress: creator, BondId: 1}, fee, 203))
	after := balance(t, fs, creator) + balance(t, fs, second)
	// 4 network fees paid (back, settle, claim, bond back) plus the 1%
	// backing protocol fee (8 on 800, not refunded); bond escrow 1000
	// returned as 800 refund + 200 unused. Deposits cancel. No profit.
	if after != before+1000-4*fee-8 {
		t.Fatalf("self-back cycle created value: before %d after %d", before, after)
	}
}

// Claim with balance below fee, and refund smaller than fee.
func TestChecklistClaimFeeEdges(t *testing.T) {
	c, fs := withBond(t)
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 5}, fee, 150)) // refund 5 < fee 10
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: bobo, BondId: 1, Amount: 300}, fee, 150))
	mustOK(t, c.DeliverMessageSettle(&MessageSettle{CallerAddress: bobo, BondId: 1}, fee, 201))
	setBalance(t, fs, alice, 100) // can cover fee, refund 5 < fee 10: net -5, disclosed
	mustOK(t, c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: alice, BondId: 1}, fee, 202))
	if got := balance(t, fs, alice); got != 95 {
		t.Fatalf("small refund claim balance %d want 95", got)
	}
	setBalance(t, fs, bobo, 0) // balance below fee: fee taken from refund
	mustOK(t, c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: bobo, BondId: 1}, fee, 202))
	if got := balance(t, fs, bobo); got != 290 {
		t.Fatalf("low-balance claim %d want 290", got)
	}
	// balance+refund below fee: fails cleanly, claim not consumed
	c2, fs2 := withBond(t)
	mustOK(t, c2.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 5}, fee, 150))
	mustOK(t, c2.DeliverMessageSettle(&MessageSettle{CallerAddress: alice, BondId: 1}, fee, 201))
	setBalance(t, fs2, alice, 0)
	mustErr(t, c2.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: alice, BondId: 1}, fee, 202))
	setBalance(t, fs2, alice, 100) // top up: claim still available
	mustOK(t, c2.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: alice, BondId: 1}, fee, 203))
}

func TestChecklistTimingBeforeOnAfterDeadline(t *testing.T) {
	// bond posted h100, interval 100, deadline 200, term 1000
	c, _ := withBond(t)
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 10}, fee, 199))  // before
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 10}, fee, 200))  // on deadline
	mustErr(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 10}, fee, 201)) // after
	c2, _ := withBond(t)
	mustOK(t, c2.DeliverMessageHeartbeat(&MessageHeartbeat{CreatorAddress: creator, BondId: 1, Proof: "https://example.com/u"}, fee, 199))
	c3, _ := withBond(t)
	mustOK(t, c3.DeliverMessageHeartbeat(&MessageHeartbeat{CreatorAddress: creator, BondId: 1, Proof: "https://example.com/u"}, fee, 200)) // on deadline
	mustErr(t, c3.DeliverMessageHeartbeat(&MessageHeartbeat{CreatorAddress: creator, BondId: 1, Proof: "https://example.com/u"}, fee, 301))
	c4, _ := withBond(t)
	mustErr(t, c4.DeliverMessageHeartbeat(&MessageHeartbeat{CreatorAddress: creator, BondId: 1, Proof: "https://example.com/u"}, fee, 201)) // after, no revival
}
