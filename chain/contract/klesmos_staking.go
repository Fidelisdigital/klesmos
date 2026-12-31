package contract

import (
	"bytes"
	"math"
	"math/big"
	"os"
	"sort"
	"strconv"
)

// Klesmos fee-share staking + backing-receipt trading (plugin layer; engine
// mirror in engine/staking.go). Distinct Klesmos transaction names:
// klesmos_stake, claim_fee_rewards, begin_unstake, claim_unstaked,
// list_backing_receipt, cancel_receipt_listing, buy_backing_receipt.
//
// Money rules: protocol fees are the only reward source. Backing fee 1% on
// top of the deposit; bond fee tiered 0.5%/0.25%/0.1% on top of the bond.
// Fees round UP to the next whole unit (backing 1 pays 1, backing 101 pays
// 2), are never taken out of deposit/bond, and are not refunded. Stakers
// earn only fees collected while staked, pro rata via an accumulator;
// fees collected while nobody is staked stay undistributed in the pool and
// join the next distribution. No own token, no promised yield, no slashing:
// stake never backs refunds, the bond alone does.

var (
	stakePrefix   = []byte{104}
	feePoolPrefix = []byte{105}
	unbondPrefix  = []byte{106}
	receiptPrefix = []byte{107}
)

func KeyForStake(addr []byte) []byte { return JoinLenPrefix(stakePrefix, addr) }
func KeyForKlesmosFeePool() []byte   { return JoinLenPrefix(feePoolPrefix, []byte("pool")) }
func KeyForUnbond(owner []byte, id uint64) []byte {
	return JoinLenPrefix(unbondPrefix, owner, formatUint64(id))
}
func UnbondPrefixForOwner(owner []byte) []byte { return JoinLenPrefix(unbondPrefix, owner) }
func KeyForReceipt(id uint64) []byte           { return JoinLenPrefix(receiptPrefix, formatUint64(id)) }
func ReceiptPrefix() []byte                    { return JoinLenPrefix(receiptPrefix) }

const (
	BackingFeeBps    = 100 // 1%
	BondFeeBpsTier1  = 50  // 0.5%
	BondFeeBpsTier2  = 25  // 0.25%: amount >= 100,000 and term >= 30,240 blocks
	BondFeeBpsTier3  = 10  // 0.1%:  amount >= 1,000,000 and term >= 120,960 blocks
	Tier2MinAmount   = 100_000
	Tier2MinTerm     = 30_240 // at reference 20s/block; scaled by BlockTimeMS
	Tier3MinAmount   = 1_000_000
	Tier3MinTerm     = 120_960
	MinStakeAmount   = 100
	DefaultUnbonding = 30_240 // blocks, about a week at 20s/block
	maxRangeScan     = 100_000
)

// UnbondingPeriodBlocks is the unbonding period applied by begin_unstake.
// Production default is 30,240 blocks. A local proof chain may set
// KLESMOS_UNBONDING_BLOCKS to a shorter period so maturity can be proven
// without waiting a week; the value in force is disclosed on the stake RPC.
var BlockTimeMS = blockTimeFromEnv()
func blockTimeFromEnv() uint64 {
	if n, err := strconv.ParseUint(os.Getenv("KLESMOS_BLOCK_TIME_MS"), 10, 64); err == nil && n > 0 { return n }
	return 20_000
}
func blocksForDuration(durationMS uint64) uint64 { return (durationMS + BlockTimeMS - 1) / BlockTimeMS }
func tier2MinTermBlocks() uint64 { return blocksForDuration(7 * 24 * 3600 * 1000) }
func tier3MinTermBlocks() uint64 { return blocksForDuration(28 * 24 * 3600 * 1000) }
func defaultUnbondingBlocks() uint64 { return blocksForDuration(7 * 24 * 3600 * 1000) }
var UnbondingPeriodBlocks = unbondingFromEnv()

func unbondingFromEnv() uint64 {
	if v := os.Getenv("KLESMOS_UNBONDING_BLOCKS"); v != "" {
		if n, err := strconv.ParseUint(v, 10, 64); err == nil && n > 0 {
			return n
		}
	}
	return defaultUnbondingBlocks()
}

