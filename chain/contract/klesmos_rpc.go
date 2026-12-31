package contract

import (
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
)

// JSON shapes shared with the Go API / frontend. Amounts are integer smallest
// units. No data is invented here: empty state returns an empty list.

type BondJSON struct {
	ID                  uint64        `json:"id"`
	CreatorAddress      string        `json:"creatorAddress"`
	Amount              uint64        `json:"amount"`
	RefundCap           uint64        `json:"refundCap"`
	TotalDeposits       uint64        `json:"totalDeposits"`
	TermEndHeight       uint64        `json:"termEndHeight"`
	HeartbeatInterval   uint64        `json:"heartbeatInterval"`
	LastHeartbeatHeight uint64        `json:"lastHeartbeatHeight"`
	PostedHeight        uint64        `json:"postedHeight"`
	Settled             bool          `json:"settled"`
	Missed              bool          `json:"missed"`
	BondReturned        bool          `json:"bondReturned"`
	RaiseCap            uint64        `json:"raiseCap"`
	TotalCovered        uint64        `json:"totalCovered"`
	CoveredRemaining    uint64        `json:"coveredRemaining"`
	CoveragePercent     uint64        `json:"coveragePercent"`
	LastProof           string        `json:"lastProof"`
	BondFeePaid         uint64        `json:"bondFeePaid"`
	Tier                uint64        `json:"tier"`
	Checkins            []CheckinJSON `json:"checkins"`
}
type CheckinJSON struct {
	Height uint64 `json:"height"`
	Proof  string `json:"proof"`
}

func BondToJSON(b *BondRecord) BondJSON {
	raiseCap := effectiveRaiseCap(b)
	checkins := []CheckinJSON{}
	for _, c := range b.Checkins {
		checkins = append(checkins, CheckinJSON{c.Height, c.Proof})
	}
	return BondJSON{
		ID: b.Id, CreatorAddress: hex.EncodeToString(b.CreatorAddress),
		Amount: b.Amount, RefundCap: b.RefundCap, TotalDeposits: b.TotalDeposits,
		TermEndHeight: b.TermEndHeight, HeartbeatInterval: b.HeartbeatInterval,
		LastHeartbeatHeight: b.LastHeartbeatHeight, PostedHeight: b.PostedHeight,
		Settled: b.Settled, Missed: b.Missed, BondReturned: b.BondReturned,
		RaiseCap: raiseCap, TotalCovered: b.TotalCovered,
		CoveredRemaining: b.RefundCap - b.TotalCovered,
		CoveragePercent:  b.RefundCap * 100 / raiseCap,
		LastProof:        b.LastProof, BondFeePaid: b.BondFeePaid, Tier: b.Tier, Checkins: checkins,
	}
}

type DepositJSON struct {
	BondID          uint64 `json:"bondId"`
	BackerAddress   string `json:"backerAddress"`
	Amount          uint64 `json:"amount"`
	Claimed         bool   `json:"claimed"`
	CoveredAmount   uint64 `json:"coveredAmount"`
	UncoveredAmount uint64 `json:"uncoveredAmount"`
}

