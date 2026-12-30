package contract

import (
	"bytes"
	"encoding/binary"
	"math"
	"math/rand"
	"regexp"

	"google.golang.org/protobuf/proto"
)

// Klesmos custom state prefixes: outside Canopy reserved 1-15, declared in
// ContractConfig.CustomStatePrefixes (handshake panics on collision).
var (
	creatorPrefix = []byte{100}
	bondPrefix    = []byte{101}
	depositPrefix = []byte{102}
	counterPrefix = []byte{103}
)

func KeyForCreator(addr []byte) []byte { return JoinLenPrefix(creatorPrefix, addr) }
func KeyForBond(id uint64) []byte      { return JoinLenPrefix(bondPrefix, formatUint64(id)) }
func BondPrefix() []byte               { return JoinLenPrefix(bondPrefix) }
func KeyForDeposit(bondID uint64, backer []byte) []byte {
	return JoinLenPrefix(depositPrefix, formatUint64(bondID), backer)
}
func DepositPrefixForBond(bondID uint64) []byte {
	return JoinLenPrefix(depositPrefix, formatUint64(bondID))
}
func KeyForCounter() []byte { return JoinLenPrefix(counterPrefix, []byte("next")) }

// stateStore abstracts FSM state so handlers are testable without a live node.
// Production uses the plugin socket; tests use an in-memory fake with the same
// key/value shapes. This does not prove live-node behaviour.
type stateStore interface {
	read(keys [][]byte) (map[string][]byte, *PluginError)
	readRange(prefix []byte, limit uint64) (map[string][]byte, *PluginError)
	write(sets map[string][]byte) *PluginError
}

type pluginStore struct{ c *Contract }

func (s pluginStore) read(keys [][]byte) (map[string][]byte, *PluginError) {
	req := &PluginStateReadRequest{}
	ids := map[uint64][]byte{}
	for _, k := range keys {
		id := rand.Uint64()
		ids[id] = k
		req.Keys = append(req.Keys, &PluginKeyRead{QueryId: id, Key: k})
	}
	resp, err := s.c.plugin.StateRead(s.c, req)
	if err != nil {
		return nil, err
	}
	if resp.Error != nil {
		return nil, resp.Error
	}
	out := map[string][]byte{}
	for _, r := range resp.Results {
		if len(r.Entries) > 0 {
			out[string(ids[r.QueryId])] = r.Entries[0].Value
		}
	}
	return out, nil
}

func (s pluginStore) readRange(prefix []byte, limit uint64) (map[string][]byte, *PluginError) {
	resp, err := s.c.plugin.StateRead(s.c, &PluginStateReadRequest{
		Ranges: []*PluginRangeRead{{QueryId: 1, Prefix: prefix, Limit: limit}},
	})
	if err != nil {
		return nil, err
	}
	if resp.Error != nil {
		return nil, resp.Error
	}
	out := map[string][]byte{}
	for _, r := range resp.Results {
		for _, e := range r.Entries {
			out[string(e.Key)] = e.Value
		}
	}
	return out, nil
}

func (s pluginStore) write(sets map[string][]byte) *PluginError {
	req := &PluginStateWriteRequest{}
	for k, v := range sets {
		req.Sets = append(req.Sets, &PluginSetOp{Key: []byte(k), Value: v})
	}
	resp, err := s.c.plugin.StateWrite(s.c, req)
	if err != nil {
		return err
	}
	return resp.Error
}

func (c *Contract) store() stateStore {
	if c.state != nil {
		return c.state
	}
	return pluginStore{c}
}

// txCtx accumulates reads/writes for one DeliverTx.
type txCtx struct {
	c     *Contract
	fee   uint64
	sets  map[string][]byte
	cache map[string][]byte
}

func (c *Contract) newTx(fee uint64) *txCtx {
	return &txCtx{c: c, fee: fee, sets: map[string][]byte{}, cache: map[string][]byte{}}
}