// ceilBpsFee returns ceil(amount*bps/10000), overflow-safe for bps <= 10000.
func ceilBpsFee(amount, bps uint64) uint64 {
	fee := amount/10_000*bps + (amount%10_000*bps+9_999)/10_000
	if amount > 0 && fee == 0 {
		return 1
	}
	return fee
}

func backingFee(amount uint64) uint64 { return ceilBpsFee(amount, BackingFeeBps) }

func bondTier(amount, termBlocks uint64) uint64 {
	if amount >= Tier3MinAmount && termBlocks >= tier3MinTermBlocks() {
		return 3
	}
	if amount >= Tier2MinAmount && termBlocks >= tier2MinTermBlocks() {
		return 2
	}
	return 1
}

func bondFee(amount, termBlocks uint64) uint64 {
	switch bondTier(amount, termBlocks) {
	case 3:
		return ceilBpsFee(amount, BondFeeBpsTier3)
	case 2:
		return ceilBpsFee(amount, BondFeeBpsTier2)
	default:
		return ceilBpsFee(amount, BondFeeBpsTier1)
	}
}

var accScale = new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil)

func parseBig(s string) (*big.Int, bool) {
	if s == "" {
		return new(big.Int), true
	}
	v, ok := new(big.Int).SetString(s, 10)
	return v, ok && v.Sign() >= 0
}

// addProtocolFee routes a collected fee into the pool record. Caller saves.
func addProtocolFee(pool *FeePoolRecord, fee uint64) *PluginError {
	if fee == 0 {
		return nil
	}
	if pool.FeesIn > math.MaxUint64-fee {
		return ErrInvalidAmount()
	}
	acc, ok := parseBig(pool.AccPerShare)
	if !ok {
		return errResp(40, "fee pool accumulator corrupt").Error
	}
	pool.FeesIn += fee
	if pool.TotalStaked == 0 {
		pool.Undistributed += fee
		return nil
	}
	amount := fee + pool.Undistributed
	pool.Undistributed = 0
	pool.Distributed += amount
	inc := new(big.Int).Mul(new(big.Int).SetUint64(amount), accScale)
	inc.Quo(inc, new(big.Int).SetUint64(pool.TotalStaked))
	acc.Add(acc, inc)
	pool.AccPerShare = acc.String()
	return nil
}

func pendingRewards(pool *FeePoolRecord, stake *StakeRecord) (uint64, *PluginError) {
	if stake == nil || stake.Amount == 0 {
		return 0, nil
	}
	acc, ok := parseBig(pool.AccPerShare)
	if !ok {
		return 0, errResp(40, "fee pool accumulator corrupt").Error
	}
	debt, ok := parseBig(stake.RewardDebt)
	if !ok {
		return 0, errResp(40, "stake reward debt corrupt").Error
	}
	entitled := new(big.Int).Mul(new(big.Int).SetUint64(stake.Amount), acc)
	entitled.Quo(entitled, accScale)
	entitled.Sub(entitled, debt)
	if entitled.Sign() <= 0 {
		return 0, nil
	}
	if !entitled.IsUint64() {
		return 0, ErrInvalidAmount()
	}
	return entitled.Uint64(), nil
}

func resetRewardDebt(pool *FeePoolRecord, stake *StakeRecord) *PluginError {
	acc, ok := parseBig(pool.AccPerShare)
	if !ok {
		return errResp(40, "fee pool accumulator corrupt").Error
	}
	// Debt rounds UP so entitlements can never exceed distributed fees
	// by rounding (see engine mirror); dust stays in the pool.
	debt := new(big.Int).Mul(new(big.Int).SetUint64(stake.Amount), acc)
	debt.Add(debt, new(big.Int).Sub(accScale, big.NewInt(1)))
	debt.Quo(debt, accScale)
	stake.RewardDebt = debt.String()
	return nil
}

// settleStakeRewards banks pending rewards before a stake change so cycling
// stake/unstake/re-stake can never double-count a fee.
func settleStakeRewards(pool *FeePoolRecord, stake *StakeRecord) *PluginError {
	pending, err := pendingRewards(pool, stake)
	if err != nil {
		return err
	}
	stake.BankedRewards += pending
	return nil
}

