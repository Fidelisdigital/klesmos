package contract

import (
	"bytes"
	"math"
	"math/rand"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// Property/fuzz coverage for the contract money rules. An independent model
// predicts success/failure, balances, fee-pool movement and escrow reserved
// for every op across multiple bonds; rejected ops must leave state
// byte-identical, and balances + pool + reserved must conserve exactly.

var propActors = [][]byte{addr(1), addr(2), addr(3), addr(4), addr(5), addr(6)}

const propInitBal = 5_000_000

type propBond struct {
	creator  int
	amount   uint64
	capAmt   uint64
	term     uint64
	interval uint64
	last     uint64
	total    uint64
	settled  bool
	missed   bool
	returned bool
	deposits map[int]uint64
	claimed  map[int]bool
	checkins int
	refunded uint64
}

func (b *propBond) reserved() uint64 {
	switch {
	case !b.settled:
		return b.amount
	case b.missed:
		r := uint64(0)
		for who, dep := range b.deposits {
			if !b.claimed[who] {
				r += dep
			}
		}
		if !b.returned {
			r += b.amount - b.total
		}
		return r
	default:
		if b.returned {
			return 0
		}
		return b.amount
	}
}

type propModel struct {
	bal        []uint64
	pool       uint64
	kpool      uint64 // protocol fee pool held for stakers
	registered map[int]bool
	bonds      map[uint64]*propBond
	nextID     uint64
	injected   uint64 // drain top-ups, counted in conservation
}

func propSetup(t *testing.T) (*Contract, *fakeStore) {
	t.Helper()
	fs := &fakeStore{m: map[string][]byte{}}
	c := &Contract{Config: Config{ChainId: 1}, state: fs}
	for _, a := range propActors {
		raw, err := Marshal(&Account{Address: a, Amount: propInitBal})
		if err != nil {
			t.Fatal(err)
		}
		fs.m[string(KeyForAccount(a))] = raw
	}
	raw, _ := Marshal(&FeeParams{SendFee: fee})
	fs.m[string(KeyForFeeParams())] = raw
	raw, _ = Marshal(&Pool{Id: 1})
	fs.m[string(KeyForFeePool(1))] = raw
	return c, fs
}

func propSnapshot(fs *fakeStore) map[string][]byte {
	out := make(map[string][]byte, len(fs.m))
	for k, v := range fs.m {
		out[k] = append([]byte(nil), v...)
	}
	return out
}

func propFee(rng *rand.Rand) uint64 {
	return []uint64{0, 1, fee, fee, fee, 9999, 10000, 10001, math.MaxUint64}[rng.Intn(9)]
}

func propAmt(rng *rand.Rand, capAmt uint64) uint64 {
	pool := []uint64{0, 1, 2, 9, 10, 11, 9999, 10000, 10001, 20000, math.MaxUint64, math.MaxUint64 - 1}
	if capAmt > 0 && capAmt < math.MaxUint64 {
		pool = append(pool, capAmt-1, capAmt, capAmt+1, capAmt/2)
	}
	if rng.Intn(2) == 0 {
		return pool[rng.Intn(len(pool))]
	}
	return uint64(rng.Intn(25000))
}

// addrFor returns the actor address, sometimes truncated/extended.
func propAddr(rng *rand.Rand, actor int) ([]byte, bool) {
	switch rng.Intn(10) {
	case 0:
		return propActors[actor][:19], false
	case 1:
		return append(append([]byte(nil), propActors[actor]...), 0xFF), false
	default:
		return propActors[actor], true
	}
}

func propHeightFor(rng *rand.Rand, b *propBond) uint64 {
	if b == nil {
		return []uint64{0, 1, 99, 100, 101, 200, 1000, math.MaxUint64}[rng.Intn(8)]
	}
	deadline := b.last + b.interval // never wraps: guarded at post/heartbeat
	cands := []uint64{0, b.last, b.term, deadline}
	if b.last > 0 {
		cands = append(cands, b.last-1)
	}
	if deadline > 0 {
		cands = append(cands, deadline-1)
	}
	if deadline < math.MaxUint64 {
		cands = append(cands, deadline+1)
	}
	if b.term > 0 {
		cands = append(cands, b.term-1)
	}
	if b.term < math.MaxUint64 {
		cands = append(cands, b.term+1, b.term+2)
	}
	if rng.Intn(3) == 0 && b.term < 100000 {
		return uint64(rng.Intn(int(b.term) + 300))
	}
	return cands[rng.Intn(len(cands))]
}

func (m *propModel) verify(t *testing.T, fs *fakeStore, where string) {
	t.Helper()
	var sumBal, sumReserved uint64
	for i, a := range propActors {
		if got := balance(t, fs, a); got != m.bal[i] {
			t.Fatalf("%s: actor %d balance %d want %d", where, i, got, m.bal[i])
		}
		sumBal += m.bal[i]
		_, hasCreator := fs.m[string(KeyForCreator(a))]
		if hasCreator != m.registered[i] {
			t.Fatalf("%s: actor %d registered in state=%v model=%v", where, i, hasCreator, m.registered[i])
		}
	}
	if got := poolBalance(t, fs); got != m.pool {
		t.Fatalf("%s: pool %d want %d", where, got, m.pool)
	}
	if got := klesmosPoolHeld(t, fs); got != m.kpool {
		t.Fatalf("%s: klesmos fee pool held %d want %d", where, got, m.kpool)
	}
	for id, b := range m.bonds {
		if b.total > b.capAmt || b.capAmt > b.amount {
			t.Fatalf("%s: D<=C<=B broken bond %d D=%d C=%d B=%d", where, id, b.total, b.capAmt, b.amount)
		}
		sumReserved += b.reserved()
		rec := &BondRecord{}
		raw, ok := fs.m[string(KeyForBond(id))]
		if !ok {
			t.Fatalf("%s: bond %d missing from state", where, id)
		}
		if err := Unmarshal(raw, rec); err != nil {
			t.Fatal(err)
		}
		if rec.Amount != b.amount || rec.RefundCap != b.capAmt || rec.RaiseCap != b.capAmt ||
			rec.TotalDeposits != b.total || rec.TotalCovered != b.total ||
			rec.TermEndHeight != b.term || rec.HeartbeatInterval != b.interval ||
			rec.LastHeartbeatHeight != b.last || rec.Settled != b.settled ||
			rec.Missed != b.missed || rec.BondReturned != b.returned ||
			len(rec.Checkins) != b.checkins || !bytes.Equal(rec.CreatorAddress, propActors[b.creator]) {
			t.Fatalf("%s: bond %d record drift: %+v model %+v", where, id, rec, b)
		}
		var sumDep uint64
		for who, dep := range b.deposits {
			sumDep += dep
			drec := &DepositRecord{}
			raw, ok := fs.m[string(KeyForDeposit(id, propActors[who]))]
			if !ok {
				t.Fatalf("%s: deposit bond %d actor %d missing", where, id, who)
			}
			if err := Unmarshal(raw, drec); err != nil {
				t.Fatal(err)
			}
			if drec.Amount != dep || drec.CoveredAmount != dep || drec.Claimed != b.claimed[who] {
				t.Fatalf("%s: deposit bond %d actor %d drift: %+v want amount=covered=%d claimed=%v",
					where, id, who, drec, dep, b.claimed[who])
			}
		}
		if sumDep != b.total {
			t.Fatalf("%s: bond %d deposits sum %d != D %d", where, id, sumDep, b.total)
		}
	}
	if sumBal+m.pool+m.kpool+sumReserved != uint64(len(propActors))*propInitBal+m.injected {
		t.Fatalf("%s: conservation broken balances=%d pool=%d kpool=%d reserved=%d initial=%d",
			where, sumBal, m.pool, m.kpool, sumReserved, uint64(len(propActors))*propInitBal+m.injected)
	}
}

func runContractScenario(t *testing.T, rng *rand.Rand, ops int) {
	t.Helper()
	c, fs := propSetup(t)
	m := &propModel{
		bal:        make([]uint64, len(propActors)),
		registered: map[int]bool{},
		bonds:      map[uint64]*propBond{},
		nextID:     1,
	}
	for i := range m.bal {
		m.bal[i] = propInitBal
	}
	proofs := []string{"https://example.com/u", strings.Repeat("ab", 16), "", "javascript:alert(1)", "http://x.example", "has space", strings.Repeat("a", 31)}
	handles := []string{"creator", "c", "", strings.Repeat("h", 64), strings.Repeat("h", 65), "with space"}

	pickBondID := func() (uint64, *propBond) {
		if len(m.bonds) > 0 && rng.Intn(4) != 0 {
			ids := make([]uint64, 0, len(m.bonds))
			for id := range m.bonds {
				ids = append(ids, id)
			}
			sort.Slice(ids, func(a, b int) bool { return ids[a] < ids[b] })
			id := ids[rng.Intn(len(ids))]
			return id, m.bonds[id]
		}
		id := []uint64{0, 1, 2, 3, math.MaxUint64}[rng.Intn(5)]
		return id, m.bonds[id]
	}
	poolOK := func(f uint64) bool { return m.pool <= math.MaxUint64-f }

	for i := 0; i < ops; i++ {
		before := propSnapshot(fs)
		actor := rng.Intn(len(propActors))
		addrBytes, addrOK := propAddr(rng, actor)
		f := propFee(rng)
		var resp *PluginDeliverResponse
		var wantOK bool
		var desc string
		apply := func() {}

		switch rng.Intn(13) {
		case 0: // register
			handle := handles[rng.Intn(len(handles))]
			profile := make([]byte, []int{0, 32, 64, 65, 200}[rng.Intn(5)])
			h := uint64(rng.Intn(200))
			desc = "register"
			wantOK = addrOK && len(handle) >= 1 && len(handle) <= 64 && len(profile) <= 64 &&
				!m.registered[actor] && m.bal[actor] >= f && poolOK(f)
			resp = c.DeliverMessageRegisterCreator(&MessageRegisterCreator{CreatorAddress: addrBytes, Handle: handle, ProfileHash: profile}, f, h)
			apply = func() { m.registered[actor] = true; m.bal[actor] -= f; m.pool += f }
		case 1, 2: // post bond
			var amount, capAmt, raise, term, interval, h uint64
			if rng.Intn(10) < 7 { // mostly valid shape
				amount = []uint64{1, 100, 9999, 10000, 10001, 20000}[rng.Intn(6)]
				capAmt = 1 + uint64(rng.Int63n(int64(amount)))
				raise = []uint64{0, capAmt}[rng.Intn(2)]
				h = 100
				interval = uint64(1 + rng.Intn(150))
				term = h + 1 + uint64(rng.Intn(1200))
			} else { // edge soup
				amount = propAmt(rng, 10000)
				capAmt = propAmt(rng, 10000)
				raise = propAmt(rng, capAmt)
				h = []uint64{0, 100, math.MaxUint64 - 5, math.MaxUint64}[rng.Intn(4)]
				interval = []uint64{0, 1, 100, math.MaxUint64}[rng.Intn(4)]
				term = []uint64{0, 100, 101, 1000, math.MaxUint64}[rng.Intn(5)]
			}
			desc = "post"
			pfee := uint64(0)
			if term > h {
				pfee = specBondFee(amount, term-h)
			}
			wantOK = addrOK && amount > 0 && capAmt > 0 && capAmt <= amount &&
				(raise == 0 || raise == capAmt) && interval > 0 && term > h &&
				h <= math.MaxUint64-interval && m.registered[actor] &&
				f <= math.MaxUint64-pfee && amount <= math.MaxUint64-f-pfee &&
				m.bal[actor] >= amount+f+pfee && poolOK(f) && m.kpool <= math.MaxUint64-pfee
			resp = c.DeliverMessagePostBond(&MessagePostBond{CreatorAddress: addrBytes, Amount: amount, RefundCap: capAmt, RaiseCap: raise, TermEndHeight: term, HeartbeatInterval: interval}, f, h)
			apply = func() {
				m.bal[actor] -= amount + f + pfee
				m.pool += f
				m.kpool += pfee
				m.bonds[m.nextID] = &propBond{creator: actor, amount: amount, capAmt: capAmt, term: term, interval: interval, last: h, deposits: map[int]uint64{}, claimed: map[int]bool{}}
				m.nextID++
			}
		case 3, 4, 5, 6: // back
			id, b := pickBondID()
			var capAmt uint64
			if b != nil {
				capAmt = b.capAmt
			}
			amount := propAmt(rng, capAmt)
			h := propHeightFor(rng, b)
			desc = "back"
			pfee := specBackingFee(amount)
			if b != nil {
				deadline := b.last + b.interval
				wantOK = addrOK && amount > 0 && !b.settled && actor != b.creator &&
					h >= b.last && h <= deadline && deadline < b.term &&
					amount <= b.capAmt-b.total && f <= math.MaxUint64-pfee &&
					amount <= math.MaxUint64-f-pfee &&
					m.bal[actor] >= amount+f+pfee && m.bal[b.creator] <= math.MaxUint64-amount && poolOK(f) &&
					m.kpool <= math.MaxUint64-pfee
			}
			resp = c.DeliverMessageBack(&MessageBack{BackerAddress: addrBytes, BondId: id, Amount: amount}, f, h)
			apply = func() {
				m.bal[actor] -= amount + f + pfee
				m.bal[b.creator] += amount
				m.pool += f
				m.kpool += pfee
				b.deposits[actor] += amount
				b.total += amount
			}
		case 7, 8: // heartbeat
			id, b := pickBondID()
			proof := proofs[rng.Intn(len(proofs))]
			h := propHeightFor(rng, b)
			desc = "heartbeat"
			if b != nil {
				wantOK = addrOK && validProof(proof) && actor == b.creator && !b.settled &&
					h >= b.last && h <= b.term && h <= b.last+b.interval &&
					h <= math.MaxUint64-b.interval && m.bal[actor] >= f && poolOK(f)
			}
			resp = c.DeliverMessageHeartbeat(&MessageHeartbeat{CreatorAddress: addrBytes, BondId: id, Proof: proof}, f, h)
			apply = func() {
				m.bal[actor] -= f
				m.pool += f
				b.last = h
				b.checkins++
			}
		case 9: // settle
			id, b := pickBondID()
			h := propHeightFor(rng, b)
			desc = "settle"
			missed, met := false, false
			if b != nil {
				deadline := b.last + b.interval
				missed = deadline < b.term && h > deadline
				met = deadline >= b.term && h > b.term
				wantOK = addrOK && !b.settled && (missed || met) && m.bal[actor] >= f && poolOK(f)
			}
			resp = c.DeliverMessageSettle(&MessageSettle{CallerAddress: addrBytes, BondId: id}, f, h)
			apply = func() {
				m.bal[actor] -= f
				m.pool += f
				b.settled, b.missed = true, missed
			}
		case 10, 11: // claim refund
			id, b := pickBondID()
			h := propHeightFor(rng, b)
			desc = "claimRefund"
			var dep uint64
			if b != nil {
				dep = b.deposits[actor]
				wantOK = addrOK && b.settled && b.missed && dep > 0 && !b.claimed[actor] &&
					m.bal[actor] <= math.MaxUint64-dep && m.bal[actor]+dep >= f && poolOK(f)
			}
			resp = c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: addrBytes, BondId: id}, f, h)
			apply = func() {
				m.bal[actor] = m.bal[actor] + dep - f
				m.pool += f
				b.claimed[actor] = true
				b.refunded += dep
			}
		default: // claim bond back
			id, b := pickBondID()
			h := propHeightFor(rng, b)
			desc = "claimBondBack"
			var payout uint64
			if b != nil {
				payout = b.amount
				if b.missed {
					payout = b.amount - b.total
				}
				wantOK = addrOK && actor == b.creator && b.settled && !b.returned &&
					m.bal[actor] <= math.MaxUint64-payout && m.bal[actor]+payout >= f && poolOK(f)
			}
			resp = c.DeliverMessageClaimBondBack(&MessageClaimBondBack{CreatorAddress: addrBytes, BondId: id}, f, h)
			apply = func() {
				m.bal[actor] = m.bal[actor] + payout - f
				m.pool += f
				b.returned = true
			}
		}

		if (resp.Error == nil) != wantOK {
			t.Fatalf("op %d %s actor=%d addrOK=%v fee=%d err=%v wantOK=%v", i, desc, actor, addrOK, f, resp.Error, wantOK)
		}
		if wantOK {
			apply()
		} else if !reflect.DeepEqual(before, propSnapshot(fs)) {
			t.Fatalf("op %d rejected %s mutated state", i, desc)
		}
		m.verify(t, fs, desc)
	}

	// Drain every bond that can settle; claim all refunds and bond-backs;
	// escrow must empty exactly (except a bond whose term is maxuint with
	// deadline at/past term, which can never settle met).
	topUp := func(who int) {
		if m.bal[who] < 1_000_000 {
			m.injected += 1_000_000 - m.bal[who]
			m.bal[who] = 1_000_000
			setBalance(t, fs, propActors[who], 1_000_000)
		}
	}
	drainIDs := make([]uint64, 0, len(m.bonds))
	for id := range m.bonds {
		drainIDs = append(drainIDs, id)
	}
	sort.Slice(drainIDs, func(a, b int) bool { return drainIDs[a] < drainIDs[b] })
	for _, id := range drainIDs {
		b := m.bonds[id]
		if !b.settled {
			deadline := b.last + b.interval
			var h uint64
			switch {
			case deadline < b.term:
				h = deadline + 1
			case b.term < math.MaxUint64:
				h = b.term + 1
			default:
				continue
			}
			topUp(1)
			mustOK(t, c.DeliverMessageSettle(&MessageSettle{CallerAddress: propActors[1], BondId: id}, fee, h))
			m.bal[1] -= fee
			m.pool += fee
			b.settled, b.missed = true, deadline < b.term
		}
		if b.missed {
			for who, dep := range b.deposits {
				if b.claimed[who] {
					continue
				}
				topUp(who)
				before := balance(t, fs, propActors[who])
				mustOK(t, c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: propActors[who], BondId: id}, fee, b.term))
				if got := balance(t, fs, propActors[who]); got != before+dep-fee {
					t.Fatalf("drain refund bond %d actor %d: balance %d want %d (exact deposit %d)", id, who, got, before+dep-fee, dep)
				}
				m.bal[who] = m.bal[who] + dep - fee
				m.pool += fee
				b.claimed[who] = true
				b.refunded += dep
				mustErr(t, c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: propActors[who], BondId: id}, fee, b.term))
			}
			if b.refunded != b.total {
				t.Fatalf("bond %d total refunds %d want D=%d", id, b.refunded, b.total)
			}
		} else {
			for who := range b.deposits {
				mustErr(t, c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: propActors[who], BondId: id}, fee, b.term))
			}
			if b.refunded != 0 {
				t.Fatalf("met bond %d refunded %d", id, b.refunded)
			}
		}
		if !b.returned {
			payout := b.amount
			if b.missed {
				payout = b.amount - b.total
			}
			topUp(b.creator)
			before := balance(t, fs, propActors[b.creator])
			mustOK(t, c.DeliverMessageClaimBondBack(&MessageClaimBondBack{CreatorAddress: propActors[b.creator], BondId: id}, fee, b.term))
			if got := balance(t, fs, propActors[b.creator]); got != before+payout-fee {
				t.Fatalf("drain bond back bond %d: balance %d want %d (payout %d)", id, got, before+payout-fee, payout)
			}
			m.bal[b.creator] = m.bal[b.creator] + payout - fee
			m.pool += fee
			b.returned = true
			mustErr(t, c.DeliverMessageClaimBondBack(&MessageClaimBondBack{CreatorAddress: propActors[b.creator], BondId: id}, fee, b.term))
		}
		if b.reserved() != 0 {
			t.Fatalf("bond %d escrow not empty after drain: reserved %d", id, b.reserved())
		}
	}
	m.verify(t, fs, "drain")
}