func DepositToJSON(d *DepositRecord) DepositJSON {
	return DepositJSON{BondID: d.BondId, BackerAddress: hex.EncodeToString(d.BackerAddress), Amount: d.Amount, Claimed: d.Claimed, CoveredAmount: d.CoveredAmount, UncoveredAmount: d.Amount - d.CoveredAmount}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (p *Plugin) handleQueryBonds(w http.ResponseWriter, r *http.Request) {
	resp, perr := p.QueryState(0, &PluginStateReadRequest{
		Ranges: []*PluginRangeRead{{QueryId: 1, Prefix: BondPrefix(), Limit: 1000}},
	})
	if perr != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": perr.Msg})
		return
	}
	bonds := []BondJSON{}
	for _, res := range resp.Results {
		for _, e := range res.Entries {
			b := &BondRecord{}
			if err := Unmarshal(e.Value, b); err == nil {
				bonds = append(bonds, BondToJSON(b))
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"bonds": bonds})
}

func (p *Plugin) handleQueryBond(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseUint(r.URL.Query().Get("id"), 10, 64)
	if err != nil || id == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "id required"})
		return
	}
	resp, perr := p.QueryState(0, &PluginStateReadRequest{
		Keys:   []*PluginKeyRead{{QueryId: 1, Key: KeyForBond(id)}},
		Ranges: []*PluginRangeRead{{QueryId: 2, Prefix: DepositPrefixForBond(id), Limit: 1000}},
	})
	if perr != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": perr.Msg})
		return
	}
	var bond *BondJSON
	deposits := []DepositJSON{}
	for _, res := range resp.Results {
		for _, e := range res.Entries {
			if res.QueryId == 1 {
				b := &BondRecord{}
				if err := Unmarshal(e.Value, b); err == nil {
					j := BondToJSON(b)
					bond = &j
				}
			} else {
				d := &DepositRecord{}
				if err := Unmarshal(e.Value, d); err == nil {
					deposits = append(deposits, DepositToJSON(d))
				}
			}
		}
	}
	if bond == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "bond not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"bond": bond, "deposits": deposits})
}

// ---- Staking + backing-receipt trading read endpoints ----
// GET /v1/query/fee-pool
// GET /v1/query/stake?address=<hex20>
// GET /v1/query/receipts[?address=<hex20>][&bondId=<n>]
// GET /v1/query/listings
// Amounts are integer smallest units; empty state returns empty lists/zeros.

type FeePoolJSON struct {
	TotalStaked    uint64 `json:"totalStaked"`
	Undistributed  uint64 `json:"undistributed"`
	FeesIn         uint64 `json:"feesIn"`
	Distributed    uint64 `json:"distributed"`
	RewardsClaimed uint64 `json:"rewardsClaimed"`
	Held           uint64 `json:"held"` // feesIn - rewardsClaimed
	AccPerShare    string `json:"accPerShare"`
}

func FeePoolToJSON(p *FeePoolRecord) FeePoolJSON {
	acc := p.AccPerShare
	if acc == "" {
		acc = "0"
	}
	return FeePoolJSON{
		TotalStaked: p.TotalStaked, Undistributed: p.Undistributed,
		FeesIn: p.FeesIn, Distributed: p.Distributed,
		RewardsClaimed: p.RewardsClaimed, Held: p.FeesIn - p.RewardsClaimed,
		AccPerShare: acc,
	}
}

type StakeJSON struct {
	Address          string       `json:"address"`
	Amount           uint64       `json:"amount"`
	BankedRewards    uint64       `json:"bankedRewards"`
	ClaimableRewards uint64       `json:"claimableRewards"`
	SinceHeight      uint64       `json:"sinceHeight"`
	Unbonds          []UnbondJSON `json:"unbonds"`
	MinStakeAmount   uint64       `json:"minStakeAmount"`
	UnbondingBlocks  uint64       `json:"unbondingBlocks"`
	Pool             FeePoolJSON  `json:"pool"`
}

type UnbondJSON struct {
	ID             uint64 `json:"id"`
	OwnerAddress   string `json:"ownerAddress"`
	Amount         uint64 `json:"amount"`
	StartedHeight  uint64 `json:"startedHeight"`
	MaturityHeight uint64 `json:"maturityHeight"`
	Claimed        bool   `json:"claimed"`
}

func UnbondToJSON(u *UnbondRecord) UnbondJSON {
	return UnbondJSON{ID: u.Id, OwnerAddress: hex.EncodeToString(u.OwnerAddress),
		Amount: u.Amount, StartedHeight: u.StartedHeight,
		MaturityHeight: u.MaturityHeight, Claimed: u.Claimed}
}

type ReceiptJSON struct {
	ID                    uint64 `json:"id"`
	BondID                uint64 `json:"bondId"`
	Amount                uint64 `json:"amount"`
	HolderAddress         string `json:"holderAddress"`
	OriginalBackerAddress string `json:"originalBackerAddress"`
	Claimed               bool   `json:"claimed"`
	ListingPrice          uint64 `json:"listingPrice"` // 0 = not listed
	CreatedHeight         uint64 `json:"createdHeight"`
}