func claimableRewards(pool *FeePoolRecord, stake *StakeRecord) (uint64, *PluginError) {
	if stake == nil {
		return 0, nil
	}
	pending, err := pendingRewards(pool, stake)
	if err != nil {
		return 0, err
	}
	return stake.BankedRewards + pending, nil
}

func (t *txCtx) loadFeePool() (*FeePoolRecord, *PluginError) {
	pool := &FeePoolRecord{}
	_, err := t.get(KeyForKlesmosFeePool(), pool)
	return pool, err
}

func (t *txCtx) saveFeePool(pool *FeePoolRecord) *PluginError {
	return t.put(KeyForKlesmosFeePool(), pool)
}

func (t *txCtx) loadStake(addr []byte) (*StakeRecord, bool, *PluginError) {
	stake := &StakeRecord{StakerAddress: addr}
	found, err := t.get(KeyForStake(addr), stake)
	if stake.StakerAddress == nil {
		stake.StakerAddress = addr
	}
	return stake, found, err
}

func (t *txCtx) loadCounter() (*CounterRecord, *PluginError) {
	counter := &CounterRecord{NextBondId: 1, NextReceiptId: 1, NextUnbondId: 1}
	if _, err := t.get(KeyForCounter(), counter); err != nil {
		return nil, err
	}
	if counter.NextBondId == 0 {
		counter.NextBondId = 1
	}
	if counter.NextReceiptId == 0 {
		counter.NextReceiptId = 1
	}
	if counter.NextUnbondId == 0 {
		counter.NextUnbondId = 1
	}
	if counter.NextStakeReceiptId == 0 {
		counter.NextStakeReceiptId = 1
	}
	return counter, nil
}

// scanRange returns raw records under prefix, overlaying this tx's writes.
func (t *txCtx) scanRange(prefix []byte) (map[string][]byte, *PluginError) {
	out, err := t.c.store().readRange(prefix, maxRangeScan)
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = map[string][]byte{}
	}
	for k, v := range t.sets {
		if bytes.HasPrefix([]byte(k), prefix) {
			out[k] = v
		}
	}
	return out, nil
}

func sortedKeys(m map[string][]byte) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// ---- Check (stateless) ----

func (c *Contract) CheckMessageKlesmosStake(m *MessageKlesmosStake) *PluginCheckResponse {
	if !checkAddr(m.StakerAddress) || m.Amount < MinStakeAmount {
		return &PluginCheckResponse{Error: ErrInvalidAmount()}
	}
	return &PluginCheckResponse{Recipient: m.StakerAddress, AuthorizedSigners: [][]byte{m.StakerAddress}}
}

func (c *Contract) CheckMessageClaimFeeRewards(m *MessageClaimFeeRewards) *PluginCheckResponse {
	if !checkAddr(m.StakerAddress) {
		return &PluginCheckResponse{Error: ErrInvalidAddress()}
	}
	return &PluginCheckResponse{Recipient: m.StakerAddress, AuthorizedSigners: [][]byte{m.StakerAddress}}
}

func (c *Contract) CheckMessageBeginUnstake(m *MessageBeginUnstake) *PluginCheckResponse {
	if !checkAddr(m.StakerAddress) || m.Amount == 0 {
		return &PluginCheckResponse{Error: ErrInvalidAmount()}
	}
	return &PluginCheckResponse{Recipient: m.StakerAddress, AuthorizedSigners: [][]byte{m.StakerAddress}}
}

func (c *Contract) CheckMessageClaimUnstaked(m *MessageClaimUnstaked) *PluginCheckResponse {
	if !checkAddr(m.StakerAddress) {
		return &PluginCheckResponse{Error: ErrInvalidAddress()}
	}
	return &PluginCheckResponse{Recipient: m.StakerAddress, AuthorizedSigners: [][]byte{m.StakerAddress}}
}

func (c *Contract) CheckMessageListBackingReceipt(m *MessageListBackingReceipt) *PluginCheckResponse {
	if !checkAddr(m.HolderAddress) || m.ReceiptId == 0 || m.Price == 0 {
		return &PluginCheckResponse{Error: ErrInvalidAmount()}
	}
	return &PluginCheckResponse{Recipient: m.HolderAddress, AuthorizedSigners: [][]byte{m.HolderAddress}}
}

