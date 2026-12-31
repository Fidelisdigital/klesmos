# Klesmos

Build: **klesmos build 2026-12-31.2**

**Exact refund if a bonded creator stops checking in — with fee-share staking
fee-share staking, tradable backing receipts and tradable stake receipts
in the same product, with an Explorer for chain status, blocks,
transactions and hashes.**

Creator locks a bond B and publishes a refund cap C (C ≤ B). Total backing can
never exceed C, so coverage is always **100%** — the plugin rejects any bond
that tries to raise more than its refund cap. Backers pay the creator
**immediately** (deposits are not escrowed; the bond is the refund source).

- **Creator misses a check-in deadline:** anyone settles; whoever holds the
  backing receipt(s) claims exactly the deposit total back from the bond
  (minus their own claim fee); creator claims the unused bond.
- **Creator meets the term:** backers/receipt holders receive **no refund and
  no payment** — support is spent and the receipt pays nothing. Creator keeps
  deposits and gets the full bond back.

Missed check-in only: a check-in proves the key holder signed; the proof link
is not delivery proof. No own token. Testing CNPY-denominated bonds on Canopy.

## Protocol fees, staking, receipt trading

- **Backing fee 1%** on top of the deposit (creator still receives the exact
  deposit; refund is still the exact deposit; fee not refunded).
- **Bond fee on top of the bond, by tier:** tier 1 **0.5%** (all bonds);
  tier 2 **0.25%** (bond ≥ 100,000 and term ≥ 7 days (30,240 blocks at 20s; 1,209,600 at 500ms)); tier 3 **0.1%**
  (bond ≥ 1,000,000 and term ≥ 28 days (120,960 at 20s; 4,838,400 at 500ms)). Term = term end height −
  posted height. Tier changes only the fee, never refund rules.
- Fees round **up** to the next whole unit (backing 1 pays fee 1; backing 101
  pays fee 2) and go to the on-chain fee pool. Nothing is minted.
- **Staking** (`klesmos_stake`, minimum 100) locks balance for a pro-rata share
  of protocol fees collected **while staked only** (accumulator;
  `claim_fee_rewards` anytime, claiming does not unstake). Fees collected
  while nobody is staked stay undistributed in the pool and join the next
  distribution; rounding dust stays in the pool. **No APY is promised** —
  rewards are only fees actually collected, and each claim costs the normal
  10000 tx fee, so small claims can cost more than they return. No slashing.
  Stake never backs refunds; the bond alone does.
- `begin_unstake` starts unbonding: **production default 7 days** (30,240 blocks at 20s; 1,209,600 at 500ms). A local proof chain may shorten it with
  `KLESMOS_UNBONDING_BLOCKS`; the value in force is disclosed on the stake
  RPC / Stake page. No rewards during unbonding. `claim_unstaked` pays all
  matured entries once; claiming early is rejected.
- Each backing deposit issues a **transferable receipt** (bond, amount,
  holder). `list_backing_receipt` / `cancel_receipt_listing` /
  `buy_backing_receipt` trade it at a free-market price; buying your own
  receipt is rejected; listings expire at settlement (list/buy after settle
  rejected). **Receipt risk:** if the creator meets the term the receipt pays
  nothing — the buyer can lose the full price paid. This is disclosed on
  every listing. A seller who sold gets no refund.

Seventeen transactions: register_creator, post_bond, back, heartbeat, settle,
claim_refund, claim_bond_back, klesmos_stake, claim_fee_rewards,
begin_unstake, claim_unstaked, list_backing_receipt, cancel_receipt_listing,
buy_backing_receipt, list_stake_receipt, cancel_stake_receipt_listing,
buy_stake_receipt.

- **Stake receipt:** staking issues a receipt (staked amount + fee-share
  right). List/buy/cancel it on Listings; the buyer claims fee rewards and
  unbonds the principal, the seller cannot. A listed receipt cannot begin
  unbonding. Receipt price is free-market; rewards are only fees actually
  collected while staked, no APY promised.
- **Explorer:** after account creation, the Explorer page shows real chain
  status, recent blocks, transactions with hashes, and search by tx hash,
  address or bond id, from node RPC through the API. Admin RPC is never
  exposed.