func ReceiptToJSON(r *ReceiptRecord) ReceiptJSON {
	return ReceiptJSON{ID: r.Id, BondID: r.BondId, Amount: r.Amount,
		HolderAddress:         hex.EncodeToString(r.HolderAddress),
		OriginalBackerAddress: hex.EncodeToString(r.OriginalBackerAddress),
		Claimed:               r.Claimed, ListingPrice: r.ListingPrice, CreatedHeight: r.CreatedHeight}
}

func (p *Plugin) queryFeePool() (*FeePoolRecord, *PluginError) {
	resp, perr := p.QueryState(0, &PluginStateReadRequest{
		Keys: []*PluginKeyRead{{QueryId: 1, Key: KeyForKlesmosFeePool()}},
	})
	if perr != nil {
		return nil, perr
	}
	pool := &FeePoolRecord{}
	for _, res := range resp.Results {
		for _, e := range res.Entries {
			_ = Unmarshal(e.Value, pool)
		}
	}
	return pool, nil
}

func (p *Plugin) handleQueryFeePool(w http.ResponseWriter, r *http.Request) {
	pool, perr := p.queryFeePool()
	if perr != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": perr.Msg})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"pool":            FeePoolToJSON(pool),
		"minStakeAmount":  MinStakeAmount,
		"unbondingBlocks": UnbondingPeriodBlocks, "blockTimeMs": BlockTimeMS, "tier2MinTermBlocks": tier2MinTermBlocks(), "tier3MinTermBlocks": tier3MinTermBlocks(),
		"backingFeeBps":   BackingFeeBps,
		"bondFeeBps":      map[string]uint64{"tier1": BondFeeBpsTier1, "tier2": BondFeeBpsTier2, "tier3": BondFeeBpsTier3},
	})
}

func parseHexAddress(s string) ([]byte, bool) {
	addr, err := hex.DecodeString(s)
	return addr, err == nil && len(addr) == 20
}

func (p *Plugin) handleQueryStake(w http.ResponseWriter, r *http.Request) {
	addr, ok := parseHexAddress(r.URL.Query().Get("address"))
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "address (hex, 20 bytes) required"})
		return
	}
	resp, perr := p.QueryState(0, &PluginStateReadRequest{
		Keys: []*PluginKeyRead{
			{QueryId: 1, Key: KeyForStake(addr)},
			{QueryId: 2, Key: KeyForKlesmosFeePool()},
		},
		Ranges: []*PluginRangeRead{{QueryId: 3, Prefix: UnbondPrefixForOwner(addr), Limit: 1000}},
	})
	if perr != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": perr.Msg})
		return
	}
	stake := &StakeRecord{StakerAddress: addr}
	pool := &FeePoolRecord{}
	unbonds := []UnbondJSON{}
	for _, res := range resp.Results {
		for _, e := range res.Entries {
			switch res.QueryId {
			case 1:
				_ = Unmarshal(e.Value, stake)
			case 2:
				_ = Unmarshal(e.Value, pool)
			case 3:
				u := &UnbondRecord{}
				if err := Unmarshal(e.Value, u); err == nil {
					unbonds = append(unbonds, UnbondToJSON(u))
				}
			}
		}
	}
	claimable, _ := claimableRewards(pool, stake)
	writeJSON(w, http.StatusOK, StakeJSON{
		Address: hex.EncodeToString(addr), Amount: stake.Amount,
		BankedRewards: stake.BankedRewards, ClaimableRewards: claimable,
		SinceHeight: stake.SinceHeight, Unbonds: unbonds,
		MinStakeAmount: MinStakeAmount, UnbondingBlocks: UnbondingPeriodBlocks,
		Pool: FeePoolToJSON(pool),
	})
}