// Deterministic property run: 2000 scenarios x 48 ops = 96k model-checked ops.
func TestPropertyContractLifecycleModel(t *testing.T) {
	for seed := int64(1); seed <= 2000; seed++ {
		runContractScenario(t, rand.New(rand.NewSource(seed)), 48)
	}
}

func FuzzContractLifecycle(f *testing.F) {
	f.Add(int64(1), uint8(48))
	f.Add(int64(42), uint8(200))
	f.Add(int64(-7), uint8(1))
	f.Add(int64(1<<62), uint8(255))
	f.Fuzz(func(t *testing.T, seed int64, ops uint8) {
		runContractScenario(t, rand.New(rand.NewSource(seed)), int(ops)+1)
	})
}

// specProofContract restates the proof rule without the regex.
func specProofContract(s string) bool {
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
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
			return false
		}
	}
	return true
}

func FuzzContractProofCheck(f *testing.F) {
	f.Add("https://example.com/update-1")
	f.Add(strings.Repeat("a", 32))
	f.Add(strings.Repeat("a", 31))
	f.Add("javascript:alert(1)")
	f.Add("https://" + strings.Repeat("x", 504))
	f.Add("")
	f.Fuzz(func(t *testing.T, s string) {
		for _, r := range s {
			if r > 127 || r == '\v' || r == '\f' {
				if validProof(s) && (len(s) > 512 || strings.ContainsAny(s, "<>\"'")) {
					t.Fatalf("validProof accepted %q", s)
				}
				return
			}
		}
		want := specProofContract(s)
		if got := validProof(s); got != want {
			t.Fatalf("validProof(%q)=%v want %v", s, got, want)
		}
		// Check must agree with the same rule (valid address supplied).
		resp := (&Contract{}).CheckMessageHeartbeat(&MessageHeartbeat{CreatorAddress: creator, BondId: 1, Proof: s})
		if (resp.Error == nil) != want {
			t.Fatalf("CheckMessageHeartbeat proof %q err=%v wantOK=%v", s, resp.Error, want)
		}
	})
}

