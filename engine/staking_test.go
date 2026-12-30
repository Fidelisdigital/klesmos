package engine

import (
	"math"
	"math/rand"
	"testing"
)

func fundedMarket(t *testing.T) *Market {
	t.Helper()
	m := NewMarket()
	for _, a := range []string{"creator", "alice", "bobo", "second", "staker"} {
		if err := m.Fund(a, 10_000_000); err != nil {
			t.Fatal(err)
		}
	}
	return m
}

func TestFeeRoundingCeilAndTierEdges(t *testing.T) {
	for amount, want := range map[uint64]uint64{0: 0, 1: 1, 99: 1, 100: 1, 101: 2, 20000: 200, 9999: 100} {
		if got := BackingFee(amount); got != want {
			t.Fatalf("BackingFee(%d)=%d want %d", amount, got, want)
		}
	}
	cases := []struct {
		amount, term uint64
		tier         int
		fee          uint64
	}{
		{60_000, 900, 1, 300},
		{99_999, 30_240, 1, 500},  // below tier2 amount
		{100_000, 30_239, 1, 500}, // below tier2 term
		{100_000, 30_240, 2, 250}, // tier2 exact
		{999_999, 120_960, 2, 2500},
		{1_000_000, 120_959, 2, 2500},
		{1_000_000, 120_960, 3, 1000}, // tier3 exact
		{1, 1, 1, 1},
	}
	for _, tc := range cases {
		if BondTier(tc.amount, tc.term) != tc.tier || BondFee(tc.amount, tc.term) != tc.fee {
			t.Fatalf("amount %d term %d: tier %d fee %d, want tier %d fee %d",
				tc.amount, tc.term, BondTier(tc.amount, tc.term), BondFee(tc.amount, tc.term), tc.tier, tc.fee)
		}
	}
	if BackingFee(math.MaxUint64) != math.MaxUint64/100+1 {
		t.Fatalf("huge backing fee overflow: %d", BackingFee(math.MaxUint64))
	}
}

func TestWorkedExampleFeesToStakerExactRefund(t *testing.T) {
	m := fundedMarket(t)
	if err := m.Stake("staker", 10_000, 10); err != nil {
		t.Fatal(err)
	}
	bondID, bondFee, err := m.PostBond("creator", 60_000, 60_000, 100, 1000, 100)
	if err != nil || bondFee != 300 {
		t.Fatalf("post bond fee %d err %v", bondFee, err)
	}
	_, backFee, err := m.Back("alice", bondID, 20_000, 150)
	if err != nil || backFee != 200 {
		t.Fatalf("back fee %d err %v", backFee, err)
	}
	if m.Pool.FeesIn != 500 || m.ClaimableRewards("staker") != 500 || !m.ConservationOK() {
		t.Fatalf("pool %+v claimable %d", m.Pool, m.ClaimableRewards("staker"))
	}
	if err := m.Settle(bondID, 201); err != nil {
		t.Fatal(err)
	}
	refund, err := m.ClaimRefund("alice", bondID)
	if err != nil || refund != 20_000 {
		t.Fatalf("refund %d err %v (fee must not reduce refund)", refund, err)
	}
	back, err := m.ClaimBondBack("creator", bondID)
	if err != nil || back != 40_000 {
		t.Fatalf("bond back %d err %v", back, err)
	}
	rewards, err := m.ClaimFeeRewards("staker")
	if err != nil || rewards != 500 {
		t.Fatalf("rewards %d err %v", rewards, err)
	}
	if _, err := m.ClaimFeeRewards("staker"); err == nil {
		t.Fatal("double reward claim succeeded")
	}
	if !m.ConservationOK() || m.Pool.Held() != 0 {
		t.Fatalf("pool not drained exactly: %+v", m.Pool)
	}
}

func TestFeesWhileZeroStakersJoinNextDistribution(t *testing.T) {
	m := fundedMarket(t)
	bondID, _, err := m.PostBond("creator", 60_000, 60_000, 100, 1000, 100)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.Back("alice", bondID, 20_000, 150); err != nil {
		t.Fatal(err)
	}
	if m.Pool.Undistributed != 500 || m.Pool.Distributed != 0 {
		t.Fatalf("undistributed %+v", m.Pool)
	}
	if err := m.Stake("staker", 10_000, 160); err != nil {
		t.Fatal(err)
	}
	if got := m.ClaimableRewards("staker"); got != 0 {
		t.Fatalf("staker earned pre-stake fees before next distribution: %d", got)
	}
	// Next fee event distributes the carried 500 plus the new fee.
	if _, _, err := m.Back("bobo", bondID, 10_000, 170); err != nil {
		t.Fatal(err)
	}
	if got := m.ClaimableRewards("staker"); got != 600 {
		t.Fatalf("claimable %d want 600 (500 carried + 100 new)", got)
	}
	if !m.ConservationOK() {
		t.Fatal("conservation broken")
	}
}

