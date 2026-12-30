package contract

import (
	"bytes"
	"math"
	"math/big"
	"math/rand"
	"reflect"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
)

// Independent spec restatements (big-int) for fee expectations.
func specCeilBps(amount, bps uint64) uint64 {
	v := new(big.Int).Mul(new(big.Int).SetUint64(amount), new(big.Int).SetUint64(bps))
	v.Add(v, big.NewInt(9999))
	v.Quo(v, big.NewInt(10000))
	return v.Uint64()
}
func specBackingFee(amount uint64) uint64 { return specCeilBps(amount, 100) }
func specBondFee(amount, termBlocks uint64) uint64 {
	bps := uint64(50)
	if amount >= 1_000_000 && termBlocks >= 120_960 {
		bps = 10
	} else if amount >= 100_000 && termBlocks >= 30_240 {
		bps = 25
	}
	return specCeilBps(amount, bps)
}

func bigSetup(t *testing.T) (*Contract, *fakeStore) {
	t.Helper()
	c, fs := setup(t)
	for _, a := range [][]byte{creator, alice, bobo, second} {
		setBalance(t, fs, a, 100_000_000)
	}
	return c, fs
}

// bond id 1: B=60000 C=60000 posted h=100 term 1000 interval 100; bond fee 300.
func bigBond(t *testing.T) (*Contract, *fakeStore) {
	t.Helper()
	c, fs := bigSetup(t)
	mustOK(t, c.DeliverMessageRegisterCreator(&MessageRegisterCreator{CreatorAddress: creator, Handle: "creator"}, fee, 100))
	mustOK(t, c.DeliverMessagePostBond(&MessagePostBond{CreatorAddress: creator, Amount: 60_000, RefundCap: 60_000, TermEndHeight: 1000, HeartbeatInterval: 100}, fee, 100))
	return c, fs
}

func feePoolRecord(t *testing.T, fs *fakeStore) *FeePoolRecord {
	t.Helper()
	pool := &FeePoolRecord{}
	if raw, ok := fs.m[string(KeyForKlesmosFeePool())]; ok {
		if err := Unmarshal(raw, pool); err != nil {
			t.Fatal(err)
		}
	}
	return pool
}