func FuzzContractRegisterCheck(f *testing.F) {
	f.Add("creator", uint8(20), uint8(32))
	f.Add("", uint8(20), uint8(0))
	f.Add(strings.Repeat("h", 64), uint8(19), uint8(64))
	f.Add(strings.Repeat("h", 65), uint8(21), uint8(65))
	f.Fuzz(func(t *testing.T, handle string, addrLen, profileLen uint8) {
		m := &MessageRegisterCreator{
			CreatorAddress: make([]byte, int(addrLen)),
			Handle:         handle,
			ProfileHash:    make([]byte, int(profileLen)),
		}
		wantOK := addrLen == 20 && len(handle) >= 1 && len(handle) <= 64 && profileLen <= 64
		resp := (&Contract{}).CheckMessageRegisterCreator(m)
		if (resp.Error == nil) != wantOK {
			t.Fatalf("Check register handleLen=%d addrLen=%d profileLen=%d err=%v wantOK=%v",
				len(handle), addrLen, profileLen, resp.Error, wantOK)
		}
		if wantOK && (len(resp.AuthorizedSigners) != 1 || !bytes.Equal(resp.AuthorizedSigners[0], m.CreatorAddress)) {
			t.Fatalf("authorized signers wrong: %v", resp.AuthorizedSigners)
		}
	})
}

func FuzzContractPostBondCheck(f *testing.F) {
	f.Add(uint64(1000), uint64(800), uint64(0), uint64(1000), uint64(100))
	f.Add(uint64(10000), uint64(10001), uint64(10001), uint64(1000), uint64(100))
	f.Add(uint64(0), uint64(0), uint64(0), uint64(0), uint64(0))
	f.Add(uint64(math.MaxUint64), uint64(math.MaxUint64), uint64(math.MaxUint64), uint64(math.MaxUint64), uint64(1))
	f.Fuzz(func(t *testing.T, amount, capAmt, raise, term, interval uint64) {
		m := &MessagePostBond{CreatorAddress: creator, Amount: amount, RefundCap: capAmt, RaiseCap: raise, TermEndHeight: term, HeartbeatInterval: interval}
		wantOK := amount > 0 && capAmt > 0 && capAmt <= amount &&
			(raise == 0 || raise == capAmt) && interval > 0 && term > 0
		resp := (&Contract{}).CheckMessagePostBond(m)
		if (resp.Error == nil) != wantOK {
			t.Fatalf("Check post B=%d C=%d R=%d term=%d interval=%d err=%v wantOK=%v",
				amount, capAmt, raise, term, interval, resp.Error, wantOK)
		}
	})
}