func (c *Contract) CheckMessageCancelReceiptListing(m *MessageCancelReceiptListing) *PluginCheckResponse {
	if !checkAddr(m.HolderAddress) || m.ReceiptId == 0 {
		return &PluginCheckResponse{Error: ErrInvalidAddress()}
	}
	return &PluginCheckResponse{Recipient: m.HolderAddress, AuthorizedSigners: [][]byte{m.HolderAddress}}
}

func (c *Contract) CheckMessageBuyBackingReceipt(m *MessageBuyBackingReceipt) *PluginCheckResponse {
	if !checkAddr(m.BuyerAddress) || m.ReceiptId == 0 {
		return &PluginCheckResponse{Error: ErrInvalidAddress()}
	}
	return &PluginCheckResponse{Recipient: m.BuyerAddress, AuthorizedSigners: [][]byte{m.BuyerAddress}}
}

// ---- Deliver (stateful) ----

func (c *Contract) DeliverMessageKlesmosStake(m *MessageKlesmosStake, fee, height uint64) *PluginDeliverResponse {
	if !checkAddr(m.StakerAddress) || m.Amount < MinStakeAmount {
		return errResp(34, "stake below minimum or invalid address")
	}
	t := c.newTx(fee)
	pool, err := t.loadFeePool()
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	stake, _, err := t.loadStake(m.StakerAddress)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if stake.Amount > math.MaxUint64-m.Amount || pool.TotalStaked > math.MaxUint64-m.Amount {
		return &PluginDeliverResponse{Error: ErrInvalidAmount()}
	}
	acct, err := t.loadAccount(m.StakerAddress)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if m.Amount > math.MaxUint64-fee || acct.Amount < m.Amount+fee {
		return &PluginDeliverResponse{Error: ErrInsufficientFunds()}
	}
	if err := settleStakeRewards(pool, stake); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.payFee(acct); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	acct.Amount -= m.Amount // escrow: balance moves into stake record
	if stake.Amount == 0 {
		stake.SinceHeight = height
	}
	stake.Amount += m.Amount
	pool.TotalStaked += m.Amount
	if err := resetRewardDebt(pool, stake); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.saveAccount(acct); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.put(KeyForStake(m.StakerAddress), stake); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.saveFeePool(pool); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	counter, err := t.loadCounter()
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	srID := counter.NextStakeReceiptId
	counter.NextStakeReceiptId++
	if err := t.put(KeyForCounter(), counter); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	sr := &StakeReceiptRecord{Id: srID, Amount: m.Amount, HolderAddress: m.StakerAddress,
		OriginalStakerAddress: m.StakerAddress, CreatedHeight: height, Status: StakeReceiptActive}
	if err := t.put(KeyForStakeReceipt(srID), sr); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	return t.commit()
}

func (c *Contract) DeliverMessageClaimFeeRewards(m *MessageClaimFeeRewards, fee, height uint64) *PluginDeliverResponse {
	if !checkAddr(m.StakerAddress) {
		return errResp(21, "invalid staker address")
	}
	t := c.newTx(fee)
	pool, err := t.loadFeePool()
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	stake, found, err := t.loadStake(m.StakerAddress)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	amount, perr := claimableRewards(pool, stake)
	if perr != nil {
		return &PluginDeliverResponse{Error: perr}
	}
	if !found || amount == 0 {
		return errResp(35, "no fee rewards to claim")
	}
	acct, err := t.loadAccount(m.StakerAddress)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if acct.Amount > math.MaxUint64-amount {
		return &PluginDeliverResponse{Error: ErrInvalidAmount()}
	}
	if err := t.payFeeFromPayout(acct, amount); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	pool.RewardsClaimed += amount
	stake.BankedRewards = 0
	if err := resetRewardDebt(pool, stake); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.saveAccount(acct); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.put(KeyForStake(m.StakerAddress), stake); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.saveFeePool(pool); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	return t.commit()
}