func (t *txCtx) get(key []byte, msg proto.Message) (bool, *PluginError) {
	raw, ok := t.sets[string(key)]
	if !ok {
		raw, ok = t.cache[string(key)]
	}
	if !ok {
		vals, err := t.c.store().read([][]byte{key})
		if err != nil {
			return false, err
		}
		raw, ok = vals[string(key)]
		if ok {
			t.cache[string(key)] = raw
		}
	}
	if !ok || len(raw) == 0 {
		return false, nil
	}
	if err := Unmarshal(raw, msg); err != nil {
		return false, err
	}
	return true, nil
}

func (t *txCtx) put(key []byte, msg proto.Message) *PluginError {
	raw, err := Marshal(msg)
	if err != nil {
		return err
	}
	t.sets[string(key)] = raw
	return nil
}

func (t *txCtx) commit() *PluginDeliverResponse {
	if err := t.c.store().write(t.sets); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	return &PluginDeliverResponse{}
}

// chargeFee debits fee from signer account into fee pool; returns account for
// further debits/credits by caller (same object, saved by saveAccount).
func (t *txCtx) loadAccount(addr []byte) (*Account, *PluginError) {
	acct := &Account{Address: addr}
	_, err := t.get(KeyForAccount(addr), acct)
	if acct.Address == nil {
		acct.Address = addr
	}
	return acct, err
}

func (t *txCtx) saveAccount(acct *Account) *PluginError {
	return t.put(KeyForAccount(acct.Address), acct)
}

func (t *txCtx) payFee(acct *Account) *PluginError {
	if acct.Amount < t.fee {
		return ErrInsufficientFunds()
	}
	pool := &Pool{}
	if _, err := t.get(KeyForFeePool(t.c.Config.ChainId), pool); err != nil {
		return err
	}
	if pool.Amount > math.MaxUint64-t.fee {
		return ErrInvalidAmount()
	}
	acct.Amount -= t.fee
	pool.Amount += t.fee
	return t.put(KeyForFeePool(t.c.Config.ChainId), pool)
}

// payFeeFromPayout credits payout and debits fee in one step; requires
// balance+payout >= fee. Pool receives exactly fee.
func (t *txCtx) payFeeFromPayout(acct *Account, payout uint64) *PluginError {
	if acct.Amount+payout < t.fee {
		return ErrInsufficientFunds()
	}
	pool := &Pool{}
	if _, err := t.get(KeyForFeePool(t.c.Config.ChainId), pool); err != nil {
		return err
	}
	if pool.Amount > math.MaxUint64-t.fee {
		return ErrInvalidAmount()
	}
	acct.Amount = acct.Amount + payout - t.fee
	pool.Amount += t.fee
	return t.put(KeyForFeePool(t.c.Config.ChainId), pool)
}

func errResp(code uint64, msg string) *PluginDeliverResponse {
	return &PluginDeliverResponse{Error: NewError(code, DefaultModule, msg)}
}

// ---- Check (stateless) ----

func checkAddr(a []byte) bool { return len(a) == 20 }

func (c *Contract) CheckMessageRegisterCreator(m *MessageRegisterCreator) *PluginCheckResponse {
	if !checkAddr(m.CreatorAddress) || m.Handle == "" || len(m.Handle) > 64 || len(m.ProfileHash) > 64 {
		return &PluginCheckResponse{Error: ErrInvalidAddress()}
	}
	return &PluginCheckResponse{Recipient: m.CreatorAddress, AuthorizedSigners: [][]byte{m.CreatorAddress}}
}

func effectiveRaiseCap(b *BondRecord) uint64 {
	if b.RaiseCap == 0 {
		return b.RefundCap
	}
	return b.RaiseCap
}

// Proof must be an https link or a bare hex hash. javascript:/data:/HTML can
// never enter state, so page and badge rendering stay inert.
var proofRe = regexp.MustCompile(`^(https://[^\s<>"']+|[0-9a-fA-F]{32,128})$`)

func validProof(s string) bool { return len(s) >= 1 && len(s) <= 512 && proofRe.MatchString(s) }