func claimableOf(t *testing.T, fs *fakeStore, a []byte) uint64 {
	t.Helper()
	stake := &StakeRecord{}
	if raw, ok := fs.m[string(KeyForStake(a))]; ok {
		if err := Unmarshal(raw, stake); err != nil {
			t.Fatal(err)
		}
	}
	got, err := claimableRewards(feePoolRecord(t, fs), stake)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestStakingTradingRegistrationNames(t *testing.T) {
	wantTxs := []string{"send", "register_creator", "post_bond", "back", "heartbeat",
		"settle", "claim_refund", "claim_bond_back",
		"klesmos_stake", "claim_fee_rewards", "begin_unstake", "claim_unstaked",
		"list_backing_receipt", "cancel_receipt_listing", "buy_backing_receipt",
		"list_stake_receipt", "cancel_stake_receipt_listing", "buy_stake_receipt"}
	if !reflect.DeepEqual(ContractConfig.SupportedTransactions, wantTxs) {
		t.Fatalf("tx names %v", ContractConfig.SupportedTransactions)
	}
	wantURLs := []string{
		"type.googleapis.com/types.MessageSend",
		"type.googleapis.com/types.MessageRegisterCreator",
		"type.googleapis.com/types.MessagePostBond",
		"type.googleapis.com/types.MessageBack",
		"type.googleapis.com/types.MessageHeartbeat",
		"type.googleapis.com/types.MessageSettle",
		"type.googleapis.com/types.MessageClaimRefund",
		"type.googleapis.com/types.MessageClaimBondBack",
		"type.googleapis.com/types.MessageKlesmosStake",
		"type.googleapis.com/types.MessageClaimFeeRewards",
		"type.googleapis.com/types.MessageBeginUnstake",
		"type.googleapis.com/types.MessageClaimUnstaked",
		"type.googleapis.com/types.MessageListBackingReceipt",
		"type.googleapis.com/types.MessageCancelReceiptListing",
		"type.googleapis.com/types.MessageBuyBackingReceipt",
		"type.googleapis.com/types.MessageListStakeReceipt",
		"type.googleapis.com/types.MessageCancelStakeReceiptListing",
		"type.googleapis.com/types.MessageBuyStakeReceipt",
	}
	if !reflect.DeepEqual(ContractConfig.TransactionTypeUrls, wantURLs) {
		t.Fatalf("type urls %v", ContractConfig.TransactionTypeUrls)
	}
	wantPrefixes := [][]byte{{100}, {101}, {102}, {103}, {104}, {105}, {106}, {107}, {108}}
	if !reflect.DeepEqual(ContractConfig.CustomStatePrefixes, wantPrefixes) {
		t.Fatalf("prefixes %v", ContractConfig.CustomStatePrefixes)
	}
}

func TestStakingCheckTxRoutesAndSigners(t *testing.T) {
	c, _ := bigSetup(t)
	anyMsgs := []struct {
		any    *anypb.Any
		signer []byte
	}{}
	for _, m := range []struct {
		msg    proto.Message
		signer []byte
	}{
		{&MessageKlesmosStake{StakerAddress: alice, Amount: 1000}, alice},
		{&MessageClaimFeeRewards{StakerAddress: alice}, alice},
		{&MessageBeginUnstake{StakerAddress: alice, Amount: 100}, alice},
		{&MessageClaimUnstaked{StakerAddress: alice}, alice},
		{&MessageListBackingReceipt{HolderAddress: alice, ReceiptId: 1, Price: 10}, alice},
		{&MessageCancelReceiptListing{HolderAddress: alice, ReceiptId: 1}, alice},
		{&MessageBuyBackingReceipt{BuyerAddress: bobo, ReceiptId: 1}, bobo},
	} {
		a, err := anypb.New(m.msg)
		if err != nil {
			t.Fatal(err)
		}
		anyMsgs = append(anyMsgs, struct {
			any    *anypb.Any
			signer []byte
		}{a, m.signer})
	}
	for _, tc := range anyMsgs {
		r := c.CheckTx(&PluginCheckRequest{Tx: &Transaction{Msg: tc.any, Fee: fee}, Height: 1})
		if r.Error != nil {
			t.Fatalf("check %s: %v", tc.any.TypeUrl, r.Error)
		}
		if len(r.AuthorizedSigners) != 1 || !bytes.Equal(r.AuthorizedSigners[0], tc.signer) {
			t.Fatalf("check %s signers %v", tc.any.TypeUrl, r.AuthorizedSigners)
		}
	}
	// Invalid shapes rejected at Check.
	if r := c.CheckMessageKlesmosStake(&MessageKlesmosStake{StakerAddress: alice, Amount: MinStakeAmount - 1}); r.Error == nil {
		t.Fatal("below-min stake passed check")
	}
	if r := c.CheckMessageKlesmosStake(&MessageKlesmosStake{StakerAddress: alice[:19], Amount: 1000}); r.Error == nil {
		t.Fatal("bad address stake passed check")
	}
	if r := c.CheckMessageListBackingReceipt(&MessageListBackingReceipt{HolderAddress: alice, ReceiptId: 1, Price: 0}); r.Error == nil {
		t.Fatal("zero price listing passed check")
	}
	if r := c.CheckMessageBuyBackingReceipt(&MessageBuyBackingReceipt{BuyerAddress: alice, ReceiptId: 0}); r.Error == nil {
		t.Fatal("zero receipt buy passed check")
	}
}

func TestStakeEarnsBondAndBackingFeesClaimOnce(t *testing.T) {
	c, fs := bigSetup(t)
	mustOK(t, c.DeliverMessageKlesmosStake(&MessageKlesmosStake{StakerAddress: bobo, Amount: 10_000}, fee, 10))
	mustOK(t, c.DeliverMessageRegisterCreator(&MessageRegisterCreator{CreatorAddress: creator, Handle: "c"}, fee, 100))
	creatorBefore := balance(t, fs, creator)
	mustOK(t, c.DeliverMessagePostBond(&MessagePostBond{CreatorAddress: creator, Amount: 60_000, RefundCap: 60_000, TermEndHeight: 1000, HeartbeatInterval: 100}, fee, 100))
	if got := balance(t, fs, creator); got != creatorBefore-60_000-fee-300 {
		t.Fatalf("creator after post %d (bond fee 300 on top)", got)
	}
	aliceBefore := balance(t, fs, alice)
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 20_000}, fee, 150))
	if got := balance(t, fs, alice); got != aliceBefore-20_000-fee-200 {
		t.Fatalf("alice after back %d (backing fee 200 on top)", got)
	}
	pool := feePoolRecord(t, fs)
	if pool.FeesIn != 500 || pool.Distributed != 500 || pool.Undistributed != 0 || pool.TotalStaked != 10_000 {
		t.Fatalf("pool %+v", pool)
	}
	if got := claimableOf(t, fs, bobo); got != 500 {
		t.Fatalf("claimable %d want 500", got)
	}
	boboBefore := balance(t, fs, bobo)
	mustOK(t, c.DeliverMessageClaimFeeRewards(&MessageClaimFeeRewards{StakerAddress: bobo}, fee, 160))
	if got := balance(t, fs, bobo); got != boboBefore+500-fee {
		t.Fatalf("bobo after reward claim %d want %d", got, boboBefore+500-fee)
	}
	mustErr(t, c.DeliverMessageClaimFeeRewards(&MessageClaimFeeRewards{StakerAddress: bobo}, fee, 161))  // double claim
	mustErr(t, c.DeliverMessageClaimFeeRewards(&MessageClaimFeeRewards{StakerAddress: alice}, fee, 161)) // other's rewards
	if got := klesmosPoolHeld(t, fs); got != 0 {
		t.Fatalf("pool held %d want 0", got)
	}
}

