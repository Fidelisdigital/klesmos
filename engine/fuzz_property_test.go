package engine

import (
	"math"
	"math/rand"
	"reflect"
	"strings"
	"testing"
)

// Property/fuzz coverage for the engine money rules:
// D <= C <= B at all times, exact refunds, no double claim, bond-back
// accounting, and conservation of the escrowed bond B across every op.
// A small independent model predicts success/failure and every payout;
// rejected ops must leave the bond byte-for-byte equivalent.

var propBackers = []string{"alice", "bobo", "second-wallet", "carol", "creator", ""}

func propAmount(rng *rand.Rand, cap uint64) uint64 {
	pool := []uint64{0, 1, 2, 9, 10, 11, 9999, 10000, 10001, math.MaxUint64, math.MaxUint64 - 1}
	if cap > 0 {
		pool = append(pool, cap-1, cap, cap+1, cap/2)
	}
	if rng.Intn(2) == 0 {
		return pool[rng.Intn(len(pool))]
	}
	return uint64(rng.Intn(12000))
}

func propHeight(rng *rand.Rand, b *Bond) uint64 {
	deadline := b.LastHeartbeat + b.HeartbeatInterval
	cands := []uint64{
		0, 1, b.LastHeartbeat, b.TermEndHeight,
	}
	if b.LastHeartbeat > 0 {
		cands = append(cands, b.LastHeartbeat-1)
	}
	if deadline > 0 {
		cands = append(cands, deadline-1)
	}
	cands = append(cands, deadline, deadline+1)
	if b.TermEndHeight > 0 {
		cands = append(cands, b.TermEndHeight-1)
	}
	cands = append(cands, b.TermEndHeight+1, b.TermEndHeight+2)
	if rng.Intn(3) == 0 {
		return uint64(rng.Intn(int(b.TermEndHeight) + 300))
	}
	return cands[rng.Intn(len(cands))]
}

func cloneBond(b *Bond) Bond {
	c := *b
	c.Covered = map[string]uint64{}
	for k, v := range b.Covered {
		c.Covered[k] = v
	}
	c.Deposits = map[string]uint64{}
	for k, v := range b.Deposits {
		c.Deposits[k] = v
	}
	c.Claimed = map[string]bool{}
	for k, v := range b.Claimed {
		c.Claimed[k] = v
	}
	c.Checkins = append([]Checkin(nil), b.Checkins...)
	return c
}

// escrowReserved is what of B must still be held given the model state.
func checkInvariants(t *testing.T, b *Bond, refundsPaid, bondBackPaid uint64) {
	t.Helper()
	if b.RefundCap > b.Amount || b.TotalDeposits > b.RefundCap || b.TotalCovered > b.RefundCap {
		t.Fatalf("D<=C<=B broken: B=%d C=%d D=%d covered=%d", b.Amount, b.RefundCap, b.TotalDeposits, b.TotalCovered)
	}
	if b.RaiseCap != b.RefundCap {
		t.Fatalf("raise cap %d != refund cap %d", b.RaiseCap, b.RefundCap)
	}
	var sumDep, sumCov uint64
	for who, dep := range b.Deposits {
		sumDep += dep
		if b.Covered[who] != dep {
			t.Fatalf("full coverage broken for %q: deposit %d covered %d", who, dep, b.Covered[who])
		}
		if who == b.Creator || who == "" || dep == 0 {
			t.Fatalf("bad deposit entry %q=%d", who, dep)
		}
	}
	for _, cov := range b.Covered {
		sumCov += cov
	}
	if sumDep != b.TotalDeposits || sumCov != b.TotalCovered || b.TotalCovered != b.TotalDeposits {
		t.Fatalf("totals drift: sumDep=%d D=%d sumCov=%d covered=%d", sumDep, b.TotalDeposits, sumCov, b.TotalCovered)
	}
	for who, claimed := range b.Claimed {
		if claimed && b.Deposits[who] == 0 {
			t.Fatalf("claimed with no deposit: %q", who)
		}
	}
	if b.Missed && !b.Settled {
		t.Fatal("missed without settled")
	}
	if b.BondReturned && !b.Settled {
		t.Fatal("bond returned without settled")
	}
	// Conservation: paid out + still reserved == B.
	var reserved uint64
	switch {
	case !b.Settled:
		reserved = b.Amount
	case b.Missed:
		unclaimed := uint64(0)
		for who, cov := range b.Covered {
			if !b.Claimed[who] {
				unclaimed += cov
			}
		}
		reserved = unclaimed
		if !b.BondReturned {
			reserved += b.Amount - b.TotalCovered
		}
	default: // met
		if !b.BondReturned {
			reserved = b.Amount
		}
	}
	if refundsPaid+bondBackPaid+reserved != b.Amount {
		t.Fatalf("conservation broken: refunds=%d bondBack=%d reserved=%d B=%d settled=%v missed=%v returned=%v",
			refundsPaid, bondBackPaid, reserved, b.Amount, b.Settled, b.Missed, b.BondReturned)
	}
	// Check-in heights never go backwards and proofs stay valid.
	for i, ci := range b.Checkins {
		if !ValidProof(ci.Proof) {
			t.Fatalf("invalid proof stored: %q", ci.Proof)
		}
		if i > 0 && ci.Height < b.Checkins[i-1].Height {
			t.Fatal("check-in heights went backwards")
		}
	}
	if len(b.Checkins) > 0 && b.Checkins[len(b.Checkins)-1].Height != b.LastHeartbeat {
		t.Fatal("last check-in height != LastHeartbeat")
	}
}

