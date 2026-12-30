package engine

import (
	"math"
	"strings"
	"testing"
)

// Table edges: amounts 0/1/9999/10000/10001/cap/cap+1/maxuint, heights
// deadline-1/on/+1 and term-1/on/+1, proof lengths and schemes.

func TestTableNewBondAmounts(t *testing.T) {
	cases := []struct {
		name      string
		creator   string
		amount    uint64
		refundCap uint64
		raiseCap  uint64
		start     uint64
		term      uint64
		interval  uint64
		wantOK    bool
	}{
		{"zero bond", "c", 0, 0, 0, 100, 1000, 100, false},
		{"zero cap", "c", 1000, 0, 0, 100, 1000, 100, false},
		{"one one", "c", 1, 1, 1, 100, 1000, 100, true},
		{"cap equals bond 10000", "c", 10000, 10000, 10000, 100, 1000, 100, true},
		{"9999 of 10000", "c", 10000, 9999, 9999, 100, 1000, 100, true},
		{"10001 cap over 10000 bond", "c", 10000, 10001, 10001, 100, 1000, 100, false},
		{"cap plus one", "c", 1000, 1001, 1001, 100, 1000, 100, false},
		{"raise below cap", "c", 10000, 10000, 9999, 100, 1000, 100, false},
		{"raise above cap", "c", 10000, 10000, 10001, 100, 1000, 100, false},
		{"raise zero engine strict", "c", 10000, 10000, 0, 100, 1000, 100, false},
		{"raise maxuint", "c", 10000, 10000, math.MaxUint64, 100, 1000, 100, false},
		{"maxuint bond and cap", "c", math.MaxUint64, math.MaxUint64, math.MaxUint64, 100, 1000, 100, true},
		{"empty creator", "", 1000, 800, 800, 100, 1000, 100, false},
		{"zero interval", "c", 1000, 800, 800, 100, 1000, 0, false},
		{"term equals start", "c", 1000, 800, 800, 100, 100, 100, false},
		{"term before start", "c", 1000, 800, 800, 100, 99, 100, false},
		{"term start plus one", "c", 1000, 800, 800, 100, 101, 100, true},
		{"start zero", "c", 1000, 800, 800, 0, 1000, 100, true},
		{"deadline exactly maxuint", "c", 1000, 800, 800, math.MaxUint64 - 10, math.MaxUint64, 10, true},
		{"deadline past maxuint", "c", 1000, 800, 800, math.MaxUint64 - 9, math.MaxUint64, 10, false},
		{"interval maxuint start zero", "c", 1000, 800, 800, 0, math.MaxUint64, math.MaxUint64, true},
		{"interval maxuint start one", "c", 1000, 800, 800, 1, math.MaxUint64, math.MaxUint64, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b, err := NewBondRaise(tc.creator, tc.amount, tc.refundCap, tc.raiseCap, tc.start, tc.term, tc.interval)
			if (err == nil) != tc.wantOK {
				t.Fatalf("err=%v wantOK=%v", err, tc.wantOK)
			}
			if tc.wantOK && (b.Amount != tc.amount || b.RefundCap != tc.refundCap || b.LastHeartbeat != tc.start) {
				t.Fatalf("bond fields wrong: %+v", b)
			}
		})
	}
}

