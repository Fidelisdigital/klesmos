package engine

import "testing"

func bond(t *testing.T) *Bond {
	t.Helper()
	b, err := NewBond("creator", 1000, 800, 100, 1000, 100)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestMissedWindowProRataRefundOnce(t *testing.T) {
	b := bond(t)
	if err := b.Back("alice", 300, 150); err != nil {
		t.Fatal(err)
	}
	if err := b.Back("bob", 100, 150); err != nil {
		t.Fatal(err)
	}
	if err := b.Settle(201); err != nil {
		t.Fatal(err)
	}
	if !b.Missed {
		t.Fatal("expected missed")
	}
	got, err := b.ClaimRefund("alice")
	if err != nil || got != 300 {
		t.Fatalf("alice got %d err %v, want full deposit 300", got, err)
	}
	got, err = b.ClaimRefund("bob")
	if err != nil || got != 100 {
		t.Fatalf("bob got %d err %v", got, err)
	}
	if _, err := b.ClaimRefund("alice"); err == nil {
		t.Fatal("double claim allowed")
	}
	if got, err := b.ClaimBondBack("creator"); err != nil || got != 600 {
		t.Fatalf("unused bond got %d err %v want 600", got, err)
	}
}

func TestHeartbeatKeepsBondAndTermReturns(t *testing.T) {
	b := bond(t)
	for h := uint64(200); h < 1000; h += 100 {
		if err := b.Heartbeat("creator", h); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.Heartbeat("creator", 1000); err != nil {
		t.Fatal(err)
	}
	if err := b.Settle(1000); err == nil {
		t.Fatal("met settle at term end allowed, spec requires past term end")
	}
	if err := b.Settle(1001); err != nil {
		t.Fatal(err)
	}
	if b.Missed {
		t.Fatal("should not be missed")
	}
	got, err := b.ClaimBondBack("creator")
	if err != nil || got != 1000 {
		t.Fatalf("got %d err %v", got, err)
	}
}

func TestExploitsBlocked(t *testing.T) {
	b := bond(t)
	if err := b.Back("creator", 10, 150); err == nil {
		t.Fatal("self backing allowed")
	}
	if err := b.Heartbeat("stranger", 150); err == nil {
		t.Fatal("stranger heartbeat allowed")
	}
	if err := b.Settle(150); err == nil {
		t.Fatal("early settle allowed")
	}
	if err := b.Heartbeat("creator", 201); err == nil {
		t.Fatal("late heartbeat revived bond")
	}
	if _, err := NewBond("c", 100, 101, 0, 10, 5); err == nil {
		t.Fatal("cap above bond allowed")
	}
}

func TestCapAndTimingEdges(t *testing.T) {
	b := bond(t)
	if err := b.Back("alice", 800, 150); err != nil {
		t.Fatal(err)
	}
	if err := b.Back("creator-second-wallet", 1, 150); err == nil {
		t.Fatal("deposit over cap allowed")
	}
	b2 := bond(t)
	if err := b2.Back("late", 10, 201); err == nil {
		t.Fatal("back after missed deadline allowed")
	}
	if err := b2.Heartbeat("creator", 200); err != nil {
		t.Fatal("heartbeat at deadline should pass", err)
	}
	b3 := bond(t)
	if err := b3.Settle(1000); err != nil {
		t.Fatal(err)
	}
	if !b3.Missed {
		t.Fatal("settle at term end missed earlier interval")
	}
}

func TestOverflowAndOutOfOrderBlocked(t *testing.T) {
	b := bond(t)
	if err := b.Back("alice", ^uint64(0), 150); err == nil {
		t.Fatal("overflow deposit allowed")
	}
	if err := b.Back("alice", 10, 99); err == nil {
		t.Fatal("back before bond start allowed")
	}
	if err := b.Heartbeat("creator", 99); err == nil {
		t.Fatal("out-of-order heartbeat allowed")
	}
	b2 := bond(t)
	for h := uint64(200); h <= 1000; h += 100 {
		if err := b2.Heartbeat("creator", h); err != nil {
			t.Fatal(err)
		}
	}
	if err := b2.Heartbeat("creator", 1001); err == nil {
		t.Fatal("heartbeat after term end allowed")
	}
	if _, err := NewBond("c", 100, 100, ^uint64(0)-5, ^uint64(0), 10); err == nil {
		t.Fatal("deadline overflow bond allowed")
	}
}

func TestPartialCoverageEngineRejected(t *testing.T) {
	for _, r := range []uint64{200, 1000} {
		if _, err := NewBondRaise("creator", 250, 250, r, 100, 1000, 100); err == nil {
			t.Fatalf("partial R=%d allowed", r)
		}
	}
	b, err := NewBondRaise("creator", 250, 250, 250, 100, 1000, 100)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Back("alice", 250, 150); err != nil {
		t.Fatal(err)
	}
	if err := b.Back("bobo", 1, 151); err == nil {
		t.Fatal("cap+1 allowed")
	}
}
func TestHeartbeatProofEngine(t *testing.T) {
	b := bond(t)
	if err := b.HeartbeatProof("creator", 150, "https://example.com/u1"); err != nil {
		t.Fatal(err)
	}
	if len(b.Checkins) != 1 || b.Checkins[0].Proof == "" {
		t.Fatal("checkin not stored")
	}
	for _, bad := range []string{"", "javascript:alert(1)", "<b>x</b>"} {
		if err := b.HeartbeatProof("creator", 160, bad); err == nil {
			t.Fatalf("bad proof allowed %q", bad)
		}
	}
}