func (c *Contract) CheckMessagePostBond(m *MessagePostBond) *PluginCheckResponse {
	if !checkAddr(m.CreatorAddress) || m.Amount == 0 || m.RefundCap == 0 || m.RefundCap > m.Amount || (m.RaiseCap != 0 && m.RaiseCap != m.RefundCap) || // full coverage only: R must equal C
		m.HeartbeatInterval == 0 || m.TermEndHeight == 0 {
		return &PluginCheckResponse{Error: ErrInvalidAmount()}
	}
	return &PluginCheckResponse{Recipient: m.CreatorAddress, AuthorizedSigners: [][]byte{m.CreatorAddress}}
}

func (c *Contract) CheckMessageBack(m *MessageBack) *PluginCheckResponse {
	if !checkAddr(m.BackerAddress) || m.Amount == 0 {
		return &PluginCheckResponse{Error: ErrInvalidAmount()}
	}
	return &PluginCheckResponse{Recipient: m.BackerAddress, AuthorizedSigners: [][]byte{m.BackerAddress}}
}

func (c *Contract) CheckMessageHeartbeat(m *MessageHeartbeat) *PluginCheckResponse {
	if !checkAddr(m.CreatorAddress) {
		return &PluginCheckResponse{Error: ErrInvalidAddress()}
	}
	if !validProof(m.Proof) {
		return &PluginCheckResponse{Error: ErrInvalidProof()}
	}
	return &PluginCheckResponse{Recipient: m.CreatorAddress, AuthorizedSigners: [][]byte{m.CreatorAddress}}
}

func (c *Contract) CheckMessageSettle(m *MessageSettle) *PluginCheckResponse {
	if !checkAddr(m.CallerAddress) {
		return &PluginCheckResponse{Error: ErrInvalidAddress()}
	}
	return &PluginCheckResponse{Recipient: m.CallerAddress, AuthorizedSigners: [][]byte{m.CallerAddress}}
}

func (c *Contract) CheckMessageClaimRefund(m *MessageClaimRefund) *PluginCheckResponse {
	if !checkAddr(m.BackerAddress) {
		return &PluginCheckResponse{Error: ErrInvalidAddress()}
	}
	return &PluginCheckResponse{Recipient: m.BackerAddress, AuthorizedSigners: [][]byte{m.BackerAddress}}
}

func (c *Contract) CheckMessageClaimBondBack(m *MessageClaimBondBack) *PluginCheckResponse {
	if !checkAddr(m.CreatorAddress) {
		return &PluginCheckResponse{Error: ErrInvalidAddress()}
	}
	return &PluginCheckResponse{Recipient: m.CreatorAddress, AuthorizedSigners: [][]byte{m.CreatorAddress}}
}

// ---- Deliver (stateful, height = execution height) ----

func (c *Contract) DeliverMessageRegisterCreator(m *MessageRegisterCreator, fee, height uint64) *PluginDeliverResponse {
	if !checkAddr(m.CreatorAddress) || m.Handle == "" || len(m.Handle) > 64 || len(m.ProfileHash) > 64 {
		return errResp(21, "invalid creator address or handle")
	}
	t := c.newTx(fee)
	existing := &CreatorRecord{}
	found, err := t.get(KeyForCreator(m.CreatorAddress), existing)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if found {
		return errResp(20, "creator already registered")
	}
	acct, err := t.loadAccount(m.CreatorAddress)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.payFee(acct); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.saveAccount(acct); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	rec := &CreatorRecord{Address: m.CreatorAddress, Handle: m.Handle, ProfileHash: m.ProfileHash, RegisteredHeight: height}
	if err := t.put(KeyForCreator(m.CreatorAddress), rec); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	return t.commit()
}