- **Ticker:** every amount is shown in CNPY (integer amount; local testnet, denomination route being tested, mainnet not proven)
  denomination; amounts are labelled CNPY in the interface.
- **Heartbeat proof is required:** an https link or hash; empty proof is
  rejected with an error naming the proof.

## Journey (one clean path)

1. Create wallet — in the browser, password-encrypted, key never sent to API.
2. Fund the address (balance shows on Account; each tx costs 10000 CNPY).
3. Creator: register, then post a bond (bond + tier fee shown before signing).
   Backer: open a bond, read the disclosure, back it (deposit + 1% fee shown;
   receipt issued to you).
4. Optional: list your receipt on Listings, or buy someone else's — read the
   term-met risk first. Optional: stake on the Stake page to share protocol
   fees collected while you are staked.
5. Creator checks in before each deadline block — or misses it.
6. Settle, then claim: refund for receipt holders if missed, bond back for
   creator, fee rewards / unstaked principal for stakers.

Every bond page shows deadline block + approximate time (from configured blockTimeMs, labelled approx.), refundable amount, fees, and the
next action for your role. Stake and Listings pages show real pool, stake,
unbonding, receipt and listing state only — empty/offline states are explicit,
never invented data.

## Setup (one command, local)

Prereqs: Go, Node 20+, git, python3, curl. Amounts are integer smallest
CNPY; fee is 10000 CNPY/tx. The script clones pinned upstream Canopy
(commit 864354c) beside this folder if needed, never builds against an
unverified checkout, uses isolated data/home inside `live/`, builds
node+plugin+API+web, starts the stack and prints version/health/height.

```bash
cd ~/klesmos-check/klesmos   # your extracted folder
bash scripts/setup.sh --fresh   # first run / reset local chain
# later runs, keep chain state:
bash scripts/setup.sh
# open http://localhost:5173
```

First journey in the browser: create account, click the local faucet
button on Account (local test funds only, API-side; disabled when
`KLESMOS_NETWORK=mainnet` or faucet env is off), register, post bond.
Normal product actions never need the terminal. Local node password
defaults to `klesmos-local-check` for the isolated local chain only
(override with `KLESMOS_NODE_PASSWORD`); unbonding defaults to 10 blocks
locally for proof (`KLESMOS_UNBONDING_BLOCKS`), production default 7 days scaled by block time.

Ports: web 5173, API 8080, node RPC 50002, plugin reads 50010, Canopy
wallet 50000, explorer 50001. **Admin/keystore 50003 is local only — never
expose it;** the API never proxies it. Chain data under `live/` is
git-ignored; never commit it.

## Tests

```bash
cd ~/workspace/klesmos && go test ./... -count=1 && go vet ./...
cd chain && go test ./... -count=1 && go vet ./...
cd ../web && npm run build && node wallet.test.mjs
# timed fuzz, one target at a time (~15s each):
cd ~/workspace/klesmos && go test ./engine -run '^$' -fuzz '^FuzzMarketStakingTrading$' -fuzztime=15s
cd chain && go test ./contract -run '^$' -fuzz '^FuzzStakingTradingContract$' -fuzztime=15s
# live staking+trading proof (fresh local chain, stack running,
# KLESMOS_UNBONDING_BLOCKS=10, validator holding 1,000,000):
cd ~/workspace/klesmos
VALIDATOR_ADDR=<validator address from live/data/genesis.json> \
GENESIS=$HOME/workspace/klesmos/live/data/genesis.json \
KLESMOS_DATA_DIR=$HOME/workspace/klesmos/live/data \
node scripts/staking-live.mjs
```

Build 2026-12-30.2 test results: **102 Go test functions** (46 root api/engine
+ 56 chain contract) plus 9 fuzz targets, all passing; race detector and
`go vet` clean in both modules; **209 wallet checks** pass; web production
build clean. Timed fuzz 15s per target, 9 targets, **399,897 executions**, no
failures (engine: FuzzEngineLifecycle 14,658; FuzzEngineNewBond 160,203;
FuzzEngineValidProof 130,041; FuzzMarketStakingTrading 13,441. Chain:
FuzzContractLifecycle 789; FuzzContractProofCheck 19,154;
FuzzContractRegisterCheck 30,989; FuzzContractPostBondCheck 29,823;
FuzzStakingTradingContract 799). Fresh copy (no `live/`, no `node_modules`):
Go tests + vet both modules, plugin/API builds, `npm ci`, wallet tests and
web build all pass from the copy. Secret scan and banned-word scan of the
source tree clean.