func (c *Contract) DeliverMessageBeginUnstake(m *MessageBeginUnstake, fee, height uint64) *PluginDeliverResponse {
	if !checkAddr(m.StakerAddress) || m.Amount == 0 {
		return errResp(21, "invalid unstake amount or address")
	}
	if height > math.MaxUint64-UnbondingPeriodBlocks {
		return errResp(21, "unbonding maturity overflow")
	}
	t := c.newTx(fee)
	pool, err := t.loadFeePool()
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	stake, found, err := t.loadStake(m.StakerAddress)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if !found || m.Amount > stake.Amount {
		return errResp(36, "unstake amount exceeds stake")
	}
	// Listed stake receipts cannot unstake; cancel listing first.
	sreceipts, err := t.allStakeReceipts()
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	var unlisted uint64
	for _, r := range sreceipts {
		if bytes.Equal(r.HolderAddress, m.StakerAddress) && r.Status == StakeReceiptActive && r.ListingPrice == 0 {
			unlisted += r.Amount
		}
	}
	if m.Amount > unlisted {
		return errResp(49, "listed stake receipt cannot unstake: cancel listing first")
	}
	acct, err := t.loadAccount(m.StakerAddress)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := settleStakeRewards(pool, stake); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.payFee(acct); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	stake.Amount -= m.Amount
	pool.TotalStaked -= m.Amount
	if err := resetRewardDebt(pool, stake); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	counter, err := t.loadCounter()
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	id := counter.NextUnbondId
	counter.NextUnbondId++
	entry := &UnbondRecord{
		Id: id, OwnerAddress: m.StakerAddress, Amount: m.Amount,
		MaturityHeight: height + UnbondingPeriodBlocks, StartedHeight: height,
	}
	// Mark consumed receipts unbonding, splitting a partial receipt.
	remaining := m.Amount
	for _, r := range sreceipts {
		if remaining == 0 {
			break
		}
		if !bytes.Equal(r.HolderAddress, m.StakerAddress) || r.Status != StakeReceiptActive || r.ListingPrice != 0 {
			continue
		}
		if r.Amount <= remaining {
			remaining -= r.Amount
			r.Status = StakeReceiptUnbonding
			if err := t.put(KeyForStakeReceipt(r.Id), r); err != nil {
				return &PluginDeliverResponse{Error: err}
			}
		} else {
			// split: consumed part becomes new unbonding receipt
			r.Amount -= remaining
			if err := t.put(KeyForStakeReceipt(r.Id), r); err != nil {
				return &PluginDeliverResponse{Error: err}
			}
			srID := counter.NextStakeReceiptId
			counter.NextStakeReceiptId++
			part := &StakeReceiptRecord{Id: srID, Amount: remaining, HolderAddress: m.StakerAddress,
				OriginalStakerAddress: r.OriginalStakerAddress, CreatedHeight: height, Status: StakeReceiptUnbonding}
			if err := t.put(KeyForStakeReceipt(srID), part); err != nil {
				return &PluginDeliverResponse{Error: err}
			}
			remaining = 0
		}
	}
	if err := t.saveAccount(acct); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.put(KeyForStake(m.StakerAddress), stake); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.saveFeePool(pool); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.put(KeyForCounter(), counter); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.put(KeyForUnbond(m.StakerAddress, id), entry); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	return t.commit()
}

func (c *Contract) DeliverMessageClaimUnstaked(m *MessageClaimUnstaked, fee, height uint64) *PluginDeliverResponse {
	if !checkAddr(m.StakerAddress) {
		return errResp(21, "invalid staker address")
	}
	t := c.newTx(fee)
	raws, err := t.scanRange(UnbondPrefixForOwner(m.StakerAddress))
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	var total uint64
	var mine []*UnbondRecord
	for _, k := range sortedKeys(raws) {
		entry := &UnbondRecord{}
		if uerr := Unmarshal(raws[k], entry); uerr != nil {
			return &PluginDeliverResponse{Error: uerr}
		}
		if entry.Claimed || height < entry.MaturityHeight {
			continue
		}
		if total > math.MaxUint64-entry.Amount {
			return &PluginDeliverResponse{Error: ErrInvalidAmount()}
		}
		total += entry.Amount
		mine = append(mine, entry)
	}
	if total == 0 {
		return errResp(37, "no matured unbonding amount to claim")
	}
	acct, err := t.loadAccount(m.StakerAddress)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if acct.Amount > math.MaxUint64-total {
		return &PluginDeliverResponse{Error: ErrInvalidAmount()}
	}
	if err := t.payFeeFromPayout(acct, total); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.saveAccount(acct); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	for _, entry := range mine {
		entry.Claimed = true
		if err := t.put(KeyForUnbond(m.StakerAddress, entry.Id), entry); err != nil {
			return &PluginDeliverResponse{Error: err}
		}
	}
	if sreceipts, err := t.allStakeReceipts(); err == nil {
		remaining := total
		for _, r := range sreceipts {
			if remaining == 0 {
				break
			}
			if bytes.Equal(r.HolderAddress, m.StakerAddress) && r.Status == StakeReceiptUnbonding && r.Amount <= remaining {
				remaining -= r.Amount
				r.Status = StakeReceiptClaimed
				_ = t.put(KeyForStakeReceipt(r.Id), r)
			}
		}
	}
	return t.commit()
}