func (c *Contract) DeliverMessagePostBond(m *MessagePostBond, fee, height uint64) *PluginDeliverResponse {
	if !checkAddr(m.CreatorAddress) || m.Amount == 0 || m.RefundCap == 0 || m.RefundCap > m.Amount || (m.RaiseCap != 0 && m.RaiseCap != m.RefundCap) || m.HeartbeatInterval == 0 {
		return errResp(21, "full coverage only: raise cap must equal refund cap, cap <= bond")
	}
	if m.TermEndHeight <= height || height > math.MaxUint64-m.HeartbeatInterval {
		return errResp(21, "invalid term or heartbeat interval overflow")
	}
	t := c.newTx(fee)
	creator := &CreatorRecord{}
	found, err := t.get(KeyForCreator(m.CreatorAddress), creator)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if !found {
		return errResp(22, "creator not registered")
	}
	acct, err := t.loadAccount(m.CreatorAddress)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	termBlocks := m.TermEndHeight - height
	protocolFee := bondFee(m.Amount, termBlocks) // tier fee on top of bond, to fee pool
	if fee > math.MaxUint64-protocolFee || m.Amount > math.MaxUint64-fee-protocolFee || acct.Amount < m.Amount+fee+protocolFee {
		return &PluginDeliverResponse{Error: ErrInsufficientFunds()}
	}
	pool, err := t.loadFeePool()
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := addProtocolFee(pool, protocolFee); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.payFee(acct); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	acct.Amount -= m.Amount + protocolFee // escrow bond; protocol fee to fee pool
	if err := t.saveAccount(acct); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.saveFeePool(pool); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	counter, err := t.loadCounter()
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	id := counter.NextBondId
	counter.NextBondId++
	if err := t.put(KeyForCounter(), counter); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	raiseCap := m.RaiseCap
	if raiseCap == 0 {
		raiseCap = m.RefundCap
	}
	bond := &BondRecord{
		Id: id, CreatorAddress: m.CreatorAddress, Amount: m.Amount, RefundCap: m.RefundCap, RaiseCap: raiseCap,
		TermEndHeight: m.TermEndHeight, HeartbeatInterval: m.HeartbeatInterval,
		LastHeartbeatHeight: height, PostedHeight: height,
		BondFeePaid: protocolFee, Tier: bondTier(m.Amount, termBlocks),
	}
	if err := t.put(KeyForBond(id), bond); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	return t.commit()
}

func (t *txCtx) loadBond(id uint64) (*BondRecord, bool, *PluginError) {
	bond := &BondRecord{}
	found, err := t.get(KeyForBond(id), bond)
	return bond, found, err
}

func (c *Contract) DeliverMessageBack(m *MessageBack, fee, height uint64) *PluginDeliverResponse {
	if m.Amount == 0 || !checkAddr(m.BackerAddress) {
		return errResp(21, "invalid back amount or address")
	}
	t := c.newTx(fee)
	bond, found, err := t.loadBond(m.BondId)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if !found {
		return errResp(23, "bond not found")
	}
	if bond.Settled {
		return errResp(24, "bond settled")
	}
	if bytes.Equal(m.BackerAddress, bond.CreatorAddress) {
		return errResp(25, "creator cannot back own bond")
	}
	deadline := bond.LastHeartbeatHeight + bond.HeartbeatInterval
	if height < bond.LastHeartbeatHeight || height > deadline || deadline >= bond.TermEndHeight {
		return errResp(26, "backing closed: missed deadline or no protection left")
	}
	if m.Amount > effectiveRaiseCap(bond)-bond.TotalDeposits {
		return errResp(27, "deposit would cross refund cap")
	}
	covered := m.Amount
	if rem := bond.RefundCap - bond.TotalCovered; covered > rem {
		covered = rem
	}
	backer, err := t.loadAccount(m.BackerAddress)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	creator, err := t.loadAccount(bond.CreatorAddress)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	protocolFee := backingFee(m.Amount) // 1% on top of deposit, to fee pool, not refunded
	if fee > math.MaxUint64-protocolFee || m.Amount > math.MaxUint64-fee-protocolFee || backer.Amount < m.Amount+fee+protocolFee {
		return &PluginDeliverResponse{Error: ErrInsufficientFunds()}
	}
	if creator.Amount > math.MaxUint64-m.Amount {
		return &PluginDeliverResponse{Error: ErrInvalidAmount()}
	}
	pool, err := t.loadFeePool()
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := addProtocolFee(pool, protocolFee); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.payFee(backer); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	backer.Amount -= m.Amount + protocolFee
	creator.Amount += m.Amount // deposit paid straight to creator, recorded below
	if err := t.saveAccount(backer); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.saveAccount(creator); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.saveFeePool(pool); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	counter, err := t.loadCounter()
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	receiptID := counter.NextReceiptId
	counter.NextReceiptId++
	if err := t.put(KeyForCounter(), counter); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	receipt := &ReceiptRecord{
		Id: receiptID, BondId: m.BondId, Amount: covered,
		HolderAddress: m.BackerAddress, OriginalBackerAddress: m.BackerAddress,
		CreatedHeight: height,
	}
	if err := t.put(KeyForReceipt(receiptID), receipt); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	dep := &DepositRecord{BondId: m.BondId, BackerAddress: m.BackerAddress}
	if _, err := t.get(KeyForDeposit(m.BondId, m.BackerAddress), dep); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	dep.Amount += m.Amount
	dep.CoveredAmount += covered
	if err := t.put(KeyForDeposit(m.BondId, m.BackerAddress), dep); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	bond.TotalDeposits += m.Amount
	bond.TotalCovered += covered
	if err := t.put(KeyForBond(m.BondId), bond); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	return t.commit()
}

