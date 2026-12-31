package engine

import (
	"errors"
	"os"
	"strconv"
	"math"
	"math/big"
)

// Klesmos staking + backing-receipt trading rules (engine mirror of the
// plugin). No own token, no promised yield, no slashing: the only reward
// source is protocol fees actually collected from bond posting and backing.
// Network transaction fees are a plugin-layer concern and are not modeled
// here; balances here move only by the amounts named in each method.
//
// Fee rounding: protocol fees round UP (ceil) to the next whole unit, so a
// fee is never zero on a nonzero amount. Backing 1 unit pays a 1 unit fee;
// backing 100 pays 1; backing 101 pays 2. The fee is charged on top of the
// deposit/bond, never taken out of it, and is not refunded.

const (
	// BackingFeeBps is the backing fee: 1% of the deposit, on top.
	BackingFeeBps = 100
	// Bond fee tiers, by bond size AND term length (both must be met):
	//   tier 1 (base): 0.5%  — every bond
	//   tier 2:        0.25% — amount >= 100,000 and term >= 30,240 blocks
	//   tier 3:        0.1%  — amount >= 1,000,000 and term >= 120,960 blocks
	// Term length is termEndHeight - postedHeight. Tier changes only the
	// fee; refund rules and full coverage are identical at every tier.
	BondFeeBpsTier1 = 50
	BondFeeBpsTier2 = 25
	BondFeeBpsTier3 = 10
	Tier2MinAmount  = 100_000
	Tier2MinTerm    = 30_240
	Tier3MinAmount  = 1_000_000
	Tier3MinTerm    = 120_960
	// MinStakeAmount is the smallest single klesmos_stake, stopping dust
	// positions. Rewards are claimable from 1 unit up; the network fee on
	// the claim transaction is the practical dust limit.
	MinStakeAmount = 100
	// DefaultUnbondingBlocks is the production unbonding period: 30,240
	// blocks (about a week at 20s/block). Local proof may configure a
	// shorter period; the production default stays 30,240 and is disclosed.
	DefaultUnbondingBlocks = 30_240
)

// accScale scales the reward-per-staked-unit accumulator.
var accScale = new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil)

// CeilBpsFee returns ceil(amount*bps/10000), overflow-safe for bps <= 10000.
func CeilBpsFee(amount, bps uint64) uint64 {
	whole := amount / 10_000 * bps
	rem := amount % 10_000
	remFee := (rem*bps + 9_999) / 10_000
	if amount > 0 && whole+remFee == 0 {
		return 1
	}
	return whole + remFee
}

// BackingFee is the 1% fee charged on top of a backing deposit.
func BackingFee(amount uint64) uint64 { return CeilBpsFee(amount, BackingFeeBps) }