func (t *txCtx) loadReceipt(id uint64) (*ReceiptRecord, bool, *PluginError) {
	receipt := &ReceiptRecord{}
	found, err := t.get(KeyForReceipt(id), receipt)
	return receipt, found, err
}

func (c *Contract) DeliverMessageListBackingReceipt(m *MessageListBackingReceipt, fee, height uint64) *PluginDeliverResponse {
	if !checkAddr(m.HolderAddress) || m.ReceiptId == 0 || m.Price == 0 {
		return errResp(21, "invalid listing")
	}
	t := c.newTx(fee)
	receipt, found, err := t.loadReceipt(m.ReceiptId)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if !found {
		return errResp(38, "receipt not found")
	}
	if !bytes.Equal(m.HolderAddress, receipt.HolderAddress) {
		return errResp(39, "not the receipt holder")
	}
	if receipt.Claimed {
		return errResp(32, "receipt already claimed")
	}
	bond, found, err := t.loadBond(receipt.BondId)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if !found || bond.Settled {
		return errResp(24, "bond settled: listings expired")
	}
	acct, err := t.loadAccount(m.HolderAddress)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.payFee(acct); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.saveAccount(acct); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	receipt.ListingPrice = m.Price // listing again reprices
	if err := t.put(KeyForReceipt(m.ReceiptId), receipt); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	return t.commit()
}

func (c *Contract) DeliverMessageCancelReceiptListing(m *MessageCancelReceiptListing, fee, height uint64) *PluginDeliverResponse {
	if !checkAddr(m.HolderAddress) || m.ReceiptId == 0 {
		return errResp(21, "invalid cancel listing")
	}
	t := c.newTx(fee)
	receipt, found, err := t.loadReceipt(m.ReceiptId)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if !found {
		return errResp(38, "receipt not found")
	}
	if !bytes.Equal(m.HolderAddress, receipt.HolderAddress) {
		return errResp(39, "not the receipt holder")
	}
	if receipt.ListingPrice == 0 {
		return errResp(41, "receipt not listed")
	}
	acct, err := t.loadAccount(m.HolderAddress)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.payFee(acct); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.saveAccount(acct); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	receipt.ListingPrice = 0
	if err := t.put(KeyForReceipt(m.ReceiptId), receipt); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	return t.commit()
}

func (c *Contract) DeliverMessageBuyBackingReceipt(m *MessageBuyBackingReceipt, fee, height uint64) *PluginDeliverResponse {
	if !checkAddr(m.BuyerAddress) || m.ReceiptId == 0 {
		return errResp(21, "invalid buy receipt")
	}
	t := c.newTx(fee)
	receipt, found, err := t.loadReceipt(m.ReceiptId)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if !found {
		return errResp(38, "receipt not found")
	}
	if receipt.ListingPrice == 0 || receipt.Claimed {
		return errResp(41, "receipt not listed for sale")
	}
	if bytes.Equal(m.BuyerAddress, receipt.HolderAddress) {
		return errResp(42, "cannot buy own receipt")
	}
	bond, found, err := t.loadBond(receipt.BondId)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if !found || bond.Settled {
		return errResp(24, "bond settled: listings expired")
	}
	price := receipt.ListingPrice
	buyer, err := t.loadAccount(m.BuyerAddress)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	seller, err := t.loadAccount(receipt.HolderAddress)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if price > math.MaxUint64-fee || buyer.Amount < price+fee {
		return &PluginDeliverResponse{Error: ErrInsufficientFunds()}
	}
	if seller.Amount > math.MaxUint64-price {
		return &PluginDeliverResponse{Error: ErrInvalidAmount()}
	}
	if err := t.payFee(buyer); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	buyer.Amount -= price
	seller.Amount += price
	if err := t.saveAccount(buyer); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.saveAccount(seller); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	receipt.HolderAddress = m.BuyerAddress
	receipt.ListingPrice = 0
	if err := t.put(KeyForReceipt(m.ReceiptId), receipt); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	return t.commit()
}