func (c *Contract) DeliverMessageHeartbeat(m *MessageHeartbeat, fee, height uint64) *PluginDeliverResponse {
	if !checkAddr(m.CreatorAddress) || !validProof(m.Proof) {
		return errResp(21, "proof is required: enter an https link or hex hash (example https://example.com/update)")
	}
	t := c.newTx(fee)
	bond, found, err := t.loadBond(m.BondId)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if !found {
		return errResp(23, "bond not found")
	}
	if !bytes.Equal(m.CreatorAddress, bond.CreatorAddress) {
		return errResp(28, "not bond creator")
	}
	if bond.Settled {
		return errResp(24, "bond settled")
	}
	if height < bond.LastHeartbeatHeight || height > bond.TermEndHeight {
		return errResp(21, "heartbeat height out of range")
	}
	if height > bond.LastHeartbeatHeight+bond.HeartbeatInterval {
		return errResp(26, "check-in window missed")
	}
	if height > math.MaxUint64-bond.HeartbeatInterval {
		return errResp(21, "heartbeat overflow")
	}
	acct, err := t.loadAccount(m.CreatorAddress)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.payFee(acct); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.saveAccount(acct); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	bond.LastHeartbeatHeight = height
	bond.LastProof = m.Proof
	bond.Checkins = append(bond.Checkins, &CheckinRecord{Height: height, Proof: m.Proof})
	if err := t.put(KeyForBond(m.BondId), bond); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	return t.commit()
}

func (c *Contract) DeliverMessageSettle(m *MessageSettle, fee, height uint64) *PluginDeliverResponse {
	if !checkAddr(m.CallerAddress) {
		return errResp(21, "invalid caller address")
	}
	t := c.newTx(fee)
	bond, found, err := t.loadBond(m.BondId)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if !found {
		return errResp(23, "bond not found")
	}
	if bond.Settled {
		return errResp(24, "bond settled")
	}
	deadline := bond.LastHeartbeatHeight + bond.HeartbeatInterval
	missed := deadline < bond.TermEndHeight && height > deadline
	met := deadline >= bond.TermEndHeight && height > bond.TermEndHeight
	if !missed && !met {
		return errResp(29, "too early to settle")
	}
	acct, err := t.loadAccount(m.CallerAddress)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.payFee(acct); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.saveAccount(acct); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	bond.Settled = true
	bond.Missed = missed
	if err := t.put(KeyForBond(m.BondId), bond); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	return t.commit()
}