func TestProRataAndLateStakerEarnsNothingFromPast(t *testing.T) {
	m := fundedMarket(t)
	_ = m.Stake("alice", 3_000, 10)
	_ = m.Stake("bobo", 1_000, 10)
	bondID, _, _ := m.PostBond("creator", 80_000, 80_000, 100, 1000, 100) // fee 400
	if m.ClaimableRewards("alice") != 300 || m.ClaimableRewards("bobo") != 100 {
		t.Fatalf("pro rata alice %d bobo %d", m.ClaimableRewards("alice"), m.ClaimableRewards("bobo"))
	}
	_ = m.Stake("staker", 4_000, 110) // joins after the fee
	if got := m.ClaimableRewards("staker"); got != 0 {
		t.Fatalf("late staker claimable %d want 0", got)
	}
	_, _, _ = m.Back("second", bondID, 20_000, 150) // fee 200 over 8000 staked
	if m.ClaimableRewards("alice") != 375 || m.ClaimableRewards("bobo") != 125 || m.ClaimableRewards("staker") != 100 {
		t.Fatalf("second split alice %d bobo %d staker %d",
			m.ClaimableRewards("alice"), m.ClaimableRewards("bobo"), m.ClaimableRewards("staker"))
	}
	if !m.ConservationOK() {
		t.Fatal("conservation broken")
	}
}

func TestStakeCyclingNoDoubleCount(t *testing.T) {
	m := fundedMarket(t)
	m.UnbondingPeriod = 10
	_ = m.Stake("staker", 10_000, 10)
	bondID, _, _ := m.PostBond("creator", 60_000, 60_000, 100, 1000, 100) // fee 300
	if _, err := m.BeginUnstake("staker", 10_000, 110); err != nil {
		t.Fatal(err)
	}
	// Fee while unstaked/unbonding: not earned by staker.
	_, _, _ = m.Back("alice", bondID, 20_000, 150) // fee 200, zero stakers -> undistributed
	if got := m.ClaimableRewards("staker"); got != 300 {
		t.Fatalf("claimable after unstake %d want banked 300", got)
	}
	// Re-stake: next fee distributes carried 200 + new fee; banked 300 stays.
	_ = m.Stake("staker", 10_000, 160)
	_, _, _ = m.Back("bobo", bondID, 10_000, 170) // fee 100
	if got := m.ClaimableRewards("staker"); got != 600 {
		t.Fatalf("claimable %d want 600", got)
	}
	got, err := m.ClaimFeeRewards("staker")
	if err != nil || got != 600 {
		t.Fatalf("claim %d err %v", got, err)
	}
	if _, err := m.ClaimFeeRewards("staker"); err == nil {
		t.Fatal("second claim succeeded (double count)")
	}
	if _, err := m.ClaimFeeRewards("alice"); err == nil {
		t.Fatal("claiming another staker's rewards succeeded")
	}
	if !m.ConservationOK() {
		t.Fatal("conservation broken")
	}
}

func TestUnbondMaturityEdges(t *testing.T) {
	m := fundedMarket(t)
	if m.UnbondingPeriod != 30_240 {
		t.Fatalf("production unbonding default %d want 30240", m.UnbondingPeriod)
	}
	m.UnbondingPeriod = 10
	_ = m.Stake("staker", 5_000, 100)
	if _, err := m.BeginUnstake("staker", 5_001, 110); err == nil {
		t.Fatal("unstake above stake succeeded")
	}
	if _, err := m.BeginUnstake("staker", 2_000, 110); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ClaimUnstaked("staker", 119); err == nil {
		t.Fatal("claim before maturity succeeded")
	}
	got, err := m.ClaimUnstaked("staker", 120) // exact maturity
	if err != nil || got != 2_000 {
		t.Fatalf("claim at maturity %d err %v", got, err)
	}
	if _, err := m.ClaimUnstaked("staker", 121); err == nil {
		t.Fatal("double claim unstaked succeeded")
	}
	// Unstake the rest twice: second exceeds remaining stake.
	if _, err := m.BeginUnstake("staker", 3_000, 130); err != nil {
		t.Fatal(err)
	}
	if _, err := m.BeginUnstake("staker", 1, 131); err == nil {
		t.Fatal("second unstake beyond stake succeeded")
	}
	if _, err := m.ClaimUnstaked("alice", 10_000); err == nil {
		t.Fatal("claiming another's unbond succeeded")
	}
}