func (p *Plugin) queryReceipts() ([]ReceiptJSON, *PluginError) {
	resp, perr := p.QueryState(0, &PluginStateReadRequest{
		Ranges: []*PluginRangeRead{{QueryId: 1, Prefix: ReceiptPrefix(), Limit: 1000}},
	})
	if perr != nil {
		return nil, perr
	}
	receipts := []ReceiptJSON{}
	for _, res := range resp.Results {
		for _, e := range res.Entries {
			rec := &ReceiptRecord{}
			if err := Unmarshal(e.Value, rec); err == nil {
				receipts = append(receipts, ReceiptToJSON(rec))
			}
		}
	}
	return receipts, nil
}

func (p *Plugin) handleQueryReceipts(w http.ResponseWriter, r *http.Request) {
	receipts, perr := p.queryReceipts()
	if perr != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": perr.Msg})
		return
	}
	addrFilter := r.URL.Query().Get("address")
	bondFilter := r.URL.Query().Get("bondId")
	out := []ReceiptJSON{}
	for _, rec := range receipts {
		if addrFilter != "" && rec.HolderAddress != addrFilter {
			continue
		}
		if bondFilter != "" {
			id, err := strconv.ParseUint(bondFilter, 10, 64)
			if err != nil || rec.BondID != id {
				continue
			}
		}
		out = append(out, rec)
	}
	writeJSON(w, http.StatusOK, map[string]any{"receipts": out})
}

func (p *Plugin) handleQueryListings(w http.ResponseWriter, r *http.Request) {
	receipts, perr := p.queryReceipts()
	if perr != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": perr.Msg})
		return
	}
	out := []ReceiptJSON{}
	for _, rec := range receipts {
		if rec.ListingPrice > 0 && !rec.Claimed {
			out = append(out, rec)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"listings": out})
}

type StakeReceiptJSON struct {
	ID                    uint64 `json:"id"`
	Amount                uint64 `json:"amount"`
	HolderAddress         string `json:"holderAddress"`
	OriginalStakerAddress string `json:"originalStakerAddress"`
	ListingPrice          uint64 `json:"listingPrice"`
	CreatedHeight         uint64 `json:"createdHeight"`
	Status                uint64 `json:"status"` // 0 active, 1 unbonding, 2 claimed
}

func StakeReceiptToJSON(r *StakeReceiptRecord) StakeReceiptJSON {
	return StakeReceiptJSON{ID: r.Id, Amount: r.Amount,
		HolderAddress:         hex.EncodeToString(r.HolderAddress),
		OriginalStakerAddress: hex.EncodeToString(r.OriginalStakerAddress),
		ListingPrice:          r.ListingPrice, CreatedHeight: r.CreatedHeight, Status: r.Status}
}

func (p *Plugin) queryStakeReceipts() ([]StakeReceiptJSON, *PluginError) {
	resp, perr := p.QueryState(0, &PluginStateReadRequest{
		Ranges: []*PluginRangeRead{{QueryId: 1, Prefix: StakeReceiptPrefix(), Limit: 1000}},
	})
	if perr != nil {
		return nil, perr
	}
	out := []StakeReceiptJSON{}
	for _, res := range resp.Results {
		for _, e := range res.Entries {
			rec := &StakeReceiptRecord{}
			if err := Unmarshal(e.Value, rec); err == nil {
				out = append(out, StakeReceiptToJSON(rec))
			}
		}
	}
	return out, nil
}

func (p *Plugin) handleQueryStakeReceipts(w http.ResponseWriter, r *http.Request) {
	receipts, perr := p.queryStakeReceipts()
	if perr != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": perr.Msg})
		return
	}
	addrFilter := r.URL.Query().Get("address")
	out := []StakeReceiptJSON{}
	for _, rec := range receipts {
		if addrFilter != "" && rec.HolderAddress != addrFilter {
			continue
		}
		out = append(out, rec)
	}
	writeJSON(w, http.StatusOK, map[string]any{"stakeReceipts": out})
}

func (p *Plugin) handleQueryStakeListings(w http.ResponseWriter, r *http.Request) {
	receipts, perr := p.queryStakeReceipts()
	if perr != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": perr.Msg})
		return
	}
	out := []StakeReceiptJSON{}
	for _, rec := range receipts {
		if rec.ListingPrice > 0 && rec.Status == StakeReceiptActive {
			out = append(out, rec)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"stakeListings": out})
}