func TestFeesUndistributedThenJoinNextDistribution(t *testing.T) {
	c, fs := bigBond(t) // bond fee 300, nobody staked
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 20_000}, fee, 150))
	pool := feePoolRecord(t, fs)
	if pool.Undistributed != 500 || pool.Distributed != 0 {
		t.Fatalf("pool %+v", pool)
	}
	mustOK(t, c.DeliverMessageKlesmosStake(&MessageKlesmosStake{StakerAddress: bobo, Amount: 10_000}, fee, 160))
	if got := claimableOf(t, fs, bobo); got != 0 {
		t.Fatalf("claimable before next fee %d want 0", got)
	}
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: second, BondId: 1, Amount: 10_000}, fee, 170))
	if got := claimableOf(t, fs, bobo); got != 600 {
		t.Fatalf("claimable %d want 600 (500 carried + 100 new)", got)
	}
}

func TestUnstakeMaturityAndDoubleClaim(t *testing.T) {
	old := UnbondingPeriodBlocks
	UnbondingPeriodBlocks = 10
	defer func() { UnbondingPeriodBlocks = old }()
	if DefaultUnbonding != 30_240 {
		t.Fatalf("production default %d", DefaultUnbonding)
	}
	c, fs := bigSetup(t)
	mustOK(t, c.DeliverMessageKlesmosStake(&MessageKlesmosStake{StakerAddress: alice, Amount: 5_000}, fee, 100))
	mustErr(t, c.DeliverMessageBeginUnstake(&MessageBeginUnstake{StakerAddress: alice, Amount: 5_001}, fee, 110))
	mustErr(t, c.DeliverMessageBeginUnstake(&MessageBeginUnstake{StakerAddress: bobo, Amount: 100}, fee, 110))
	mustOK(t, c.DeliverMessageBeginUnstake(&MessageBeginUnstake{StakerAddress: alice, Amount: 2_000}, fee, 110))
	mustErr(t, c.DeliverMessageClaimUnstaked(&MessageClaimUnstaked{StakerAddress: alice}, fee, 119))
	before := balance(t, fs, alice)
	mustOK(t, c.DeliverMessageClaimUnstaked(&MessageClaimUnstaked{StakerAddress: alice}, fee, 120))
	if got := balance(t, fs, alice); got != before+2_000-fee {
		t.Fatalf("claim unstaked balance %d want %d", got, before+2_000-fee)
	}
	mustErr(t, c.DeliverMessageClaimUnstaked(&MessageClaimUnstaked{StakerAddress: alice}, fee, 121)) // twice
	mustOK(t, c.DeliverMessageBeginUnstake(&MessageBeginUnstake{StakerAddress: alice, Amount: 3_000}, fee, 130))
	mustErr(t, c.DeliverMessageBeginUnstake(&MessageBeginUnstake{StakerAddress: alice, Amount: 1}, fee, 131)) // unstake twice beyond stake
	mustErr(t, c.DeliverMessageClaimUnstaked(&MessageClaimUnstaked{StakerAddress: bobo}, fee, 10_000))        // other's
}