// BondTier returns 1, 2 or 3 for a bond of amount over termBlocks.
// Duration-based timing: reference durations are 7 days (tier2/unbonding)
// and 28 days (tier3). At 20s/block: 30,240 / 120,960. At Redwood 500ms:
// 1,209,600 / 4,838,400. Real duration stays the same; only block count scales.
const (
	ReferenceBlockTimeMS = 20_000
	RedwoodBlockTimeMS   = 500
	Tier2MinTermDurationMS = 7 * 24 * 3600 * 1000
	Tier3MinTermDurationMS = 28 * 24 * 3600 * 1000
	UnbondingDurationMS    = Tier2MinTermDurationMS
)
func BlocksForDuration(durationMS, blockTimeMS uint64) uint64 {
	if blockTimeMS == 0 { blockTimeMS = ReferenceBlockTimeMS }
	return (durationMS + blockTimeMS - 1) / blockTimeMS
}
func BlockTimeMSFromEnv() uint64 {
	if n, err := strconv.ParseUint(os.Getenv("KLESMOS_BLOCK_TIME_MS"), 10, 64); err == nil && n > 0 { return n }
	return ReferenceBlockTimeMS
}
func Tier2MinTermBlocks(blockTimeMS uint64) uint64 { return BlocksForDuration(Tier2MinTermDurationMS, blockTimeMS) }
func Tier3MinTermBlocks(blockTimeMS uint64) uint64 { return BlocksForDuration(Tier3MinTermDurationMS, blockTimeMS) }
func UnbondingBlocksFor(blockTimeMS uint64) uint64 { return BlocksForDuration(UnbondingDurationMS, blockTimeMS) }
func BondTierAt(amount, termBlocks, blockTimeMS uint64) int {
	if amount >= Tier3MinAmount && termBlocks >= Tier3MinTermBlocks(blockTimeMS) { return 3 }
	if amount >= Tier2MinAmount && termBlocks >= Tier2MinTermBlocks(blockTimeMS) { return 2 }
	return 1
}
func BondTier(amount, termBlocks uint64) int { return BondTierAt(amount, termBlocks, BlockTimeMSFromEnv()) }
func bondTierReference(amount, termBlocks uint64) int {
	if amount >= Tier3MinAmount && termBlocks >= Tier3MinTerm {
		return 3
	}
	if amount >= Tier2MinAmount && termBlocks >= Tier2MinTerm {
		return 2
	}
	return 1
}

// BondFeeBps is the bond fee rate for the tier.
func BondFeeBps(amount, termBlocks uint64) uint64 {
	switch BondTier(amount, termBlocks) {
	case 3:
		return BondFeeBpsTier3
	case 2:
		return BondFeeBpsTier2
	default:
		return BondFeeBpsTier1
	}
}

// BondFee is the fee charged on top of the escrowed bond amount.
func BondFee(amount, termBlocks uint64) uint64 {
	return CeilBpsFee(amount, BondFeeBps(amount, termBlocks))
}

var (
	ErrInsufficientBalance = errors.New("insufficient balance")
	ErrBelowMinStake       = errors.New("below minimum stake")
	ErrNoRewards           = errors.New("no fee rewards to claim")
	ErrNoMaturedUnbond     = errors.New("no matured unbonding amount to claim")
	ErrNotReceiptHolder    = errors.New("not the receipt holder")
	ErrReceiptNotListed    = errors.New("receipt not listed for sale")
	ErrOwnReceipt          = errors.New("cannot buy own receipt")
	ErrReceiptNotFound     = errors.New("receipt not found")
	ErrBondNotFound        = errors.New("bond not found")
)

// FeePool accounts for every protocol fee unit. Conservation invariant:
// FeesIn == Undistributed + Distributed, and the pool balance held
// (FeesIn - RewardsClaimed) == Undistributed + unclaimed entitlements + dust,
// where dust is the sub-unit rounding remainder that stays in the pool.
type FeePool struct {
	TotalStaked    uint64
	Undistributed  uint64 // fees collected while nobody was staked
	FeesIn         uint64
	Distributed    uint64 // fees entered into the accumulator
	RewardsClaimed uint64
	AccPerShare    *big.Int // scaled by 1e18
}

// Held is the pool balance still held for stakers.
func (p *FeePool) Held() uint64 { return p.FeesIn - p.RewardsClaimed }

type StakePosition struct {
	Amount        uint64
	BankedRewards uint64 // settled pending rewards, claimable anytime
	RewardDebt    *big.Int
	SinceHeight   uint64
}

type UnbondEntry struct {
	ID             uint64
	Owner          string
	Amount         uint64
	MaturityHeight uint64
	Claimed        bool
}

// Receipt is a transferable backing receipt: whoever holds it at settlement
// claims the refund if the term was missed; if the term was met it pays
// nothing. ListingPrice 0 means not listed; listings expire at settlement
// (list/buy after settle are rejected).
type Receipt struct {
	ID             uint64
	BondID         uint64
	Amount         uint64
	Holder         string
	OriginalBacker string
	Claimed        bool
	ListingPrice   uint64
	CreatedHeight  uint64
}