func TestMinStakeZeroAndHuge(t *testing.T) {
	m := fundedMarket(t)
	if err := m.Stake("staker", 0, 1); err == nil {
		t.Fatal("zero stake succeeded")
	}
	if err := m.Stake("staker", MinStakeAmount-1, 1); err == nil {
		t.Fatal("below-min stake succeeded")
	}
	if err := m.Stake("staker", math.MaxUint64, 1); err == nil {
		t.Fatal("huge stake beyond balance succeeded")
	}
	if err := m.Stake("staker", MinStakeAmount, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := m.BeginUnstake("staker", 0, 2); err == nil {
		t.Fatal("zero unstake succeeded")
	}
}

func TestReceiptTradingLifecycle(t *testing.T) {
	m := fundedMarket(t)
	bondID, _, _ := m.PostBond("creator", 60_000, 60_000, 100, 1000, 100)
	receiptID, _, err := m.Back("alice", bondID, 20_000, 150)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.ListBackingReceipt("bobo", receiptID, 19_000); err == nil {
		t.Fatal("non-holder listed receipt")
	}
	if err := m.ListBackingReceipt("alice", receiptID, 0); err == nil {
		t.Fatal("zero-price listing succeeded")
	}
	if err := m.ListBackingReceipt("alice", receiptID, 19_000); err != nil {
		t.Fatal(err)
	}
	if _, err := m.BuyBackingReceipt("alice", receiptID); err == nil {
		t.Fatal("buying own receipt succeeded")
	}
	aliceBefore, boboBefore := m.Balances["alice"], m.Balances["bobo"]
	price, err := m.BuyBackingReceipt("bobo", receiptID)
	if err != nil || price != 19_000 {
		t.Fatalf("buy price %d err %v", price, err)
	}
	if m.Balances["alice"] != aliceBefore+19_000 || m.Balances["bobo"] != boboBefore-19_000 {
		t.Fatal("sale payment wrong")
	}
	if _, err := m.BuyBackingReceipt("second", receiptID); err == nil {
		t.Fatal("second buy of same receipt succeeded")
	}
	if err := m.Settle(bondID, 201); err != nil {
		t.Fatal(err)
	}
	if err := m.ListBackingReceipt("bobo", receiptID, 1); err == nil {
		t.Fatal("list after settle succeeded")
	}
	if _, err := m.ClaimRefund("alice", bondID); err == nil {
		t.Fatal("seller claimed refund after selling")
	}
	refund, err := m.ClaimRefund("bobo", bondID)
	if err != nil || refund != 20_000 {
		t.Fatalf("buyer refund %d err %v", refund, err)
	}
	if _, err := m.ClaimRefund("bobo", bondID); err == nil {
		t.Fatal("double refund claim succeeded")
	}
}

func TestReceiptCancelAndResaleAfterSettleRejected(t *testing.T) {
	m := fundedMarket(t)
	bondID, _, _ := m.PostBond("creator", 60_000, 60_000, 100, 1000, 100)
	receiptID, _, _ := m.Back("alice", bondID, 5_000, 150)
	_ = m.ListBackingReceipt("alice", receiptID, 4_000)
	if err := m.CancelReceiptListing("bobo", receiptID); err == nil {
		t.Fatal("non-holder cancelled listing")
	}
	if err := m.CancelReceiptListing("alice", receiptID); err != nil {
		t.Fatal(err)
	}
	if err := m.CancelReceiptListing("alice", receiptID); err == nil {
		t.Fatal("double cancel succeeded")
	}
	if _, err := m.BuyBackingReceipt("bobo", receiptID); err == nil {
		t.Fatal("buy after cancel succeeded")
	}
	_ = m.ListBackingReceipt("alice", receiptID, 4_000)
	_ = m.Settle(bondID, 201)
	if _, err := m.BuyBackingReceipt("bobo", receiptID); err == nil {
		t.Fatal("buy after settle succeeded (listing must expire)")
	}
}

func TestCreatorBuyingOwnReceiptNoGain(t *testing.T) {
	m := fundedMarket(t)
	bondID, _, _ := m.PostBond("creator", 60_000, 60_000, 100, 1000, 100)
	receiptID, _, _ := m.Back("alice", bondID, 20_000, 150)
	_ = m.ListBackingReceipt("alice", receiptID, 19_500)
	before := m.Balances["creator"] + m.Balances["second"]
	if _, err := m.BuyBackingReceipt("second", receiptID); err != nil {
		t.Fatal(err)
	}
	_ = m.Settle(bondID, 201)
	refund, err := m.ClaimRefund("second", bondID)
	if err != nil || refund != 20_000 {
		t.Fatalf("second-wallet refund %d err %v", refund, err)
	}
	back, _ := m.ClaimBondBack("creator", bondID)
	after := m.Balances["creator"] + m.Balances["second"]
	// Combined gain is exactly bond-back + refund - price paid; the deposit
	// the creator received is already inside `before`. No extra refund exists.
	if after-before != back+refund-19_500 {
		t.Fatalf("second wallet cycle created value: before %d after %d", before, after)
	}
}

func TestRoundingDustStaysInPool(t *testing.T) {
	m := fundedMarket(t)
	_ = m.Stake("alice", 100, 1)
	_ = m.Stake("bobo", 100, 1)
	_ = m.Stake("staker", 100, 1)
	bondID, _, _ := m.PostBond("creator", 1_000, 1_000, 100, 1000, 100) // fee 5 over 300 staked
	_ = bondID
	dust, ok := m.Dust()
	if !ok || !m.ConservationOK() {
		t.Fatalf("dust %d ok %v pool %+v", dust, ok, m.Pool)
	}
	var claimed uint64
	for _, a := range []string{"alice", "bobo", "staker"} {
		got, err := m.ClaimFeeRewards(a)
		if err != nil {
			t.Fatal(err)
		}
		claimed += got
	}
	if claimed+dust != 5 || m.Pool.Held() != dust {
		t.Fatalf("claimed %d dust %d held %d", claimed, dust, m.Pool.Held())
	}
}

// marketTotal sums every bucket: balances + pool held + stakes + unclaimed
// unbonds + bond escrow reserved (unclaimed receipts + unused bond).
func marketTotal(m *Market) uint64 {
	var total uint64
	for _, b := range m.Balances {
		total += b
	}
	total += m.Pool.Held()
	for _, s := range m.Stakes {
		total += s.Amount
	}
	for _, e := range m.Unbonds {
		if !e.Claimed {
			total += e.Amount
		}
	}
	for id, bond := range m.Bonds {
		if !bond.Settled {
			total += bond.Amount
			continue
		}
		if bond.Missed {
			for _, r := range m.Receipts {
				if r.BondID == id && !r.Claimed {
					total += r.Amount
				}
			}
			if !bond.BondReturned {
				total += bond.Amount - bond.TotalCovered
			}
		} else if !bond.BondReturned {
			total += bond.Amount
		}
	}
	return total
}

func runMarketScenario(t *testing.T, rng *rand.Rand, ops int) {
	t.Helper()
	m := NewMarket()
	m.UnbondingPeriod = 20
	actors := []string{"creator", "alice", "bobo", "second", "staker", "erin"}
	var initial uint64
	for _, a := range actors {
		_ = m.Fund(a, 5_000_000)
		initial += 5_000_000
	}
	height := uint64(100)
	var bondIDs []uint64
	var receiptIDs []uint64
	var stakeReceiptIDs []uint64
	for i := 0; i < ops; i++ {
		height += uint64(rng.Intn(30))
		actor := actors[rng.Intn(len(actors))]
		amount := uint64(rng.Intn(30_000))
		switch rng.Intn(15) {
		case 0:
			if id, _, err := m.PostBond(actor, 1+amount, 1+amount/2, height, height+500, 100); err == nil {
				bondIDs = append(bondIDs, id)
			}
		case 1, 2:
			if len(bondIDs) > 0 {
				id := bondIDs[rng.Intn(len(bondIDs))]
				if rid, _, err := m.Back(actor, id, 1+amount/3, height); err == nil {
					receiptIDs = append(receiptIDs, rid)
				}
			}
		case 3:
			if err := m.Stake(actor, amount, height); err == nil {
				stakeReceiptIDs = append(stakeReceiptIDs, m.nextStakeReceiptID-1)
			}
		case 4:
			_, _ = m.BeginUnstake(actor, amount/2, height)
		case 5:
			_, _ = m.ClaimUnstaked(actor, height)
		case 6:
			_, _ = m.ClaimFeeRewards(actor)
		case 7:
			if len(receiptIDs) > 0 {
				rid := receiptIDs[rng.Intn(len(receiptIDs))]
				_ = m.ListBackingReceipt(actor, rid, 1+amount/4)
			}
		case 8:
			if len(receiptIDs) > 0 {
				rid := receiptIDs[rng.Intn(len(receiptIDs))]
				_, _ = m.BuyBackingReceipt(actor, rid)
			}
		case 9:
			if len(receiptIDs) > 0 {
				rid := receiptIDs[rng.Intn(len(receiptIDs))]
				_ = m.CancelReceiptListing(actor, rid)
			}
		case 10:
			if len(bondIDs) > 0 {
				id := bondIDs[rng.Intn(len(bondIDs))]
				_ = m.Settle(id, height)
				_, _ = m.ClaimRefund(actor, id)
			}
		case 11:
			if len(bondIDs) > 0 {
				id := bondIDs[rng.Intn(len(bondIDs))]
				_ = m.Heartbeat(m.Bonds[id].Creator, id, height, "https://example.com/u")
				_, _ = m.ClaimBondBack(actor, id)
			}
		case 12:
			if len(stakeReceiptIDs) > 0 {
				_ = m.ListStakeReceipt(actor, stakeReceiptIDs[rng.Intn(len(stakeReceiptIDs))], 1+amount/4)
			}
		case 13:
			if len(stakeReceiptIDs) > 0 {
				_, _ = m.BuyStakeReceipt(actor, stakeReceiptIDs[rng.Intn(len(stakeReceiptIDs))])
			}
		case 14:
			if len(stakeReceiptIDs) > 0 {
				_ = m.CancelStakeReceiptListing(actor, stakeReceiptIDs[rng.Intn(len(stakeReceiptIDs))])
			}
		}
		if !m.ConservationOK() {
			dust, ok := m.Dust()
			t.Fatalf("op %d: pool conservation broken %+v dust %d ok %v", i, m.Pool, dust, ok)
		}
		if got := marketTotal(m); got != initial {
			t.Fatalf("op %d: total %d want initial %d", i, got, initial)
		}
	}
}

func TestPropertyMarketStakingTrading(t *testing.T) {
	for seed := int64(1); seed <= 500; seed++ {
		runMarketScenario(t, rand.New(rand.NewSource(seed)), 60)
	}
}

func FuzzMarketStakingTrading(f *testing.F) {
	f.Add(int64(1), uint8(60))
	f.Add(int64(42), uint8(200))
	f.Add(int64(-7), uint8(1))
	f.Fuzz(func(t *testing.T, seed int64, ops uint8) {
		runMarketScenario(t, rand.New(rand.NewSource(seed)), int(ops)+1)
	})
}

func TestEngineStakeReceiptTrade(t *testing.T) {
	m := NewMarket()
	m.UnbondingPeriod = 10
	_ = m.Fund("alice", 1_000_000)
	_ = m.Fund("bobo", 1_000_000)
	_ = m.Fund("creator", 1_000_000)
	if err := m.Stake("alice", 50_000, 10); err != nil {
		t.Fatal(err)
	}
	if m.StakeReceipts[1] == nil || m.StakeReceipts[1].Amount != 50_000 {
		t.Fatal("no stake receipt")
	}
	if _, _, err := m.PostBond("creator", 60_000, 60_000, 11, 1000, 100); err != nil {
		t.Fatal(err)
	}
	if got := m.ClaimableRewards("alice"); got != 300 {
		t.Fatalf("claimable %d", got)
	}
	if err := m.ListStakeReceipt("alice", 1, 48_000); err != nil {
		t.Fatal(err)
	}
	if _, err := m.BeginUnstake("alice", 1, 12); err == nil {
		t.Fatal("listed unstake")
	}
	if _, err := m.BuyStakeReceipt("alice", 1); err == nil {
		t.Fatal("own buy")
	}
	if _, err := m.BuyStakeReceipt("bobo", 1); err != nil {
		t.Fatal(err)
	}
	if m.ClaimableRewards("alice") != 300 || m.ClaimableRewards("bobo") != 0 {
		t.Fatal("reward split")
	}
	if _, err := m.BeginUnstake("alice", 1, 13); err == nil {
		t.Fatal("seller unstake")
	}
	if _, err := m.BeginUnstake("bobo", 50_000, 13); err != nil {
		t.Fatal(err)
	}
	if err := m.ListStakeReceipt("bobo", 1, 1); err == nil {
		t.Fatal("unbonding list")
	}
	if got, err := m.ClaimFeeRewards("alice"); err != nil || got != 300 {
		t.Fatalf("claim %d %v", got, err)
	}
	if got, err := m.ClaimUnstaked("bobo", 23); err != nil || got != 50_000 {
		t.Fatalf("principal %d %v", got, err)
	}
	if !m.ConservationOK() {
		t.Fatal("conservation")
	}
}