// ---- Tradable stake receipts (prefix 108) ----
// Each klesmos_stake issues one receipt. Buying transfers staked principal
// + future fee-reward/unbonding rights; rewards earned while seller held
// stay banked to seller. Listed amount cannot begin unstaking. Unbonding
// or claimed receipts cannot be listed/bought. Own-buy rejected.

var stakeReceiptPrefix = []byte{108}

func KeyForStakeReceipt(id uint64) []byte {
	return JoinLenPrefix(stakeReceiptPrefix, formatUint64(id))
}
func StakeReceiptPrefix() []byte { return JoinLenPrefix(stakeReceiptPrefix) }

const (
	StakeReceiptActive    = 0
	StakeReceiptUnbonding = 1
	StakeReceiptClaimed   = 2
)

func (t *txCtx) loadStakeReceipt(id uint64) (*StakeReceiptRecord, bool, *PluginError) {
	rec := &StakeReceiptRecord{}
	found, err := t.get(KeyForStakeReceipt(id), rec)
	return rec, found, err
}

func (t *txCtx) allStakeReceipts() ([]*StakeReceiptRecord, *PluginError) {
	raws, err := t.scanRange(StakeReceiptPrefix())
	if err != nil {
		return nil, err
	}
	out := []*StakeReceiptRecord{}
	for _, k := range sortedKeys(raws) {
		rec := &StakeReceiptRecord{}
		if uerr := Unmarshal(raws[k], rec); uerr != nil {
			return nil, uerr
		}
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Id < out[j].Id })
	return out, nil
}

func (c *Contract) CheckMessageListStakeReceipt(m *MessageListStakeReceipt) *PluginCheckResponse {
	if !checkAddr(m.HolderAddress) || m.StakeReceiptId == 0 || m.Price == 0 {
		return &PluginCheckResponse{Error: ErrInvalidAmount()}
	}
	return &PluginCheckResponse{Recipient: m.HolderAddress, AuthorizedSigners: [][]byte{m.HolderAddress}}
}
func (c *Contract) CheckMessageCancelStakeReceiptListing(m *MessageCancelStakeReceiptListing) *PluginCheckResponse {
	if !checkAddr(m.HolderAddress) || m.StakeReceiptId == 0 {
		return &PluginCheckResponse{Error: ErrInvalidAddress()}
	}
	return &PluginCheckResponse{Recipient: m.HolderAddress, AuthorizedSigners: [][]byte{m.HolderAddress}}
}
func (c *Contract) CheckMessageBuyStakeReceipt(m *MessageBuyStakeReceipt) *PluginCheckResponse {
	if !checkAddr(m.BuyerAddress) || m.StakeReceiptId == 0 {
		return &PluginCheckResponse{Error: ErrInvalidAddress()}
	}
	return &PluginCheckResponse{Recipient: m.BuyerAddress, AuthorizedSigners: [][]byte{m.BuyerAddress}}
}

func (c *Contract) DeliverMessageListStakeReceipt(m *MessageListStakeReceipt, fee, height uint64) *PluginDeliverResponse {
	if !checkAddr(m.HolderAddress) || m.StakeReceiptId == 0 || m.Price == 0 {
		return errResp(21, "invalid stake receipt listing")
	}
	t := c.newTx(fee)
	rec, found, err := t.loadStakeReceipt(m.StakeReceiptId)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if !found {
		return errResp(43, "stake receipt not found")
	}
	if !bytes.Equal(m.HolderAddress, rec.HolderAddress) {
		return errResp(44, "not the stake receipt holder")
	}
	if rec.Status != StakeReceiptActive {
		return errResp(45, "stake receipt is unbonding or claimed: cannot list")
	}
	acct, err := t.loadAccount(m.HolderAddress)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.payFee(acct); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.saveAccount(acct); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	rec.ListingPrice = m.Price
	if err := t.put(KeyForStakeReceipt(rec.Id), rec); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	return t.commit()
}