type engineModel struct {
	deposits     map[string]uint64
	total        uint64
	last         uint64
	settled      bool
	missed       bool
	claimed      map[string]bool
	bondReturned bool
	refundsPaid  uint64
	bondBackPaid uint64
}

func runEngineScenario(t *testing.T, rng *rand.Rand, ops int) {
	t.Helper()
	// Random-but-sane bond shapes, sometimes at the amount edges.
	amounts := []uint64{1, 2, 100, 9999, 10000, 10001, 20000, 1 << 40}
	amt := amounts[rng.Intn(len(amounts))]
	capAmt := uint64(1)
	if amt > 1 {
		capAmt = 1 + uint64(rng.Int63n(int64(amt))) // 1..amt (amt <= 2^40)
	}
	start := uint64(rng.Intn(200))
	interval := uint64(1 + rng.Intn(150))
	term := start + 1 + uint64(rng.Intn(1200))
	b, err := NewBond("creator", amt, capAmt, start, term, interval)
	if err != nil {
		t.Fatalf("NewBond(B=%d C=%d start=%d term=%d interval=%d): %v", amt, capAmt, start, term, interval, err)
	}
	m := &engineModel{deposits: map[string]uint64{}, claimed: map[string]bool{}, last: start}
	proofs := []string{"https://example.com/u", strings.Repeat("ab", 16), "", "javascript:alert(1)", "http://x.example", "has space"}

	for i := 0; i < ops; i++ {
		before := cloneBond(b)
		deadline := m.last + interval
		switch rng.Intn(6) {
		case 0, 1: // back (weighted: money in)
			who := propBackers[rng.Intn(len(propBackers))]
			amount := propAmount(rng, capAmt)
			h := propHeight(rng, b)
			wantOK := !m.settled && who != "creator" && who != "" && amount > 0 &&
				h >= m.last && h <= deadline && deadline < term && amount <= capAmt-m.total
			err := b.Back(who, amount, h)
			if (err == nil) != wantOK {
				t.Fatalf("op %d Back(%q,%d,h=%d) err=%v wantOK=%v state=%+v", i, who, amount, h, err, wantOK, before)
			}
			if wantOK {
				m.deposits[who] += amount
				m.total += amount
			} else if !reflect.DeepEqual(before, cloneBond(b)) {
				t.Fatalf("op %d rejected Back mutated state", i)
			}
		case 2: // heartbeat
			who := []string{"creator", "creator", "alice", ""}[rng.Intn(4)]
			proof := proofs[rng.Intn(len(proofs))]
			h := propHeight(rng, b)
			wantOK := ValidProof(proof) && who == "creator" && !m.settled &&
				h >= m.last && h <= term && h <= deadline
			err := b.HeartbeatProof(who, h, proof)
			if (err == nil) != wantOK {
				t.Fatalf("op %d Heartbeat(%q,h=%d,proof=%q) err=%v wantOK=%v", i, who, h, proof, err, wantOK)
			}
			if wantOK {
				m.last = h
			} else if !reflect.DeepEqual(before, cloneBond(b)) {
				t.Fatalf("op %d rejected Heartbeat mutated state", i)
			}
		case 3: // settle
			h := propHeight(rng, b)
			missed := deadline < term && h > deadline
			met := deadline >= term && h > term
			wantOK := !m.settled && (missed || met)
			err := b.Settle(h)
			if (err == nil) != wantOK {
				t.Fatalf("op %d Settle(h=%d) err=%v wantOK=%v deadline=%d term=%d", i, h, err, wantOK, deadline, term)
			}
			if wantOK {
				m.settled, m.missed = true, missed
			} else if !reflect.DeepEqual(before, cloneBond(b)) {
				t.Fatalf("op %d rejected Settle mutated state", i)
			}
		case 4: // claim refund
			who := propBackers[rng.Intn(len(propBackers))]
			wantOK := m.settled && m.missed && m.deposits[who] > 0 && !m.claimed[who]
			got, err := b.ClaimRefund(who)
			if (err == nil) != wantOK {
				t.Fatalf("op %d ClaimRefund(%q) got=%d err=%v wantOK=%v", i, who, got, err, wantOK)
			}
			if wantOK {
				if got != m.deposits[who] {
					t.Fatalf("op %d refund %d want exact deposit %d", i, got, m.deposits[who])
				}
				m.claimed[who] = true
				m.refundsPaid += got
			} else {
				if got != 0 {
					t.Fatalf("op %d failed claim paid %d", i, got)
				}
				if !reflect.DeepEqual(before, cloneBond(b)) {
					t.Fatalf("op %d rejected ClaimRefund mutated state", i)
				}
			}
		case 5: // claim bond back
			who := []string{"creator", "creator", "alice", ""}[rng.Intn(4)]
			wantOK := who == "creator" && m.settled && !m.bondReturned
			got, err := b.ClaimBondBack(who)
			if (err == nil) != wantOK {
				t.Fatalf("op %d ClaimBondBack(%q) got=%d err=%v wantOK=%v", i, who, got, err, wantOK)
			}
			if wantOK {
				want := amt
				if m.missed {
					want = amt - m.total
				}
				if got != want {
					t.Fatalf("op %d bond back %d want %d (missed=%v D=%d)", i, got, want, m.missed, m.total)
				}
				m.bondReturned = true
				m.bondBackPaid += got
			} else if !reflect.DeepEqual(before, cloneBond(b)) {
				t.Fatalf("op %d rejected ClaimBondBack mutated state", i)
			}
		}
		// Model vs engine state, every op.
		if b.TotalDeposits != m.total || b.LastHeartbeat != m.last || b.Settled != m.settled ||
			b.Missed != m.missed || b.BondReturned != m.bondReturned ||
			!reflect.DeepEqual(b.Deposits, m.deposits) {
			t.Fatalf("op %d state drift: engine D=%d last=%d settled=%v missed=%v returned=%v deposits=%v; model D=%d last=%d settled=%v missed=%v returned=%v deposits=%v",
				i, b.TotalDeposits, b.LastHeartbeat, b.Settled, b.Missed, b.BondReturned, b.Deposits,
				m.total, m.last, m.settled, m.missed, m.bondReturned, m.deposits)
		}
		checkInvariants(t, b, m.refundsPaid, m.bondBackPaid)
	}

	// Drain: settle far in the future, claim everything claimable, and
	// prove the escrow empties exactly and double claims fail.
	if !b.Settled {
		if err := b.Settle(term + interval + 10); err != nil {
			t.Fatalf("drain settle: %v", err)
		}
		m.settled = true
		m.missed = b.Missed
	}
	if b.Missed {
		for who, dep := range m.deposits {
			if m.claimed[who] {
				continue
			}
			got, err := b.ClaimRefund(who)
			if err != nil || got != dep {
				t.Fatalf("drain refund %q got=%d err=%v want %d", who, got, err, dep)
			}
			m.claimed[who] = true
			m.refundsPaid += got
			if _, err := b.ClaimRefund(who); err == nil {
				t.Fatalf("drain double refund allowed for %q", who)
			}
		}
		if m.refundsPaid != m.total {
			t.Fatalf("total refunds %d want D=%d", m.refundsPaid, m.total)
		}
	} else {
		for who := range m.deposits {
			if _, err := b.ClaimRefund(who); err == nil {
				t.Fatalf("met bond paid refund to %q", who)
			}
		}
		if m.refundsPaid != 0 {
			t.Fatalf("met bond refunds paid %d", m.refundsPaid)
		}
	}
	if !b.BondReturned {
		got, err := b.ClaimBondBack("creator")
		if err != nil {
			t.Fatalf("drain bond back: %v", err)
		}
		m.bondReturned = true
		m.bondBackPaid += got
		if _, err := b.ClaimBondBack("creator"); err == nil {
			t.Fatal("double bond back allowed")
		}
	}
	if m.refundsPaid+m.bondBackPaid != amt {
		t.Fatalf("escrow did not empty exactly: refunds=%d bondBack=%d B=%d missed=%v",
			m.refundsPaid, m.bondBackPaid, amt, b.Missed)
	}
	checkInvariants(t, b, m.refundsPaid, m.bondBackPaid)
}