func TestStakeCyclingContractNoDoubleCount(t *testing.T) {
	old := UnbondingPeriodBlocks
	UnbondingPeriodBlocks = 10
	defer func() { UnbondingPeriodBlocks = old }()
	c, fs := bigSetup(t)
	mustOK(t, c.DeliverMessageKlesmosStake(&MessageKlesmosStake{StakerAddress: bobo, Amount: 10_000}, fee, 10))
	mustOK(t, c.DeliverMessageRegisterCreator(&MessageRegisterCreator{CreatorAddress: creator, Handle: "c"}, fee, 100))
	mustOK(t, c.DeliverMessagePostBond(&MessagePostBond{CreatorAddress: creator, Amount: 60_000, RefundCap: 60_000, TermEndHeight: 1000, HeartbeatInterval: 100}, fee, 100)) // fee 300
	mustOK(t, c.DeliverMessageBeginUnstake(&MessageBeginUnstake{StakerAddress: bobo, Amount: 10_000}, fee, 110))
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 20_000}, fee, 150)) // fee 200 undistributed
	if got := claimableOf(t, fs, bobo); got != 300 {
		t.Fatalf("banked claimable %d want 300", got)
	}
	mustOK(t, c.DeliverMessageKlesmosStake(&MessageKlesmosStake{StakerAddress: bobo, Amount: 10_000}, fee, 160))
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: second, BondId: 1, Amount: 10_000}, fee, 170)) // fee 100 + carried 200
	if got := claimableOf(t, fs, bobo); got != 600 {
		t.Fatalf("claimable %d want 600", got)
	}
	before := balance(t, fs, bobo)
	mustOK(t, c.DeliverMessageClaimFeeRewards(&MessageClaimFeeRewards{StakerAddress: bobo}, fee, 180))
	if got := balance(t, fs, bobo); got != before+600-fee {
		t.Fatalf("reward claim balance %d", got)
	}
	mustErr(t, c.DeliverMessageClaimFeeRewards(&MessageClaimFeeRewards{StakerAddress: bobo}, fee, 181))
}

func TestReceiptTradingContractLifecycle(t *testing.T) {
	c, fs := bigBond(t)
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 20_000}, fee, 150))
	receipt := &ReceiptRecord{}
	if err := Unmarshal(fs.m[string(KeyForReceipt(1))], receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.Amount != 20_000 || !bytes.Equal(receipt.HolderAddress, alice) || receipt.ListingPrice != 0 {
		t.Fatalf("receipt %+v", receipt)
	}
	mustErr(t, c.DeliverMessageListBackingReceipt(&MessageListBackingReceipt{HolderAddress: bobo, ReceiptId: 1, Price: 19_000}, fee, 151))
	mustOK(t, c.DeliverMessageListBackingReceipt(&MessageListBackingReceipt{HolderAddress: alice, ReceiptId: 1, Price: 19_000}, fee, 151))
	mustErr(t, c.DeliverMessageBuyBackingReceipt(&MessageBuyBackingReceipt{BuyerAddress: alice, ReceiptId: 1}, fee, 152)) // own
	aliceBefore, boboBefore := balance(t, fs, alice), balance(t, fs, bobo)
	mustOK(t, c.DeliverMessageBuyBackingReceipt(&MessageBuyBackingReceipt{BuyerAddress: bobo, ReceiptId: 1}, fee, 152))
	if balance(t, fs, alice) != aliceBefore+19_000 || balance(t, fs, bobo) != boboBefore-19_000-fee {
		t.Fatal("sale payment wrong")
	}
	// Concurrent-buy logic at contract level: sequential second buy must fail,
	// state unchanged.
	before := propSnapshot(fs)
	mustErr(t, c.DeliverMessageBuyBackingReceipt(&MessageBuyBackingReceipt{BuyerAddress: second, ReceiptId: 1}, fee, 153))
	if !reflect.DeepEqual(before, propSnapshot(fs)) {
		t.Fatal("failed second buy mutated state")
	}
	mustOK(t, c.DeliverMessageSettle(&MessageSettle{CallerAddress: alice, BondId: 1}, fee, 201))
	mustErr(t, c.DeliverMessageListBackingReceipt(&MessageListBackingReceipt{HolderAddress: bobo, ReceiptId: 1, Price: 1}, fee, 202))
	mustErr(t, c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: alice, BondId: 1}, fee, 202)) // seller
	boboBefore = balance(t, fs, bobo)
	mustOK(t, c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: bobo, BondId: 1}, fee, 202))
	if got := balance(t, fs, bobo); got != boboBefore+20_000-fee {
		t.Fatalf("buyer exact refund balance %d want %d", got, boboBefore+20_000-fee)
	}
	mustErr(t, c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: bobo, BondId: 1}, fee, 203)) // double
}