## Live proof (local chain, build 2026-12-30.2)

Fresh local chain (`live/data9`, height 1 at start; the previous build
2026-12-30.1 stack on `live/data6` was stopped deliberately at height 1003 —
height reset announced, old proof files kept). Local unbonding was shortened
to **10 blocks** via `KLESMOS_UNBONDING_BLOCKS` for this proof only;
production default in code is 30,240. Node + plugin + API + web together,
every Klesmos tx signed by the web wallet module and submitted through the
public API. 73 recorded steps: 58 confirmed, 15 expected rejections. Full
record: `live/staking-proof-2026-12-30.json`, driver
`scripts/staking-live.mjs`.

Main bond #1 (B=60000, C=50000, 100%, tier-1 bond fee 300), stake 50000,
back 20000 (+200 backing fee), receipt #1 listed/cancelled/relisted at 15000,
two buyers raced — exactly one won, the other was rejected
("receipt not listed for sale") and paid nothing:

| Step | State | Height | Tx hash | Signer balance after |
|---|---|---|---|---|
| klesmos_stake 50000 | confirmed | 4 | f55f03e64c79a90ba1a68e39f1685dcda24f4ae1267d56f303ed08192c8b6295 | 20000 |
| register_creator | confirmed | 5 | c08aaece82c69a518250843c3cb93d5822c3a54b3c3270c2be8b7f0b4797f4d6 | 75000 |
| post_bond (fee 300 to pool) | confirmed | 6 | 21f4ac1f3558812f2bf1c4efc5b8a6e938d3d676dd5cdd13815c835a11d85029 | 4700 |
| back 20000 (fee 200 to pool) | confirmed | 7 | b60e7b7c7b1476d2b0e4f5cb5de68f2464cec8fdbe949c9fa772a8cef6b0c47f | 39800 |
| list_backing_receipt 16000 | confirmed | 8 | 05d58fc75d9106ee27afcf04676c85a22578d582c8919d497ec3a8f0f7474bf1 | 29800 |
| cancel_receipt_listing | confirmed | 9 | b4821bc2e8b1c964cd0647e9745df8a6d1c6b720b1ecf814eecdd111f0de939d | 19800 |
| list_backing_receipt 15000 | confirmed | 10 | 3539993bbe66231cc32c847320945d92ba65c3ae4be93a655da2327930b131a3 | 9800 |
| buy_backing_receipt (loser) | failed | — | 670d7f39b9367c18d62a186885f73277f7874df1c3c7dd6cc54ea0c5e76bfc67 | 35000 (unchanged) |
| buy_backing_receipt (winner) | confirmed | 11 | 36cf1dd41658a6c4c22ae0f5b70f3b533ec5d906fb51447611b116f39203bdc6 | 10000 |
| settle (missed) | confirmed | 19 | 66bf78eadeb3de778646357daf591cb6cb965ab37a6996a556e223bc550d61f1 | 25000 |
| claim_refund (receipt holder, exact 20000) | confirmed | 20 | ec4dc0b6a578288b78efe2a3212d94a73fa2db1c845245802d986cb409c5b81c | 20000 |
| claim_refund (seller) | failed | — | 4577fcccf10a9da9000b1bfb454fc24cf62b0b469f1ab37b022b5516ae443e12 | 24800 (unchanged) |
| claim_bond_back 40000 | confirmed | 22 | 6804fc562b9d0be629b73ece291d7014e9bc8a68eaec375d9ebe54ba0114d14c | 54700 |
| claim_fee_rewards (exact 500 = 300+200) | confirmed | 23 | 9a68cdc14bdcf4d42be8b302d60c1e89e5db644066a4f683432a1b28e5df90be | 10500 |
| begin_unstake 50000 | confirmed | 24 | be2ee78e913fd692b013031d34bd541f934f106acb7288c0c90e80db2485fe22 | 500 |
| claim_unstaked (before maturity 34) | failed | — | 2e8fbc711cd463527997a37407d4c1aa878d64e283ea35ed2f69418040aa795e | 500 (unchanged) |
| claim_unstaked (matured) | confirmed | 34 | d7312a15a1e5f126e321b98f6e0e8c43ac595620ef8f831c41b148d9a496f273 | 40500 |