// Deterministic property run: 8000 scenarios x 48 ops = 384k model-checked ops.
func TestPropertyEngineLifecycleModel(t *testing.T) {
	for seed := int64(1); seed <= 8000; seed++ {
		runEngineScenario(t, rand.New(rand.NewSource(seed)), 48)
	}
}

func FuzzEngineLifecycle(f *testing.F) {
	f.Add(int64(1), uint8(48))
	f.Add(int64(42), uint8(200))
	f.Add(int64(-7), uint8(1))
	f.Add(int64(1<<62), uint8(255))
	f.Fuzz(func(t *testing.T, seed int64, ops uint8) {
		runEngineScenario(t, rand.New(rand.NewSource(seed)), int(ops)+1)
	})
}

func FuzzEngineNewBond(f *testing.F) {
	f.Add("creator", uint64(1000), uint64(800), uint64(800), uint64(100), uint64(1000), uint64(100))
	f.Add("", uint64(0), uint64(0), uint64(0), uint64(0), uint64(0), uint64(0))
	f.Add("c", uint64(math.MaxUint64), uint64(math.MaxUint64), uint64(math.MaxUint64), uint64(math.MaxUint64-10), uint64(math.MaxUint64), uint64(10))
	f.Add("c", uint64(10000), uint64(10001), uint64(10001), uint64(0), uint64(1), uint64(1))
	f.Fuzz(func(t *testing.T, creator string, amount, refundCap, raiseCap, start, term, interval uint64) {
		wantOK := creator != "" && amount > 0 && refundCap > 0 && refundCap <= amount &&
			raiseCap == refundCap && interval > 0 && term > start && start <= math.MaxUint64-interval
		b, err := NewBondRaise(creator, amount, refundCap, raiseCap, start, term, interval)
		if (err == nil) != wantOK {
			t.Fatalf("NewBondRaise(%q,B=%d,C=%d,R=%d,start=%d,term=%d,interval=%d) err=%v wantOK=%v",
				creator, amount, refundCap, raiseCap, start, term, interval, err, wantOK)
		}
		if err == nil {
			if b.Amount != amount || b.RefundCap != refundCap || b.TotalDeposits != 0 ||
				b.LastHeartbeat != start || b.Settled || b.Missed || b.BondReturned {
				t.Fatalf("fresh bond wrong: %+v", b)
			}
			checkInvariants(t, b, 0, 0)
			// Deadline arithmetic can never wrap on a constructed bond.
			if b.LastHeartbeat+b.HeartbeatInterval < b.LastHeartbeat {
				t.Fatal("deadline wrapped")
			}
		} else if b != nil {
			t.Fatal("failed NewBondRaise returned a bond")
		}
	})
}