func TestReceiptCancelRepriceAndBuyAfterSettle(t *testing.T) {
	c, fs := bigBond(t)
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 5_000}, fee, 150))
	mustOK(t, c.DeliverMessageListBackingReceipt(&MessageListBackingReceipt{HolderAddress: alice, ReceiptId: 1, Price: 4_000}, fee, 151))
	mustOK(t, c.DeliverMessageListBackingReceipt(&MessageListBackingReceipt{HolderAddress: alice, ReceiptId: 1, Price: 4_500}, fee, 152)) // reprice
	mustErr(t, c.DeliverMessageCancelReceiptListing(&MessageCancelReceiptListing{HolderAddress: bobo, ReceiptId: 1}, fee, 153))
	mustOK(t, c.DeliverMessageCancelReceiptListing(&MessageCancelReceiptListing{HolderAddress: alice, ReceiptId: 1}, fee, 153))
	mustErr(t, c.DeliverMessageCancelReceiptListing(&MessageCancelReceiptListing{HolderAddress: alice, ReceiptId: 1}, fee, 154))
	mustErr(t, c.DeliverMessageBuyBackingReceipt(&MessageBuyBackingReceipt{BuyerAddress: bobo, ReceiptId: 1}, fee, 154))
	mustOK(t, c.DeliverMessageListBackingReceipt(&MessageListBackingReceipt{HolderAddress: alice, ReceiptId: 1, Price: 4_000}, fee, 155))
	mustOK(t, c.DeliverMessageSettle(&MessageSettle{CallerAddress: alice, BondId: 1}, fee, 201))
	mustErr(t, c.DeliverMessageBuyBackingReceipt(&MessageBuyBackingReceipt{BuyerAddress: bobo, ReceiptId: 1}, fee, 202)) // expired
	_ = fs
}

func TestClaimRefundSumsMultipleReceiptsHeld(t *testing.T) {
	c, fs := bigBond(t)
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 5_000}, fee, 150)) // receipt 1
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: bobo, BondId: 1, Amount: 7_000}, fee, 150))  // receipt 2
	mustOK(t, c.DeliverMessageListBackingReceipt(&MessageListBackingReceipt{HolderAddress: bobo, ReceiptId: 2, Price: 6_000}, fee, 151))
	mustOK(t, c.DeliverMessageBuyBackingReceipt(&MessageBuyBackingReceipt{BuyerAddress: alice, ReceiptId: 2}, fee, 152))
	mustOK(t, c.DeliverMessageSettle(&MessageSettle{CallerAddress: alice, BondId: 1}, fee, 201))
	before := balance(t, fs, alice)
	mustOK(t, c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: alice, BondId: 1}, fee, 202))
	if got := balance(t, fs, alice); got != before+12_000-fee {
		t.Fatalf("multi-receipt refund balance %d want %d", got, before+12_000-fee)
	}
	mustErr(t, c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: bobo, BondId: 1}, fee, 202))
}

