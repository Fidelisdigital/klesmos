package contract

import (
	"bytes"
	"strings"
	"testing"
)

func stakeReceiptOf(t *testing.T, fs *fakeStore, id uint64) *StakeReceiptRecord {
	t.Helper()
	rec := &StakeReceiptRecord{}
	raw, ok := fs.m[string(KeyForStakeReceipt(id))]
	if !ok {
		t.Fatalf("stake receipt %d missing", id)
	}
	if err := Unmarshal(raw, rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestStakeReceiptTradeTransfersPrincipalAndFutureRewards(t *testing.T) {
	c, fs := bigSetup(t)
	mustOK(t, c.DeliverMessageKlesmosStake(&MessageKlesmosStake{StakerAddress: alice, Amount: 50_000}, fee, 10))
	rec := stakeReceiptOf(t, fs, 1)
	if rec.Amount != 50_000 || !bytes.Equal(rec.HolderAddress, alice) || rec.Status != StakeReceiptActive {
		t.Fatalf("receipt %+v", rec)
	}
	// fee while alice staked: bond fee 300
	mustOK(t, c.DeliverMessageRegisterCreator(&MessageRegisterCreator{CreatorAddress: creator, Handle: "c"}, fee, 11))
	mustOK(t, c.DeliverMessagePostBond(&MessagePostBond{CreatorAddress: creator, Amount: 60_000, RefundCap: 60_000, TermEndHeight: 1000, HeartbeatInterval: 100}, fee, 11))
	if got := claimableOf(t, fs, alice); got != 300 {
		t.Fatalf("alice claimable %d want 300", got)
	}
	mustOK(t, c.DeliverMessageListStakeReceipt(&MessageListStakeReceipt{HolderAddress: alice, StakeReceiptId: 1, Price: 48_000}, fee, 12))
	// listed cannot unstake; own-buy rejected; stranger cannot cancel
	if r := c.DeliverMessageBeginUnstake(&MessageBeginUnstake{StakerAddress: alice, Amount: 1}, fee, 12); r.Error == nil {
		t.Fatal("listed unstake passed")
	}
	if r := c.DeliverMessageBuyStakeReceipt(&MessageBuyStakeReceipt{BuyerAddress: alice, StakeReceiptId: 1}, fee, 12); r.Error == nil {
		t.Fatal("own buy passed")
	}
	if r := c.DeliverMessageCancelStakeReceiptListing(&MessageCancelStakeReceiptListing{HolderAddress: bobo, StakeReceiptId: 1}, fee, 12); r.Error == nil {
		t.Fatal("stranger cancel passed")
	}
	aliceBefore, boboBefore := balance(t, fs, alice), balance(t, fs, bobo)
	mustOK(t, c.DeliverMessageBuyStakeReceipt(&MessageBuyStakeReceipt{BuyerAddress: bobo, StakeReceiptId: 1}, fee, 13))
	if balance(t, fs, alice) != aliceBefore+48_000 || balance(t, fs, bobo) != boboBefore-48_000-fee {
		t.Fatal("price payment wrong")
	}
	rec = stakeReceiptOf(t, fs, 1)
	if !bytes.Equal(rec.HolderAddress, bobo) || rec.ListingPrice != 0 {
		t.Fatalf("holder %+v", rec)
	}
	// seller keeps 300 banked; buyer starts at 0, earns next fee
	if got := claimableOf(t, fs, alice); got != 300 {
		t.Fatalf("seller banked %d want 300", got)
	}
	if got := claimableOf(t, fs, bobo); got != 0 {
		t.Fatalf("buyer claimable %d want 0", got)
	}
	// seller cannot unstake sold principal; buyer can
	if r := c.DeliverMessageBeginUnstake(&MessageBeginUnstake{StakerAddress: alice, Amount: 1}, fee, 14); r.Error == nil {
		t.Fatal("seller unstake passed")
	}
	mustOK(t, c.DeliverMessageBeginUnstake(&MessageBeginUnstake{StakerAddress: bobo, Amount: 50_000}, fee, 14))
	if stakeReceiptOf(t, fs, 1).Status != StakeReceiptUnbonding {
		t.Fatal("receipt not unbonding")
	}
	// unbonding receipt cannot list/buy
	if r := c.DeliverMessageListStakeReceipt(&MessageListStakeReceipt{HolderAddress: bobo, StakeReceiptId: 1, Price: 1}, fee, 15); r.Error == nil {
		t.Fatal("unbonding list passed")
	}
	if r := c.DeliverMessageBuyStakeReceipt(&MessageBuyStakeReceipt{BuyerAddress: alice, StakeReceiptId: 1}, fee, 15); r.Error == nil {
		t.Fatal("unbonding buy passed")
	}
	// seller claims banked rewards exactly
	bal := balance(t, fs, alice)
	mustOK(t, c.DeliverMessageClaimFeeRewards(&MessageClaimFeeRewards{StakerAddress: alice}, fee, 16))
	if balance(t, fs, alice) != bal+300-fee {
		t.Fatal("seller reward claim wrong")
	}
	// buyer claims principal after maturity
	bal = balance(t, fs, bobo)
	mustOK(t, c.DeliverMessageClaimUnstaked(&MessageClaimUnstaked{StakerAddress: bobo}, fee, 14+UnbondingPeriodBlocks))
	if balance(t, fs, bobo) != bal+50_000-fee {
		t.Fatal("buyer principal claim wrong")
	}
	if stakeReceiptOf(t, fs, 1).Status != StakeReceiptClaimed {
		t.Fatal("receipt not claimed")
	}
	if feePoolRecord(t, fs).TotalStaked != 0 {
		t.Fatal("pool total not zero")
	}
}

func TestStakeReceiptPartialUnstakeSplits(t *testing.T) {
	c, fs := bigSetup(t)
	mustOK(t, c.DeliverMessageKlesmosStake(&MessageKlesmosStake{StakerAddress: alice, Amount: 50_000}, fee, 10))
	mustOK(t, c.DeliverMessageBeginUnstake(&MessageBeginUnstake{StakerAddress: alice, Amount: 20_000}, fee, 11))
	r1 := stakeReceiptOf(t, fs, 1)
	r2 := stakeReceiptOf(t, fs, 2)
	if r1.Amount != 30_000 || r1.Status != StakeReceiptActive || r2.Amount != 20_000 || r2.Status != StakeReceiptUnbonding {
		t.Fatalf("split r1=%+v r2=%+v", r1, r2)
	}
	// cancel listing flow
	mustOK(t, c.DeliverMessageListStakeReceipt(&MessageListStakeReceipt{HolderAddress: alice, StakeReceiptId: 1, Price: 29_000}, fee, 12))
	mustOK(t, c.DeliverMessageCancelStakeReceiptListing(&MessageCancelStakeReceiptListing{HolderAddress: alice, StakeReceiptId: 1}, fee, 13))
	if stakeReceiptOf(t, fs, 1).ListingPrice != 0 {
		t.Fatal("listing not cancelled")
	}
}

func TestHeartbeatProofErrorNamesProof(t *testing.T) {
	c, _ := bigSetup(t)
	r := c.CheckMessageHeartbeat(&MessageHeartbeat{CreatorAddress: creator, BondId: 1, Proof: ""})
	if r.Error == nil || !strings.Contains(r.Error.Msg, "proof is required") {
		t.Fatalf("check error %+v", r.Error)
	}
	d := c.DeliverMessageHeartbeat(&MessageHeartbeat{CreatorAddress: creator, BondId: 1, Proof: "javascript:alert(1)"}, fee, 10)
	if d.Error == nil || !strings.Contains(d.Error.Msg, "proof is required") {
		t.Fatalf("deliver error %+v", d.Error)
	}
}