// specProof is an independent restatement of the proof rule (no regex).
func specProof(s string) bool {
	if len(s) < 1 || len(s) > 512 {
		return false
	}
	if strings.HasPrefix(s, "https://") {
		rest := s[len("https://"):]
		if rest == "" {
			return false
		}
		for _, r := range rest {
			if r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '<' || r == '>' || r == '"' || r == '\'' {
				return false
			}
		}
		return true
	}
	if len(s) < 32 || len(s) > 128 {
		return false
	}
	for _, r := range s {
		isHex := (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')
		if !isHex {
			return false
		}
	}
	return true
}

func FuzzEngineValidProof(f *testing.F) {
	f.Add("https://example.com/update-1")
	f.Add(strings.Repeat("a", 32))
	f.Add(strings.Repeat("a", 31))
	f.Add("javascript:alert(1)")
	f.Add("https://" + strings.Repeat("x", 504))
	f.Add("")
	f.Fuzz(func(t *testing.T, s string) {
		// The regex \s also covers \v, \f and unicode spaces; only compare
		// on inputs where the two restatements must agree exactly.
		for _, r := range s {
			if r > 127 || r == '\v' || r == '\f' {
				if ValidProof(s) && (len(s) > 512 || strings.ContainsAny(s, "<>\"'")) {
					t.Fatalf("ValidProof accepted %q", s)
				}
				return
			}
		}
		if got, want := ValidProof(s), specProof(s); got != want {
			t.Fatalf("ValidProof(%q)=%v want %v", s, got, want)
		}
	})
}