// Market is the whole Klesmos money state in engine form: balances, bonds,
// fee pool, stakes, unbond queue and receipts.
// StakeReceipt: each Stake issues one; buying transfers principal + future
// rewards/unbonding rights, seller keeps rewards banked while holding.
// Status 0 active, 1 unbonding, 2 claimed. Listed cannot unstake.
type StakeReceipt struct {
	ID             uint64
	Amount         uint64
	Holder         string
	OriginalStaker string
	ListingPrice   uint64
	CreatedHeight  uint64
	Status         uint64
}

type Market struct {
	Balances        map[string]uint64
	Bonds           map[uint64]*Bond
	Pool            FeePool
	Stakes          map[string]*StakePosition
	Unbonds         []*UnbondEntry
	Receipts        map[uint64]*Receipt
	StakeReceipts   map[uint64]*StakeReceipt
	UnbondingPeriod uint64 // blocks; production default DefaultUnbondingBlocks

	nextBondID         uint64
	nextReceiptID      uint64
	nextUnbondID       uint64
	nextStakeReceiptID uint64
}

func NewMarket() *Market {
	return &Market{
		Balances:           map[string]uint64{},
		Bonds:              map[uint64]*Bond{},
		Pool:               FeePool{AccPerShare: new(big.Int)},
		Stakes:             map[string]*StakePosition{},
		Receipts:           map[uint64]*Receipt{},
		StakeReceipts:      map[uint64]*StakeReceipt{},
		UnbondingPeriod:    DefaultUnbondingBlocks,
		nextBondID:         1,
		nextReceiptID:      1,
		nextUnbondID:       1,
		nextStakeReceiptID: 1,
	}
}

// Fund credits an account (test/genesis setup only).
func (m *Market) Fund(addr string, amount uint64) error {
	if addr == "" || m.Balances[addr] > math.MaxUint64-amount {
		return ErrInvalid
	}
	m.Balances[addr] += amount
	return nil
}

func (m *Market) debit(addr string, amount uint64) error {
	if m.Balances[addr] < amount {
		return ErrInsufficientBalance
	}
	m.Balances[addr] -= amount
	return nil
}

func (m *Market) credit(addr string, amount uint64) error {
	if m.Balances[addr] > math.MaxUint64-amount {
		return ErrInvalid
	}
	m.Balances[addr] += amount
	return nil
}

// addProtocolFee routes a collected fee to current stakers pro rata via the
// accumulator. Fees collected while nobody is staked stay undistributed and
// join the next distribution (disclosed rule), so early fees are never lost
// and never paid to someone who was not staked when later fees arrive.
func (m *Market) addProtocolFee(fee uint64) error {
	if fee == 0 {
		return nil
	}
	if m.Pool.FeesIn > math.MaxUint64-fee {
		return ErrInvalid
	}
	m.Pool.FeesIn += fee
	if m.Pool.TotalStaked == 0 {
		m.Pool.Undistributed += fee
		return nil
	}
	amount := fee + m.Pool.Undistributed
	m.Pool.Undistributed = 0
	m.Pool.Distributed += amount
	inc := new(big.Int).Mul(new(big.Int).SetUint64(amount), accScale)
	inc.Quo(inc, new(big.Int).SetUint64(m.Pool.TotalStaked))
	m.Pool.AccPerShare.Add(m.Pool.AccPerShare, inc)
	return nil
}

func (m *Market) pendingRewards(pos *StakePosition) uint64 {
	if pos == nil || pos.Amount == 0 {
		return 0
	}
	entitled := new(big.Int).Mul(new(big.Int).SetUint64(pos.Amount), m.Pool.AccPerShare)
	entitled.Quo(entitled, accScale)
	if pos.RewardDebt != nil {
		entitled.Sub(entitled, pos.RewardDebt)
	}
	if entitled.Sign() <= 0 {
		return 0
	}
	return entitled.Uint64()
}

