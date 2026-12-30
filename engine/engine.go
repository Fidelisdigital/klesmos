package engine

import (
	"errors"
	"math"
	"regexp"
)

var (
	ErrNotCreator   = errors.New("not creator")
	ErrTooEarly     = errors.New("too early to settle")
	ErrAlreadyDone  = errors.New("already settled or claimed")
	ErrInvalid      = errors.New("invalid amount or term")
	ErrSelfBacking  = errors.New("creator cannot back own bond for refund")
	ErrNotBacker    = errors.New("not a backer")
	ErrTermNotMet   = errors.New("term not met")
	ErrMissedWindow = errors.New("check-in window missed")
)

var proofRe = regexp.MustCompile(`^(https://[^\s<>"']+|[0-9a-fA-F]{32,128})$`)

func ValidProof(s string) bool { return len(s) >= 1 && len(s) <= 512 && proofRe.MatchString(s) }

type Checkin struct {
	Height uint64
	Proof  string
}
type Bond struct {
	Creator           string
	Amount            uint64
	RefundCap         uint64
	RaiseCap          uint64
	TotalCovered      uint64
	Covered           map[string]uint64
	Checkins          []Checkin
	TermEndHeight     uint64
	HeartbeatInterval uint64
	LastHeartbeat     uint64
	Deposits          map[string]uint64
	TotalDeposits     uint64
	Settled           bool
	Missed            bool
	Claimed           map[string]bool
	BondReturned      bool
}

func NewBond(creator string, amount, refundCap, startHeight, termEndHeight, interval uint64) (*Bond, error) {
	return NewBondRaise(creator, amount, refundCap, refundCap, startHeight, termEndHeight, interval)
}
func NewBondRaise(creator string, amount, refundCap, raiseCap, startHeight, termEndHeight, interval uint64) (*Bond, error) {
	if creator == "" || amount == 0 || refundCap == 0 || refundCap > amount || raiseCap != refundCap || interval == 0 || termEndHeight <= startHeight || startHeight > math.MaxUint64-interval {
		return nil, ErrInvalid
	}
	return &Bond{Creator: creator, Amount: amount, RefundCap: refundCap, RaiseCap: raiseCap, Covered: map[string]uint64{}, TermEndHeight: termEndHeight, HeartbeatInterval: interval, LastHeartbeat: startHeight, Deposits: map[string]uint64{}, Claimed: map[string]bool{}}, nil
}

func (b *Bond) Back(backer string, amount uint64, height uint64) error {
	if b.Settled {
		return ErrAlreadyDone
	}
	if backer == b.Creator {
		return ErrSelfBacking
	}
	if backer == "" || amount == 0 {
		return ErrInvalid
	}
	if height < b.LastHeartbeat {
		return ErrInvalid
	}
	deadline := b.LastHeartbeat + b.HeartbeatInterval
	if height > deadline || deadline >= b.TermEndHeight {
		return ErrMissedWindow
	}
	if amount > b.RaiseCap-b.TotalDeposits {
		return ErrInvalid
	}
	covered := amount
	if rem := b.RefundCap - b.TotalCovered; covered > rem {
		covered = rem
	}
	b.Deposits[backer] += amount
	b.Covered[backer] += covered
	b.TotalCovered += covered
	b.TotalDeposits += amount
	return nil
}

func (b *Bond) Heartbeat(caller string, height uint64) error {
	return b.HeartbeatProof(caller, height, "https://example.com/checkin")
}
func (b *Bond) HeartbeatProof(caller string, height uint64, proof string) error {
	if !ValidProof(proof) {
		return ErrInvalid
	}
	if caller != b.Creator {
		return ErrNotCreator
	}
	if b.Settled {
		return ErrAlreadyDone
	}
	if height < b.LastHeartbeat || height > b.TermEndHeight {
		return ErrInvalid
	}
	if height > b.LastHeartbeat+b.HeartbeatInterval {
		return ErrMissedWindow
	}
	if height > math.MaxUint64-b.HeartbeatInterval {
		return ErrInvalid
	}
	b.LastHeartbeat = height
	b.Checkins = append(b.Checkins, Checkin{height, proof})
	return nil
}

func (b *Bond) Settle(height uint64) error {
	if b.Settled {
		return ErrAlreadyDone
	}
	deadline := b.LastHeartbeat + b.HeartbeatInterval
	missed := deadline < b.TermEndHeight && height > deadline
	met := deadline >= b.TermEndHeight && height > b.TermEndHeight
	if !missed && !met {
		return ErrTooEarly
	}
	b.Settled = true
	b.Missed = missed
	return nil
}

func (b *Bond) ClaimRefund(backer string) (uint64, error) {
	if !b.Settled || !b.Missed {
		return 0, ErrTermNotMet
	}
	deposit, ok := b.Deposits[backer]
	if !ok || deposit == 0 {
		return 0, ErrNotBacker
	}
	if b.Claimed[backer] {
		return 0, ErrAlreadyDone
	}
	if b.Covered[backer] == 0 {
		return 0, ErrNotBacker
	}
	_ = deposit
	b.Claimed[backer] = true
	return b.Covered[backer], nil
}

func (b *Bond) ClaimBondBack(caller string) (uint64, error) {
	if caller != b.Creator {
		return 0, ErrNotCreator
	}
	if !b.Settled {
		return 0, ErrTermNotMet
	}
	if b.BondReturned {
		return 0, ErrAlreadyDone
	}
	b.BondReturned = true
	if b.Missed {
		return b.Amount - b.TotalCovered, nil
	}
	return b.Amount, nil
}