func TestBondTierFeeEdgesContract(t *testing.T) {
	cases := []struct {
		amount, term uint64
		tier, fee    uint64
	}{
		{99_999, 100 + 30_240, 1, 500},
		{100_000, 100 + 30_239, 1, 500},
		{100_000, 100 + 30_240, 2, 250},
		{999_999, 100 + 120_960, 2, 2500},
		{1_000_000, 100 + 120_959, 2, 2500},
		{1_000_000, 100 + 120_960, 3, 1000},
	}
	for _, tc := range cases {
		c, fs := bigSetup(t)
		setBalance(t, fs, creator, 100_000_000)
		mustOK(t, c.DeliverMessageRegisterCreator(&MessageRegisterCreator{CreatorAddress: creator, Handle: "c"}, fee, 100))
		mustOK(t, c.DeliverMessagePostBond(&MessagePostBond{CreatorAddress: creator, Amount: tc.amount, RefundCap: tc.amount, TermEndHeight: tc.term, HeartbeatInterval: 100}, fee, 100))
		bond := &BondRecord{}
		if err := Unmarshal(fs.m[string(KeyForBond(1))], bond); err != nil {
			t.Fatal(err)
		}
		if bond.Tier != tc.tier || bond.BondFeePaid != tc.fee {
			t.Fatalf("amount %d term %d: tier %d fee %d want tier %d fee %d",
				tc.amount, tc.term, bond.Tier, bond.BondFeePaid, tc.tier, tc.fee)
		}
	}
}

func TestSmallDepositFeeRoundingContract(t *testing.T) {
	c, fs := bigBond(t)
	heldBefore := klesmosPoolHeld(t, fs)
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 1}, fee, 150))
	if got := klesmosPoolHeld(t, fs) - heldBefore; got != 1 {
		t.Fatalf("back 1 fee %d want 1 (ceil)", got)
	}
	mustOK(t, c.DeliverMessageBack(&MessageBack{BackerAddress: alice, BondId: 1, Amount: 101}, fee, 150))
	if got := klesmosPoolHeld(t, fs) - heldBefore; got != 3 {
		t.Fatalf("back 1+101 fees %d want 1+2=3", got)
	}
}

func TestStakeZeroHugeOverflowContract(t *testing.T) {
	c, fs := bigSetup(t)
	mustErr(t, c.DeliverMessageKlesmosStake(&MessageKlesmosStake{StakerAddress: alice, Amount: 0}, fee, 1))
	mustErr(t, c.DeliverMessageKlesmosStake(&MessageKlesmosStake{StakerAddress: alice, Amount: MinStakeAmount - 1}, fee, 1))
	mustErr(t, c.DeliverMessageKlesmosStake(&MessageKlesmosStake{StakerAddress: alice, Amount: math.MaxUint64}, fee, 1))
	setBalance(t, fs, alice, math.MaxUint64)
	mustErr(t, c.DeliverMessageKlesmosStake(&MessageKlesmosStake{StakerAddress: alice, Amount: math.MaxUint64}, fee, 1)) // amount+fee overflow guard
	mustOK(t, c.DeliverMessageKlesmosStake(&MessageKlesmosStake{StakerAddress: alice, Amount: math.MaxUint64 - fee}, fee, 1))
	mustErr(t, c.DeliverMessageKlesmosStake(&MessageKlesmosStake{StakerAddress: alice, Amount: MinStakeAmount}, fee, 2)) // stake overflow / funds
}

// contractTotal sums balances + network pool + protocol pool held + stakes +
// unclaimed unbonds + bond escrow reserved, from raw state.
func contractTotal(t *testing.T, fs *fakeStore, actors [][]byte) uint64 {
	t.Helper()
	var total uint64
	for _, a := range actors {
		total += balance(t, fs, a)
	}
	total += poolBalance(t, fs) + klesmosPoolHeld(t, fs)
	bonds := map[uint64]*BondRecord{}
	for k, raw := range fs.m {
		key := []byte(k)
		switch {
		case bytes.HasPrefix(key, JoinLenPrefix(stakePrefix)):
			s := &StakeRecord{}
			if err := Unmarshal(raw, s); err == nil {
				total += s.Amount
			}
		case bytes.HasPrefix(key, JoinLenPrefix(unbondPrefix)):
			u := &UnbondRecord{}
			if err := Unmarshal(raw, u); err == nil && !u.Claimed {
				total += u.Amount
			}
		case bytes.HasPrefix(key, BondPrefix()):
			b := &BondRecord{}
			if err := Unmarshal(raw, b); err == nil {
				bonds[b.Id] = b
			}
		}
	}
	receipts := []*ReceiptRecord{}
	for k, raw := range fs.m {
		if bytes.HasPrefix([]byte(k), ReceiptPrefix()) {
			r := &ReceiptRecord{}
			if err := Unmarshal(raw, r); err == nil {
				receipts = append(receipts, r)
			}
		}
	}
	for id, b := range bonds {
		if !b.Settled {
			total += b.Amount
			continue
		}
		if b.Missed {
			for _, r := range receipts {
				if r.BondId == id && !r.Claimed {
					total += r.Amount
				}
			}
			if !b.BondReturned {
				total += b.Amount - b.TotalCovered
			}
		} else if !b.BondReturned {
			total += b.Amount
		}
	}
	return total
}