func (c *Contract) DeliverMessageCancelStakeReceiptListing(m *MessageCancelStakeReceiptListing, fee, height uint64) *PluginDeliverResponse {
	if !checkAddr(m.HolderAddress) || m.StakeReceiptId == 0 {
		return errResp(21, "invalid cancel stake receipt listing")
	}
	t := c.newTx(fee)
	rec, found, err := t.loadStakeReceipt(m.StakeReceiptId)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if !found {
		return errResp(43, "stake receipt not found")
	}
	if !bytes.Equal(m.HolderAddress, rec.HolderAddress) {
		return errResp(44, "not the stake receipt holder")
	}
	if rec.ListingPrice == 0 {
		return errResp(46, "stake receipt not listed")
	}
	acct, err := t.loadAccount(m.HolderAddress)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.payFee(acct); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.saveAccount(acct); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	rec.ListingPrice = 0
	if err := t.put(KeyForStakeReceipt(rec.Id), rec); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	return t.commit()
}

func (c *Contract) DeliverMessageBuyStakeReceipt(m *MessageBuyStakeReceipt, fee, height uint64) *PluginDeliverResponse {
	if !checkAddr(m.BuyerAddress) || m.StakeReceiptId == 0 {
		return errResp(21, "invalid buy stake receipt")
	}
	t := c.newTx(fee)
	rec, found, err := t.loadStakeReceipt(m.StakeReceiptId)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if !found {
		return errResp(43, "stake receipt not found")
	}
	if rec.ListingPrice == 0 || rec.Status != StakeReceiptActive {
		return errResp(46, "stake receipt not listed for sale")
	}
	if bytes.Equal(m.BuyerAddress, rec.HolderAddress) {
		return errResp(47, "cannot buy own stake receipt")
	}
	pool, err := t.loadFeePool()
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	sellerStake, found, err := t.loadStake(rec.HolderAddress)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if !found || sellerStake.Amount < rec.Amount {
		return errResp(48, "seller stake does not cover stake receipt")
	}
	buyerStake, _, err := t.loadStake(m.BuyerAddress)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if buyerStake.Amount > math.MaxUint64-rec.Amount {
		return &PluginDeliverResponse{Error: ErrInvalidAmount()}
	}
	price := rec.ListingPrice
	buyer, err := t.loadAccount(m.BuyerAddress)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	seller, err := t.loadAccount(rec.HolderAddress)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if price > math.MaxUint64-fee || buyer.Amount < price+fee {
		return &PluginDeliverResponse{Error: ErrInsufficientFunds()}
	}
	if seller.Amount > math.MaxUint64-price {
		return &PluginDeliverResponse{Error: ErrInvalidAmount()}
	}
	// Bank rewards earned so far to each side before principal moves.
	if err := settleStakeRewards(pool, sellerStake); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := settleStakeRewards(pool, buyerStake); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.payFee(buyer); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	buyer.Amount -= price
	seller.Amount += price
	sellerStake.Amount -= rec.Amount
	if buyerStake.Amount == 0 {
		buyerStake.SinceHeight = height
	}
	buyerStake.Amount += rec.Amount
	if err := resetRewardDebt(pool, sellerStake); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := resetRewardDebt(pool, buyerStake); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	rec.HolderAddress = m.BuyerAddress
	rec.ListingPrice = 0
	if err := t.saveAccount(buyer); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	// seller account key is the old holder; save via its address record
	sellerAcct := seller
	if err := t.put(KeyForAccount(sellerStake.StakerAddress), sellerAcct); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.put(KeyForStake(sellerStake.StakerAddress), sellerStake); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.put(KeyForStake(m.BuyerAddress), buyerStake); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.put(KeyForStakeReceipt(rec.Id), rec); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	return t.commit()
}