func TestTableBackAmountsCap10000(t *testing.T) {
	// B=10001, C=10000, posted h=100, deadline 200, term 1000.
	fresh := func(t *testing.T) *Bond {
		t.Helper()
		b, err := NewBond("creator", 10001, 10000, 100, 1000, 100)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	single := []struct {
		amount uint64
		wantOK bool
	}{
		{0, false}, {1, true}, {9999, true}, {10000, true},
		{10001, false}, // cap+1 in one deposit, rejected whole
		{math.MaxUint64, false}, {math.MaxUint64 - 1, false},
	}
	for _, tc := range single {
		b := fresh(t)
		err := b.Back("alice", tc.amount, 150)
		if (err == nil) != tc.wantOK {
			t.Fatalf("Back(%d) err=%v wantOK=%v", tc.amount, err, tc.wantOK)
		}
		wantD := uint64(0)
		if tc.wantOK {
			wantD = tc.amount
		}
		if b.TotalDeposits != wantD || b.TotalCovered != wantD {
			t.Fatalf("Back(%d) D=%d covered=%d want %d", tc.amount, b.TotalDeposits, b.TotalCovered, wantD)
		}
	}
	// Cumulative edges: 9999 + 1 = cap exactly; one more unit fails.
	b := fresh(t)
	if err := b.Back("alice", 9999, 150); err != nil {
		t.Fatal(err)
	}
	if err := b.Back("bobo", 2, 150); err == nil {
		t.Fatal("9999+2 crossing cap allowed")
	}
	if b.TotalDeposits != 9999 || b.Deposits["bobo"] != 0 {
		t.Fatal("cap-crossing deposit partially recorded")
	}
	if err := b.Back("bobo", 1, 150); err != nil {
		t.Fatalf("9999+1 = cap rejected: %v", err)
	}
	if err := b.Back("carol", 1, 150); err == nil {
		t.Fatal("deposit past full cap allowed")
	}
	// Same backer topping up to exactly cap, then cap+1 cumulative.
	b = fresh(t)
	if err := b.Back("alice", 1, 150); err != nil {
		t.Fatal(err)
	}
	if err := b.Back("alice", 9999, 150); err != nil {
		t.Fatal(err)
	}
	if err := b.Back("alice", 1, 150); err == nil {
		t.Fatal("top-up past cap allowed")
	}
	// Exact refunds and bond-back at the amount edges (missed settle).
	for _, dep := range []uint64{1, 9999, 10000} {
		b := fresh(t)
		if err := b.Back("alice", dep, 150); err != nil {
			t.Fatal(err)
		}
		if err := b.Settle(201); err != nil {
			t.Fatal(err)
		}
		got, err := b.ClaimRefund("alice")
		if err != nil || got != dep {
			t.Fatalf("refund dep=%d got=%d err=%v", dep, got, err)
		}
		got, err = b.ClaimBondBack("creator")
		if err != nil || got != 10001-dep {
			t.Fatalf("bond back dep=%d got=%d err=%v want %d", dep, got, err, 10001-dep)
		}
		if _, err := b.ClaimRefund("alice"); err == nil {
			t.Fatal("double refund allowed")
		}
		if _, err := b.ClaimBondBack("creator"); err == nil {
			t.Fatal("double bond back allowed")
		}
	}
	// Bond-back before refund: unclaimed refund stays reserved and payable.
	b = fresh(t)
	if err := b.Back("alice", 10000, 150); err != nil {
		t.Fatal(err)
	}
	if err := b.Settle(201); err != nil {
		t.Fatal(err)
	}
	if got, err := b.ClaimBondBack("creator"); err != nil || got != 1 {
		t.Fatalf("bond back first got=%d err=%v want 1", got, err)
	}
	if got, err := b.ClaimRefund("alice"); err != nil || got != 10000 {
		t.Fatalf("reserved refund after bond back got=%d err=%v", got, err)
	}
}

func TestTableHeightsDeadlineAndTerm(t *testing.T) {
	// Posted h=100, interval 100 (deadline 200), term 1000.
	fresh := func(t *testing.T) *Bond {
		t.Helper()
		b, err := NewBond("creator", 1000, 800, 100, 1000, 100)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	backAt := []struct {
		h      uint64
		wantOK bool
	}{{99, false}, {100, true}, {199, true}, {200, true}, {201, false}, {1000, false}}
	for _, tc := range backAt {
		if err := fresh(t).Back("alice", 10, tc.h); (err == nil) != tc.wantOK {
			t.Fatalf("Back at h=%d err=%v wantOK=%v", tc.h, err, tc.wantOK)
		}
	}
	heartbeatAt := []struct {
		h      uint64
		wantOK bool
	}{{99, false}, {100, true}, {199, true}, {200, true}, {201, false}}
	for _, tc := range heartbeatAt {
		if err := fresh(t).Heartbeat("creator", tc.h); (err == nil) != tc.wantOK {
			t.Fatalf("Heartbeat at h=%d err=%v wantOK=%v", tc.h, err, tc.wantOK)
		}
	}
	settleAt := []struct {
		h        uint64
		wantOK   bool
		wantMiss bool
	}{{199, false, false}, {200, false, false}, {201, true, true}, {999, true, true}, {1000, true, true}, {1001, true, true}}
	for _, tc := range settleAt {
		b := fresh(t)
		err := b.Settle(tc.h)
		if (err == nil) != tc.wantOK || (tc.wantOK && b.Missed != tc.wantMiss) {
			t.Fatalf("Settle at h=%d err=%v missed=%v wantOK=%v wantMiss=%v", tc.h, err, b.Missed, tc.wantOK, tc.wantMiss)
		}
	}

	// Walk to the term edge: heartbeat every 100 up to 900, deadline 1000 = term.
	walked := func(t *testing.T) *Bond {
		t.Helper()
		b := fresh(t)
		for h := uint64(200); h <= 900; h += 100 {
			if err := b.Heartbeat("creator", h); err != nil {
				t.Fatal(err)
			}
		}
		return b
	}
	// Backing closes once deadline reaches term, even before term.
	for _, h := range []uint64{900, 999, 1000} {
		if err := walked(t).Back("alice", 10, h); err == nil {
			t.Fatalf("Back at h=%d with deadline==term allowed", h)
		}
	}
	for _, tc := range []struct {
		h      uint64
		wantOK bool
	}{{999, true}, {1000, true}, {1001, false}} {
		if err := walked(t).Heartbeat("creator", tc.h); (err == nil) != tc.wantOK {
			t.Fatalf("term-edge Heartbeat h=%d err=%v wantOK=%v", tc.h, err, tc.wantOK)
		}
	}
	// Met settle: term-1 and term are too early, term+1 settles met.
	for _, tc := range []struct {
		h      uint64
		wantOK bool
	}{{999, false}, {1000, false}, {1001, true}} {
		b := walked(t)
		err := b.Settle(tc.h)
		if (err == nil) != tc.wantOK || (tc.wantOK && b.Missed) {
			t.Fatalf("met Settle h=%d err=%v missed=%v wantOK=%v", tc.h, err, b.Missed, tc.wantOK)
		}
	}

	// Deadline = term-1: settle at term-1 too early, at term missed.
	b, err := NewBond("creator", 1000, 800, 899, 1000, 100) // deadline 999
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Back("alice", 10, 999); err != nil {
		t.Fatalf("back on deadline term-1: %v", err)
	}
	if err := b.Settle(999); err == nil {
		t.Fatal("settle on deadline allowed")
	}
	if err := b.Settle(1000); err != nil || !b.Missed {
		t.Fatalf("settle at term with deadline term-1: err=%v missed=%v", err, b.Missed)
	}
	// Heartbeat on deadline term-1 pushes deadline past term: met path.
	b, _ = NewBond("creator", 1000, 800, 899, 1000, 100)
	if err := b.Heartbeat("creator", 999); err != nil {
		t.Fatal(err)
	}
	if err := b.Settle(1000); err == nil {
		t.Fatal("met settle at term allowed")
	}
	if err := b.Settle(1001); err != nil || b.Missed {
		t.Fatalf("met settle term+1: err=%v missed=%v", err, b.Missed)
	}

	// Interval longer than the whole term: one window covers it.
	b, err = NewBond("creator", 1000, 800, 100, 150, 100) // deadline 200 > term
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Back("alice", 10, 100); err == nil {
		t.Fatal("back allowed when first deadline already past term")
	}
	if err := b.Settle(150); err == nil {
		t.Fatal("settle at term allowed")
	}
	if err := b.Settle(151); err != nil || b.Missed {
		t.Fatalf("settle term+1 long interval: err=%v missed=%v", err, b.Missed)
	}
	if got, err := b.ClaimBondBack("creator"); err != nil || got != 1000 {
		t.Fatalf("full bond back got=%d err=%v", got, err)
	}

	// Repeated heartbeat at the same height, and out-of-order after progress.
	b = fresh(t)
	if err := b.Heartbeat("creator", 200); err != nil {
		t.Fatal(err)
	}
	if err := b.Heartbeat("creator", 200); err != nil {
		t.Fatalf("same-height heartbeat rejected: %v", err)
	}
	if err := b.Heartbeat("creator", 199); err == nil {
		t.Fatal("out-of-order heartbeat allowed")
	}
	if err := b.Back("alice", 10, 199); err == nil {
		t.Fatal("back before last heartbeat allowed")
	}
	if len(b.Checkins) != 2 {
		t.Fatalf("checkins=%d want 2", len(b.Checkins))
	}
}

func TestTableProofLengthsAndSchemes(t *testing.T) {
	hex := func(n int) string { return strings.Repeat("aF09", n/4+1)[:n] }
	https := func(total int) string { return "https://" + strings.Repeat("x", total-len("https://")) }
	cases := []struct {
		name   string
		proof  string
		wantOK bool
	}{
		{"empty", "", false},
		{"one char", "a", false},
		{"hex 31", hex(31), false},
		{"hex 32", hex(32), true},
		{"hex 33", hex(33), true},
		{"hex 64", hex(64), true},
		{"hex 127", hex(127), true},
		{"hex 128", hex(128), true},
		{"hex 129", hex(129), false},
		{"hex 512 too long for hash", hex(512), false},
		{"hex with g", strings.Repeat("a", 31) + "g", false},
		{"hex 0x prefix", "0x" + hex(32), false},
		{"hex with space", hex(16) + " " + hex(16), false},
		{"https bare scheme", "https://", false},
		{"https one char host", "https://a", true},
		{"https normal", "https://example.com/update-1?x=1&y=2#frag", true},
		{"https total 511", https(511), true},
		{"https total 512", https(512), true},
		{"https total 513", https(513), false},
		{"http scheme", "http://example.com/u", false},
		{"uppercase scheme", "HTTPS://example.com/u", false},
		{"mixed scheme", "Https://example.com/u", false},
		{"one slash", "https:/example.com/u", false},
		{"protocol relative", "//example.com/u", false},
		{"ftp scheme", "ftp://example.com/u", false},
		{"javascript scheme", "javascript:alert(1)", false},
		{"data scheme", "data:text/html;base64,PHNjcmlwdD4=", false},
		{"html", "<script>alert(1)</script>", false},
		{"https with space", "https://example.com/a b", false},
		{"https with tab", "https://example.com/a\tb", false},
		{"https with newline", "https://example.com/a\nb", false},
		{"https with angle", "https://example.com/<b>", false},
		{"https with dquote", `https://example.com/"x"`, false},
		{"https with squote", "https://example.com/'x'", false},
		{"leading space", " https://example.com/u", false},
		{"trailing space", "https://example.com/u ", false},
		{"trailing newline", "https://example.com/u\n", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ValidProof(tc.proof); got != tc.wantOK {
				t.Fatalf("ValidProof(len=%d %q)=%v want %v", len(tc.proof), tc.proof, got, tc.wantOK)
			}
			// HeartbeatProof must agree, and a rejected proof must not
			// move LastHeartbeat or append a check-in.
			b, err := NewBond("creator", 1000, 800, 100, 1000, 100)
			if err != nil {
				t.Fatal(err)
			}
			err = b.HeartbeatProof("creator", 150, tc.proof)
			if (err == nil) != tc.wantOK {
				t.Fatalf("HeartbeatProof err=%v wantOK=%v", err, tc.wantOK)
			}
			if tc.wantOK {
				if b.LastHeartbeat != 150 || len(b.Checkins) != 1 || b.Checkins[0].Proof != tc.proof {
					t.Fatalf("check-in not stored: %+v", b.Checkins)
				}
			} else if b.LastHeartbeat != 100 || len(b.Checkins) != 0 {
				t.Fatal("rejected proof mutated bond")
			}
		})
	}
}

func TestTableClaimGuards(t *testing.T) {
	b, err := NewBond("creator", 1000, 800, 100, 1000, 100)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Back("alice", 300, 150); err != nil {
		t.Fatal(err)
	}
	// Before settle: nobody claims anything.
	if _, err := b.ClaimRefund("alice"); err == nil {
		t.Fatal("refund before settle allowed")
	}
	if _, err := b.ClaimBondBack("creator"); err == nil {
		t.Fatal("bond back before settle allowed")
	}
	if err := b.Settle(201); err != nil {
		t.Fatal(err)
	}
	for _, who := range []string{"bobo", "creator", ""} {
		if got, err := b.ClaimRefund(who); err == nil || got != 0 {
			t.Fatalf("ClaimRefund(%q) got=%d err=%v want failure", who, got, err)
		}
	}
	for _, who := range []string{"alice", ""} {
		if got, err := b.ClaimBondBack(who); err == nil || got != 0 {
			t.Fatalf("ClaimBondBack(%q) got=%d err=%v want failure", who, got, err)
		}
	}
	// Backing and heartbeat after settle are closed.
	if err := b.Back("bobo", 10, 150); err == nil {
		t.Fatal("back after settle allowed")
	}
	if err := b.Heartbeat("creator", 150); err == nil {
		t.Fatal("heartbeat after settle allowed")
	}
	if err := b.Settle(202); err == nil {
		t.Fatal("second settle allowed")
	}
}