func runStakingScenario(t *testing.T, rng *rand.Rand, ops int) {
	t.Helper()
	old := UnbondingPeriodBlocks
	UnbondingPeriodBlocks = 20
	defer func() { UnbondingPeriodBlocks = old }()
	c, fs := setup(t)
	actors := [][]byte{creator, alice, bobo, second}
	var initial uint64
	for _, a := range actors {
		setBalance(t, fs, a, 5_000_000)
		initial += 5_000_000
	}
	height := uint64(100)
	var bondIDs, receiptIDs []uint64
	nextReceipt := uint64(1)
	for i := 0; i < ops; i++ {
		height += uint64(rng.Intn(30))
		actor := actors[rng.Intn(len(actors))]
		amount := uint64(rng.Intn(30_000))
		before := propSnapshot(fs)
		var resp *PluginDeliverResponse
		switch rng.Intn(12) {
		case 0:
			resp = c.DeliverMessageRegisterCreator(&MessageRegisterCreator{CreatorAddress: actor, Handle: "c"}, fee, height)
		case 1:
			resp = c.DeliverMessagePostBond(&MessagePostBond{CreatorAddress: actor, Amount: 1 + amount, RefundCap: 1 + amount/2, TermEndHeight: height + 500, HeartbeatInterval: 100}, fee, height)
			if resp.Error == nil {
				bondIDs = append(bondIDs, uint64(len(bondIDs))+1)
			}
		case 2, 3:
			id := uint64(1 + rng.Intn(3))
			resp = c.DeliverMessageBack(&MessageBack{BackerAddress: actor, BondId: id, Amount: 1 + amount/3}, fee, height)
			if resp.Error == nil {
				receiptIDs = append(receiptIDs, nextReceipt)
				nextReceipt++
			}
		case 4:
			resp = c.DeliverMessageKlesmosStake(&MessageKlesmosStake{StakerAddress: actor, Amount: amount}, fee, height)
		case 5:
			resp = c.DeliverMessageBeginUnstake(&MessageBeginUnstake{StakerAddress: actor, Amount: amount / 2}, fee, height)
		case 6:
			resp = c.DeliverMessageClaimUnstaked(&MessageClaimUnstaked{StakerAddress: actor}, fee, height)
		case 7:
			resp = c.DeliverMessageClaimFeeRewards(&MessageClaimFeeRewards{StakerAddress: actor}, fee, height)
		case 8:
			rid := uint64(1 + rng.Intn(5))
			resp = c.DeliverMessageListBackingReceipt(&MessageListBackingReceipt{HolderAddress: actor, ReceiptId: rid, Price: 1 + amount/4}, fee, height)
		case 9:
			rid := uint64(1 + rng.Intn(5))
			resp = c.DeliverMessageBuyBackingReceipt(&MessageBuyBackingReceipt{BuyerAddress: actor, ReceiptId: rid}, fee, height)
		case 10:
			rid := uint64(1 + rng.Intn(5))
			resp = c.DeliverMessageCancelReceiptListing(&MessageCancelReceiptListing{HolderAddress: actor, ReceiptId: rid}, fee, height)
		case 11:
			id := uint64(1 + rng.Intn(3))
			if rng.Intn(2) == 0 {
				resp = c.DeliverMessageSettle(&MessageSettle{CallerAddress: actor, BondId: id}, fee, height)
			} else if rng.Intn(2) == 0 {
				resp = c.DeliverMessageClaimRefund(&MessageClaimRefund{BackerAddress: actor, BondId: id}, fee, height)
			} else {
				resp = c.DeliverMessageClaimBondBack(&MessageClaimBondBack{CreatorAddress: actor, BondId: id}, fee, height)
			}
		}
		if resp.Error != nil && !reflect.DeepEqual(before, propSnapshot(fs)) {
			t.Fatalf("op %d rejected tx mutated state", i)
		}
		if got := contractTotal(t, fs, actors); got != initial {
			t.Fatalf("op %d: conservation total %d want %d", i, got, initial)
		}
		pool := feePoolRecord(t, fs)
		if pool.FeesIn != pool.Undistributed+pool.Distributed {
			t.Fatalf("op %d: pool accounting %+v", i, pool)
		}
		var claimable uint64
		for _, a := range actors {
			claimable += claimableOf(t, fs, a)
		}
		if claimable > pool.Distributed-pool.RewardsClaimed {
			t.Fatalf("op %d: claimable %d exceeds distributed-claimed %d (dust negative)",
				i, claimable, pool.Distributed-pool.RewardsClaimed)
		}
	}
	_ = bondIDs
	_ = receiptIDs
}