func (m *Market) resetDebt(pos *StakePosition) {
	// Debt rounds UP: with floor debt, entitlement
	// floor(amount*acc')-floor(amount*acc) can exceed the true share by
	// <1 unit per reset and break pool conservation. Ceil debt keeps
	// sum(entitlements) <= distributed, dust >= 0 in the pool.
	debt := new(big.Int).Mul(new(big.Int).SetUint64(pos.Amount), m.Pool.AccPerShare)
	debt.Add(debt, new(big.Int).Sub(accScale, big.NewInt(1)))
	debt.Quo(debt, accScale)
	pos.RewardDebt = debt
}

// settleRewards banks pending rewards before a stake change so stake /
// unstake / re-stake cycling can never double-count a fee.
func (m *Market) settleRewards(pos *StakePosition) {
	pos.BankedRewards += m.pendingRewards(pos)
}

// ClaimableRewards is banked + pending for an address.
func (m *Market) ClaimableRewards(addr string) uint64 {
	pos := m.Stakes[addr]
	if pos == nil {
		return 0
	}
	return pos.BankedRewards + m.pendingRewards(pos)
}

// Dust is distributed-but-unattributable rounding remainder held in the pool.
func (m *Market) Dust() (uint64, bool) {
	var unclaimed uint64
	for addr := range m.Stakes {
		unclaimed += m.ClaimableRewards(addr)
	}
	rest := m.Pool.Distributed - m.Pool.RewardsClaimed
	if unclaimed > rest {
		return 0, false
	}
	return rest - unclaimed, true
}

// ConservationOK checks pool = undistributed + unclaimed + dust exactly.
func (m *Market) ConservationOK() bool {
	if m.Pool.FeesIn != m.Pool.Undistributed+m.Pool.Distributed {
		return false
	}
	dust, ok := m.Dust()
	if !ok {
		return false
	}
	var unclaimed uint64
	for addr := range m.Stakes {
		unclaimed += m.ClaimableRewards(addr)
	}
	return m.Pool.Held() == m.Pool.Undistributed+unclaimed+dust
}

// PostBond escrows the bond and charges the tier bond fee on top.
func (m *Market) PostBond(creator string, amount, refundCap, startHeight, termEndHeight, interval uint64) (uint64, uint64, error) {
	bond, err := NewBond(creator, amount, refundCap, startHeight, termEndHeight, interval)
	if err != nil {
		return 0, 0, err
	}
	fee := BondFee(amount, termEndHeight-startHeight)
	if m.Pool.FeesIn > math.MaxUint64-fee {
		return 0, 0, ErrInvalid
	}
	if amount > math.MaxUint64-fee || m.Balances[creator] < amount+fee {
		return 0, 0, ErrInsufficientBalance
	}
	_ = m.debit(creator, amount+fee)
	if err := m.addProtocolFee(fee); err != nil {
		return 0, 0, err
	}
	id := m.nextBondID
	m.nextBondID++
	m.Bonds[id] = bond
	return id, fee, nil
}

// Back pays the deposit straight to the creator, charges the 1% backing fee
// on top to the fee pool, and issues a transferable receipt to the backer.
func (m *Market) Back(backer string, bondID, amount, height uint64) (uint64, uint64, error) {
	bond, ok := m.Bonds[bondID]
	if !ok {
		return 0, 0, ErrBondNotFound
	}
	fee := BackingFee(amount)
	if m.Pool.FeesIn > math.MaxUint64-fee {
		return 0, 0, ErrInvalid
	}
	if amount > math.MaxUint64-fee || m.Balances[backer] < amount+fee {
		return 0, 0, ErrInsufficientBalance
	}
	if m.Balances[bond.Creator] > math.MaxUint64-amount {
		return 0, 0, ErrInvalid
	}
	if err := bond.Back(backer, amount, height); err != nil {
		return 0, 0, err
	}
	_ = m.debit(backer, amount+fee)
	_ = m.credit(bond.Creator, amount)
	if err := m.addProtocolFee(fee); err != nil {
		return 0, 0, err
	}
	id := m.nextReceiptID
	m.nextReceiptID++
	m.Receipts[id] = &Receipt{ID: id, BondID: bondID, Amount: amount, Holder: backer, OriginalBacker: backer, CreatedHeight: height}
	return id, fee, nil
}