// DeliverMessageClaimRefund pays the exact total of unclaimed backing
// receipts the caller holds for the bond (receipt holder, not necessarily
// the original backer). A seller who sold holds nothing and is rejected;
// double claims are rejected because receipts are marked claimed. The
// backing protocol fee is not refunded.
func (c *Contract) DeliverMessageClaimRefund(m *MessageClaimRefund, fee, height uint64) *PluginDeliverResponse {
	if !checkAddr(m.BackerAddress) {
		return errResp(21, "invalid backer address")
	}
	t := c.newTx(fee)
	bond, found, err := t.loadBond(m.BondId)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if !found {
		return errResp(23, "bond not found")
	}
	if !bond.Settled || !bond.Missed {
		return errResp(30, "no refund: bond not settled as missed")
	}
	raws, err := t.scanRange(ReceiptPrefix())
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	var total uint64
	var mine []*ReceiptRecord
	for _, k := range sortedKeys(raws) {
		receipt := &ReceiptRecord{}
		if uerr := Unmarshal(raws[k], receipt); uerr != nil {
			return &PluginDeliverResponse{Error: uerr}
		}
		if receipt.BondId != m.BondId || receipt.Claimed || !bytes.Equal(receipt.HolderAddress, m.BackerAddress) {
			continue
		}
		if total > math.MaxUint64-receipt.Amount {
			return &PluginDeliverResponse{Error: ErrInvalidAmount()}
		}
		total += receipt.Amount
		mine = append(mine, receipt)
	}
	if total == 0 {
		return errResp(31, "no unclaimed backing receipts held for this bond")
	}
	acct, err := t.loadAccount(m.BackerAddress)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if acct.Amount > math.MaxUint64-total {
		return &PluginDeliverResponse{Error: ErrInvalidAmount()}
	}
	// Fee comes out of balance+refund, so a holder with less than the fee in
	// balance can still claim; net received = refund - fee (may be <= 0 gain
	// if refund < fee, disclosed in UI). Claim fails only if balance+refund < fee.
	if err := t.payFeeFromPayout(acct, total); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.saveAccount(acct); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	for _, receipt := range mine {
		receipt.Claimed = true
		receipt.ListingPrice = 0
		if err := t.put(KeyForReceipt(receipt.Id), receipt); err != nil {
			return &PluginDeliverResponse{Error: err}
		}
	}
	// Keep the historical deposit record's claimed flag in step when the
	// original backer has now claimed at least their covered deposit.
	dep := &DepositRecord{}
	if found, err := t.get(KeyForDeposit(m.BondId, m.BackerAddress), dep); err == nil && found &&
		dep.CoveredAmount > 0 && total >= dep.CoveredAmount && !dep.Claimed {
		dep.Claimed = true
		if err := t.put(KeyForDeposit(m.BondId, m.BackerAddress), dep); err != nil {
			return &PluginDeliverResponse{Error: err}
		}
	}
	return t.commit()
}

func (c *Contract) DeliverMessageClaimBondBack(m *MessageClaimBondBack, fee, height uint64) *PluginDeliverResponse {
	if !checkAddr(m.CreatorAddress) {
		return errResp(21, "invalid creator address")
	}
	t := c.newTx(fee)
	bond, found, err := t.loadBond(m.BondId)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if !found {
		return errResp(23, "bond not found")
	}
	if !bytes.Equal(m.CreatorAddress, bond.CreatorAddress) {
		return errResp(28, "not bond creator")
	}
	if !bond.Settled {
		return errResp(30, "bond not settled")
	}
	if bond.BondReturned {
		return errResp(32, "bond already returned")
	}
	payout := bond.Amount
	if bond.Missed {
		payout = bond.Amount - bond.TotalCovered // unclaimed covered stays reserved
	}
	acct, err := t.loadAccount(m.CreatorAddress)
	if err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if acct.Amount > math.MaxUint64-payout {
		return &PluginDeliverResponse{Error: ErrInvalidAmount()}
	}
	if err := t.payFeeFromPayout(acct, payout); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	if err := t.saveAccount(acct); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	bond.BondReturned = true
	if err := t.put(KeyForBond(m.BondId), bond); err != nil {
		return &PluginDeliverResponse{Error: err}
	}
	return t.commit()
}

// bondIDFromKey extracts id for RPC listing (key layout JoinLenPrefix).
func bondIDFromKey(key []byte) uint64 {
	// segments: [len=1][101][len=8][id bytes]
	if len(key) < 11 {
		return 0
	}
	return binary.BigEndian.Uint64(key[3:11])
}