func TestPropertyStakingTradingContract(t *testing.T) {
	for seed := int64(1); seed <= 300; seed++ {
		runStakingScenario(t, rand.New(rand.NewSource(seed)), 60)
	}
}

func FuzzStakingTradingContract(f *testing.F) {
	f.Add(int64(1), uint8(60))
	f.Add(int64(42), uint8(200))
	f.Add(int64(-7), uint8(1))
	f.Fuzz(func(t *testing.T, seed int64, ops uint8) {
		runStakingScenario(t, rand.New(rand.NewSource(seed)), int(ops)+1)
	})
}

func TestDeliverTxRoutesNewTransactions(t *testing.T) {
	c, fs := bigSetup(t)
	stakeAny, err := anypb.New(&MessageKlesmosStake{StakerAddress: alice, Amount: 1000})
	if err != nil {
		t.Fatal(err)
	}
	r := c.DeliverTx(&PluginDeliverRequest{Tx: &Transaction{Msg: stakeAny, Fee: fee}, Height: 10})
	if r.Error != nil {
		t.Fatalf("deliver klesmos_stake via DeliverTx: %v", r.Error)
	}
	if got := claimableOf(t, fs, alice); got != 0 {
		t.Fatalf("claimable %d want 0", got)
	}
	claimAny, _ := anypb.New(&MessageClaimFeeRewards{StakerAddress: alice})
	r = c.DeliverTx(&PluginDeliverRequest{Tx: &Transaction{Msg: claimAny, Fee: fee}, Height: 11})
	if r.Error == nil {
		t.Fatal("claim with no rewards succeeded via DeliverTx")
	}
}

func TestStakingRPCJSONShapes(t *testing.T) {
	pool := FeePoolToJSON(&FeePoolRecord{TotalStaked: 1000, FeesIn: 500, Distributed: 500, RewardsClaimed: 125})
	if pool.Held != 375 || pool.AccPerShare != "0" {
		t.Fatalf("pool json %+v", pool)
	}
	rec := ReceiptToJSON(&ReceiptRecord{Id: 7, BondId: 3, Amount: 20000, HolderAddress: alice,
		OriginalBackerAddress: bobo, ListingPrice: 19000, CreatedHeight: 150})
	if rec.ID != 7 || rec.BondID != 3 || rec.ListingPrice != 19000 || len(rec.HolderAddress) != 40 {
		t.Fatalf("receipt json %+v", rec)
	}
	unbond := UnbondToJSON(&UnbondRecord{Id: 2, OwnerAddress: alice, Amount: 500, StartedHeight: 10, MaturityHeight: 30250})
	if unbond.MaturityHeight != 30250 || unbond.Claimed {
		t.Fatalf("unbond json %+v", unbond)
	}
	bond := BondToJSON(&BondRecord{Id: 1, CreatorAddress: creator, Amount: 100000, RefundCap: 100000,
		RaiseCap: 100000, BondFeePaid: 250, Tier: 2})
	if bond.BondFeePaid != 250 || bond.Tier != 2 {
		t.Fatalf("bond json %+v", bond)
	}
}