func (m *Market) Heartbeat(creator string, bondID, height uint64, proof string) error {
	bond, ok := m.Bonds[bondID]
	if !ok {
		return ErrBondNotFound
	}
	return bond.HeartbeatProof(creator, height, proof)
}

func (m *Market) Settle(bondID, height uint64) error {
	bond, ok := m.Bonds[bondID]
	if !ok {
		return ErrBondNotFound
	}
	return bond.Settle(height)
}

// ClaimRefund pays the exact total of unclaimed receipts the caller holds
// for the bond. A seller who sold their receipt holds nothing and is
// rejected; double claims are rejected because receipts are marked claimed.
func (m *Market) ClaimRefund(holder string, bondID uint64) (uint64, error) {
	bond, ok := m.Bonds[bondID]
	if !ok {
		return 0, ErrBondNotFound
	}
	if !bond.Settled || !bond.Missed {
		return 0, ErrTermNotMet
	}
	var total uint64
	var mine []*Receipt
	for _, r := range m.Receipts {
		if r.BondID == bondID && r.Holder == holder && !r.Claimed {
			if total > math.MaxUint64-r.Amount {
				return 0, ErrInvalid
			}
			total += r.Amount
			mine = append(mine, r)
		}
	}
	if total == 0 {
		return 0, ErrNotBacker
	}
	if err := m.credit(holder, total); err != nil {
		return 0, err
	}
	for _, r := range mine {
		r.Claimed = true
		r.ListingPrice = 0
	}
	return total, nil
}

func (m *Market) ClaimBondBack(creator string, bondID uint64) (uint64, error) {
	bond, ok := m.Bonds[bondID]
	if !ok {
		return 0, ErrBondNotFound
	}
	// Peek payout for overflow check without consuming the claim.
	if creator != bond.Creator {
		return 0, ErrNotCreator
	}
	if !bond.Settled {
		return 0, ErrTermNotMet
	}
	if bond.BondReturned {
		return 0, ErrAlreadyDone
	}
	payout := bond.Amount
	if bond.Missed {
		payout = bond.Amount - bond.TotalCovered
	}
	if err := m.credit(creator, payout); err != nil {
		return 0, err
	}
	bond.BondReturned = true
	return payout, nil
}

// Stake locks amount for fee-share rewards. Only fees collected while staked
// are earned (accumulator debt snapshot at entry).
func (m *Market) Stake(addr string, amount, height uint64) error {
	if addr == "" || amount == 0 {
		return ErrInvalid
	}
	if amount < MinStakeAmount {
		return ErrBelowMinStake
	}
	pos := m.Stakes[addr]
	var current uint64
	if pos != nil {
		current = pos.Amount
	}
	if current > math.MaxUint64-amount || m.Pool.TotalStaked > math.MaxUint64-amount {
		return ErrInvalid
	}
	if err := m.debit(addr, amount); err != nil {
		return err
	}
	if pos == nil {
		pos = &StakePosition{SinceHeight: height, RewardDebt: new(big.Int)}
		m.Stakes[addr] = pos
	}
	m.settleRewards(pos)
	pos.Amount += amount
	m.Pool.TotalStaked += amount
	m.resetDebt(pos)
	id := m.nextStakeReceiptID
	m.nextStakeReceiptID++
	m.StakeReceipts[id] = &StakeReceipt{ID: id, Amount: amount, Holder: addr, OriginalStaker: addr, CreatedHeight: height}
	return nil
}