Met bond #2 (B=60000, C=50000, back 20000): node+plugin+API restarted
mid-term at height 40 — bond, deposits, receipts, fee pool, stake and
balances identical after restart. Heartbeat h62
`237fd241166505c14171fd8e67f72687aca68e3c52f0345a4282b587df5f0d8e`, settle met
h93 `26dc50237b5d20779dddc1a472573c694fbee023de7258cdee1833b62eb106b9`,
receipt claim rejected ("no refund: bond not settled as missed", balance
unchanged 9800), full bond back h94
`90790c85e6386c093b9d1493f7e2fdf417ee96696974cdae6e22d599f8dd4ca4`
(creator balance 69700).

Cap-race bond #3 (B=90000, C=80000, bond fee 450): 5 backers filled 50000,
5 raced the remaining 30000 at 10000 each (+100 backing fee each) — exactly
3 accepted, 2 rejected whole ("deposit would cross refund cap"), total
deposits = exact cap 80000, 8 receipts issued. Cap-full back of 1 rejected
free. Settle missed h117
`bf09b20ed65c398f658472fcbe91068bcee2e24091912d66d4bb3dae704b8236`; 8 accepted
backers claimed twice concurrently — 8 paid exactly once, 8 duplicates
rejected, accepted balances 900 each, rejected 21000 each; unused bond back
h119 `4e9b2a0886279baaa62c8956d4a1645933c28b8bb816280f5dfa5bff54e5b704`.

Final fee pool: feesIn 2250 (500 main + 500 met + 450 stress bond + 800
stress backing), rewardsClaimed 500, undistributed/held 1750 (collected
while nobody was staked), totalStaked 0. Final balances: validator 53000
(from 1,000,000 genesis), staker 40500, creator 54700, seller 24800, winning
buyer 20000, losing buyer 25000, met creator 69700, met backer 9800, stress
creator 71550. Badge SVG/JSON and alerts (claim-open for bonds 1 and 3) from
real state; admin paths via API 404; unsigned tx submit 400; web root 200.
Node stopped at height 120: API status `nodeUp:false, pluginUp:false,
height:null`, bonds/fee-pool 502, web still serves — no invented data; node
restarted and height resumed from 120. Stack left running (web 5173, API
8080, node 50002, plugin 50010) on the local proof chain.

Earlier proofs kept: build 2026-12-29.4 full-coverage lifecycle (heights
174–189) and build 2026-12-30.1 missed/met/stress runs — see
`live/full-proof*.json`, `live/met-proof-2026-12-30.json`,
`live/stress-proof-2026-12-30.json`.

Layout: `chain/` Go Canopy plugin (fourteen transactions, prefixes 100–107),
`engine/` rules, `api/` Go API (bonds, fee pool, stake, receipts, listings,
badge, alerts, signed-tx proxy), `web/` React + embedded Ed25519 wallet,
`scripts/` keeper (dry-run default) and live proof drivers, `docs/RULES.md`.

## Redwood Fast BFT recalibration (build 2026-12-31.2)

Upstream PR #648 is already in pinned Canopy `864354c`: config keys
`proposerMode` (`vrf` default / `stakeWeightedRoundRobin` fast),
`roundRobinBlockIntervalMS` (default 500), `blockConsensusLeadTimeMS`
(175), `maximumFutureBlockTimeMS` (1000). Run local Redwood proof with
`KLESMOS_REDWOOD=1 bash scripts/setup.sh --fresh`; it sets those keys and
`KLESMOS_BLOCK_TIME_MS=500`. Default remains 20s/VRF.

Klesmos timing is duration-based so real durations do not shrink at 500ms:
tier2 term and unbonding stay 7 days (30,240 blocks at 20s → 1,209,600 at
500ms), tier3 term stays 28 days (120,960 → 4,838,400), UI approx times and
term/check-in presets scale from `/api/status` `blockTimeMs`. Money rules
unchanged. Local proof unbonding remains 10 blocks, disclosed. This proves
Redwood config locally in Klesmos, not mainnet deployment.
