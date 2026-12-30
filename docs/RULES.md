# Klesmos Rules — Missed Check-In Protection (100% coverage)

Opt-in bonded badge, not every launch. No own token. Missed check-in only —
heartbeat proves key holder signed, proof link is not delivery proof.
Backing itself is not staking; staking is the separate fee-share lock below.
CNPY denomination still testing. Fourteen transactions (see README),
state prefixes 100-107.

## Settlement
- Creator locks bond B, publishes refund cap C (C<=B). Raise cap must equal C:
  plugin Check and Deliver reject any bond that could accept more than C.
  Coverage is always 100%.
- Backer deposits total D<=C, paid straight to creator immediately (not
  escrowed), recorded per backer. Deposit crossing C rejected whole.
  Creator cannot back own bond (second wallet gains nothing: refund returns
  its own deposit, fees are lost).
- Heartbeat (creator only, on/before deadline height) carries proof: https
  link or hex hash only (javascript:/HTML rejected on chain), stored in
  check-in record. Not delivery proof.
- Missed deadline, settled: claim_refund pays the receipt holder(s) the exact
  deposit total once (original backer only if they still hold the receipt), fee taken
  from balance+refund (works even if balance < fee; fails only if
  balance+refund < fee, claim not consumed). Creator claim_bond_back pays
  B - total deposits; unclaimed refunds stay reserved either claim order.
- Term met, settled: backers get NO refund and no payment — support is
  spent. Creator keeps deposits, claim_bond_back pays full B.
- Fees 10000/tx not refunded. Anyone may settle when due; keeper alerts /
  settle only, heartbeat never automated.

## Protocol fees, staking, receipt trading
- Backing fee 1% on top of deposit (creator still receives exact deposit,
  refund still exact deposit; fee not refunded). Bond fee on top of bond by
  tier: tier 1 0.5% (all bonds); tier 2 0.25% (bond >= 100,000 and term
  >= 30,240 blocks); tier 3 0.1% (bond >= 1,000,000 and term >= 120,960
  blocks). Term = term end height - posted height. Tier changes only the
  fee, never refund rules. Fees round UP to the next whole unit: backing 1
  pays fee 1, backing 101 pays fee 2.
- Fees go to the on-chain fee pool; nothing is minted. Staking
  (klesmos_stake, minimum 100) locks balance for a pro-rata share of fees
  collected while staked only (accumulator; claim_fee_rewards anytime,
  claiming does not unstake). Fees collected while nobody is staked stay
  undistributed in the pool and join the next distribution. Rounding dust
  stays in the pool: pool = undistributed + unclaimed rewards + dust.
  No slashing, no promised yield; stake never backs refunds, bond alone does.
- begin_unstake starts unbonding (production default 30,240 blocks, about a
  week at 20s/block; a local proof chain may configure shorter via
  KLESMOS_UNBONDING_BLOCKS, value disclosed on the stake RPC). No rewards
  during unbonding. claim_unstaked pays all matured entries once; claiming before maturity is
  rejected and charges no fee.
- Each backing deposit issues a transferable receipt (bond, amount, holder).
  list_backing_receipt / cancel_receipt_listing / buy_backing_receipt trade
  it at a free-market price; buying your own receipt is rejected; listings
  expire at settlement (list/buy after settle rejected). Whoever holds the
  receipt(s) at missed settlement claims the exact total via claim_refund;
  a seller who sold gets nothing. If the term is met the receipt pays
  nothing, disclosed on every listing.