// ClaimFeeRewards pays banked + pending rewards; staking continues.
func (m *Market) ClaimFeeRewards(addr string) (uint64, error) {
	pos := m.Stakes[addr]
	amount := m.ClaimableRewards(addr)
	if pos == nil || amount == 0 {
		return 0, ErrNoRewards
	}
	if err := m.credit(addr, amount); err != nil {
		return 0, err
	}
	m.Pool.RewardsClaimed += amount
	pos.BankedRewards = 0
	m.resetDebt(pos)
	return amount, nil
}

// BeginUnstake moves amount out of the stake into the unbond queue. No
// rewards accrue during unbonding; pending rewards are banked first.
func (m *Market) BeginUnstake(addr string, amount, height uint64) (uint64, error) {
	pos := m.Stakes[addr]
	if amount == 0 || pos == nil || amount > pos.Amount {
		return 0, ErrInvalid
	}
	if height > math.MaxUint64-m.UnbondingPeriod {
		return 0, ErrInvalid
	}
	var unlisted uint64
	for _, r := range m.StakeReceipts {
		if r.Holder == addr && r.Status == 0 && r.ListingPrice == 0 {
			unlisted += r.Amount
		}
	}
	if amount > unlisted {
		return 0, ErrInvalid
	}
	m.settleRewards(pos)
	pos.Amount -= amount
	m.Pool.TotalStaked -= amount
	m.resetDebt(pos)
	id := m.nextUnbondID
	m.nextUnbondID++
	m.Unbonds = append(m.Unbonds, &UnbondEntry{ID: id, Owner: addr, Amount: amount, MaturityHeight: height + m.UnbondingPeriod})
	remaining := amount
	for rid := uint64(1); rid < m.nextStakeReceiptID && remaining > 0; rid++ {
		r := m.StakeReceipts[rid]
		if r == nil || r.Holder != addr || r.Status != 0 || r.ListingPrice != 0 {
			continue
		}
		if r.Amount <= remaining {
			remaining -= r.Amount
			r.Status = 1
		} else {
			r.Amount -= remaining
			nid := m.nextStakeReceiptID
			m.nextStakeReceiptID++
			m.StakeReceipts[nid] = &StakeReceipt{ID: nid, Amount: remaining, Holder: addr, OriginalStaker: r.OriginalStaker, CreatedHeight: height, Status: 1}
			remaining = 0
		}
	}
	return id, nil
}

// ClaimUnstaked pays every matured, unclaimed unbond entry of the caller.
func (m *Market) ClaimUnstaked(addr string, height uint64) (uint64, error) {
	var total uint64
	var mine []*UnbondEntry
	for _, e := range m.Unbonds {
		if e.Owner == addr && !e.Claimed && height >= e.MaturityHeight {
			if total > math.MaxUint64-e.Amount {
				return 0, ErrInvalid
			}
			total += e.Amount
			mine = append(mine, e)
		}
	}
	if total == 0 {
		return 0, ErrNoMaturedUnbond
	}
	if err := m.credit(addr, total); err != nil {
		return 0, err
	}
	for _, e := range mine {
		e.Claimed = true
	}
	remaining := total
	for rid := uint64(1); rid < m.nextStakeReceiptID && remaining > 0; rid++ {
		r := m.StakeReceipts[rid]
		if r != nil && r.Holder == addr && r.Status == 1 && r.Amount <= remaining {
			remaining -= r.Amount
			r.Status = 2
		}
	}
	return total, nil
}

// ListBackingReceipt lists (or reprices) a receipt. Rejected after the bond
// settles: listings expire at settlement.
func (m *Market) ListBackingReceipt(holder string, receiptID, price uint64) error {
	r, ok := m.Receipts[receiptID]
	if !ok {
		return ErrReceiptNotFound
	}
	if r.Holder != holder {
		return ErrNotReceiptHolder
	}
	if price == 0 || r.Claimed {
		return ErrInvalid
	}
	if bond := m.Bonds[r.BondID]; bond == nil || bond.Settled {
		return ErrAlreadyDone
	}
	r.ListingPrice = price
	return nil
}

func (m *Market) CancelReceiptListing(holder string, receiptID uint64) error {
	r, ok := m.Receipts[receiptID]
	if !ok {
		return ErrReceiptNotFound
	}
	if r.Holder != holder {
		return ErrNotReceiptHolder
	}
	if r.ListingPrice == 0 {
		return ErrReceiptNotListed
	}
	r.ListingPrice = 0
	return nil
}

// BuyBackingReceipt pays the listing price to the seller and moves the
// receipt to the buyer atomically. Buying your own receipt is rejected.
func (m *Market) BuyBackingReceipt(buyer string, receiptID uint64) (uint64, error) {
	r, ok := m.Receipts[receiptID]
	if !ok {
		return 0, ErrReceiptNotFound
	}
	if r.ListingPrice == 0 || r.Claimed {
		return 0, ErrReceiptNotListed
	}
	if buyer == r.Holder {
		return 0, ErrOwnReceipt
	}
	if bond := m.Bonds[r.BondID]; bond == nil || bond.Settled {
		return 0, ErrAlreadyDone
	}
	price := r.ListingPrice
	if m.Balances[r.Holder] > math.MaxUint64-price {
		return 0, ErrInvalid
	}
	if err := m.debit(buyer, price); err != nil {
		return 0, err
	}
	_ = m.credit(r.Holder, price)
	r.Holder = buyer
	r.ListingPrice = 0
	return price, nil
}

func (m *Market) ListStakeReceipt(holder string, id, price uint64) error {
	r, ok := m.StakeReceipts[id]
	if !ok {
		return ErrReceiptNotFound
	}
	if r.Holder != holder {
		return ErrNotReceiptHolder
	}
	if price == 0 || r.Status != 0 {
		return ErrInvalid
	}
	r.ListingPrice = price
	return nil
}
func (m *Market) CancelStakeReceiptListing(holder string, id uint64) error {
	r, ok := m.StakeReceipts[id]
	if !ok {
		return ErrReceiptNotFound
	}
	if r.Holder != holder {
		return ErrNotReceiptHolder
	}
	if r.ListingPrice == 0 {
		return ErrReceiptNotListed
	}
	r.ListingPrice = 0
	return nil
}
func (m *Market) BuyStakeReceipt(buyer string, id uint64) (uint64, error) {
	r, ok := m.StakeReceipts[id]
	if !ok {
		return 0, ErrReceiptNotFound
	}
	if r.ListingPrice == 0 || r.Status != 0 {
		return 0, ErrReceiptNotListed
	}
	if buyer == r.Holder {
		return 0, ErrOwnReceipt
	}
	sellerPos := m.Stakes[r.Holder]
	if sellerPos == nil || sellerPos.Amount < r.Amount {
		return 0, ErrInvalid
	}
	buyerPos := m.Stakes[buyer]
	if buyerPos == nil {
		buyerPos = &StakePosition{RewardDebt: new(big.Int)}
	}
	if buyerPos.Amount > math.MaxUint64-r.Amount || m.Balances[r.Holder] > math.MaxUint64-r.ListingPrice {
		return 0, ErrInvalid
	}
	price := r.ListingPrice
	if err := m.debit(buyer, price); err != nil {
		return 0, err
	}
	m.settleRewards(sellerPos)
	m.settleRewards(buyerPos)
	_ = m.credit(r.Holder, price)
	sellerPos.Amount -= r.Amount
	buyerPos.Amount += r.Amount
	m.resetDebt(sellerPos)
	m.resetDebt(buyerPos)
	m.Stakes[buyer] = buyerPos
	r.Holder = buyer
	r.ListingPrice = 0
	return price, nil
}
