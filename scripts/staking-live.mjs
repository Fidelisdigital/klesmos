// Live staking + receipt-trading proof (build 2026-12-30.2): one product,
// wallet-signed through the public API exactly as the browser does.
// Covers: stake, bond+backing protocol fees into the pool, receipt issue,
// list/cancel/relist, concurrent buys (one wins), missed settle, holder
// refund, seller rejected, exact fee-reward claim, begin_unstake, early
// claim_unstaked rejected, mature claim paid, met lifecycle (heartbeat,
// settle met, full bond back, receipt claim rejected), mid-term restart of
// node+plugin+API with state unchanged, many-backer cap race with fees,
// concurrent duplicate claims, badge/alerts/admin-404/unsigned-400 checks,
// and node-offline honest API/web states (node restarted after).
//
// Env: KLESMOS_WALLET_PASSWORD, KLESMOS_NODE_PASSWORD, VALIDATOR_ADDR,
// GENESIS (fund helper), KLESMOS_DATA_DIR (restart/offline), optional
// KLESMOS_API, STAKING_PROOF. Local chain only. The local proof chain runs
// KLESMOS_UNBONDING_BLOCKS=10 (disclosed in the proof); production default
// in code is 30240. Validator must hold 1,000,000 at start (fresh genesis);
// total funding + fund fees planned below is 947,000.
import { execFileSync, execSync, spawn } from 'node:child_process';
import { writeFileSync, openSync } from 'node:fs';
import { createWallet, unlockWallet, signTx } from '../web/src/wallet.js';

const API = process.env.KLESMOS_API || 'http://127.0.0.1:8080';
const WEB = process.env.KLESMOS_WEB || 'http://127.0.0.1:5173';
const PW = process.env.KLESMOS_WALLET_PASSWORD;
const VALIDATOR = process.env.VALIDATOR_ADDR;
const DATA_DIR = process.env.KLESMOS_DATA_DIR;
const LIVE_DIR = process.env.HOME + '/workspace/klesmos/live';
const PROOF_PATH = process.env.STAKING_PROOF || LIVE_DIR + '/staking-proof-2026-12-30.json';
if (!PW || !VALIDATOR || !process.env.KLESMOS_NODE_PASSWORD || !DATA_DIR) {
  throw new Error('set KLESMOS_WALLET_PASSWORD, KLESMOS_NODE_PASSWORD, VALIDATOR_ADDR, KLESMOS_DATA_DIR');
}
const FEE = 10000;
const sleep = ms => new Promise(r => setTimeout(r, ms));
const j = async (url, opt) => {
  const r = await fetch(url, opt); const t = await r.text();
  if (!r.ok) throw new Error(url + ' ' + r.status + ' ' + t);
  return JSON.parse(t);
};
const raw = async (url, opt) => { const r = await fetch(url, opt); return { status: r.status, text: await r.text() }; };
const status = () => j(API + '/api/status');
const balance = async a => (await j(`${API}/api/account?address=${a}`)).amount ?? 0;
const feePool = () => j(API + '/api/fee-pool');
const stakeOf = a => j(`${API}/api/stake?address=${a}`);
const bondState = id => j(`${API}/api/bonds/${id}`);
const receiptsOf = q => j(`${API}/api/receipts${q}`).then(d => d.receipts);

const steps = [];
const checks = {};
function record(s) { steps.push(s); console.log(JSON.stringify(s)); return s; }
function assertEq(got, want, label) {
  if (got !== want) throw new Error(`${label}: got ${got} want ${want}`);
  console.log('ok', label, got);
}
function assertDeepEq(got, want, label) {
  if (JSON.stringify(got) !== JSON.stringify(want)) {
    throw new Error(`${label}:\n got ${JSON.stringify(got)}\nwant ${JSON.stringify(want)}`);
  }
  console.log('ok', label);
}

async function waitState(hash, sender) {
  for (let i = 0; i < 120; i++) {
    const q = await j(`${API}/api/tx/status?hash=${hash}&sender=${sender}`);
    if (q.state !== 'pending') return q;
    await sleep(700);
  }
  throw new Error('still pending ' + hash);
}
const submit = tx => j(API + '/api/tx/submit', {
  method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(tx),
});
async function sendConcurrent(jobs) {
  const st = await status();
  const signed = [];
  for (const job of jobs) {
    signed.push({ ...job, tx: await signTx(job.session, job.type, job.msg, st.height) });
    await sleep(3);
  }
  const hashes = await Promise.all(signed.map(s => submit(s.tx)));
  return Promise.all(signed.map(async (s, i) => {
    const q = await waitState(hashes[i], s.session.address);
    return record({
      phase: s.phase, type: s.type, state: q.state, hash: hashes[i], height: q.height,
      signer: s.session.address, signerBalanceAfter: await balance(s.session.address),
      error: q.error || null,
    });
  }));
}
async function send(session, type, msg, phase, expect = 'confirmed') {
  const [r] = await sendConcurrent([{ session, type, msg, phase }]);
  if (r.state !== expect) throw new Error(`${phase} ${type} expected ${expect} got ${r.state} ${r.error || ''}`);
  return r;
}
async function waitHeight(pred, label) {
  for (let i = 0; i < 240; i++) {
    const st = await status();
    if (pred(st.height)) return st.height;
    await sleep(700);
  }
  throw new Error('timeout waiting height: ' + label);
}
async function fund(wallets) {
  // wallets: [{session, amount, who}] funded from local validator in batches.
  for (let i = 0; i < wallets.length; i += 7) {
    const batch = wallets.slice(i, i + 7).map(w => {
      const out = execFileSync(LIVE_DIR + '/fund', [w.session.address, String(w.amount)],
        { env: process.env }).toString();
      return { ...w, hash: JSON.parse(out) };
    });
    await Promise.all(batch.map(async w => {
      const q = await waitState(w.hash, VALIDATOR);
      record({ phase: 'fund', type: 'fund_send', who: w.who, state: q.state, hash: w.hash,
        height: q.height, to: w.session.address, amount: w.amount, error: q.error || null });
      if (q.state !== 'confirmed') throw new Error('fund failed ' + w.who + ' ' + (q.error || ''));
    }));
  }
  for (const w of wallets) assertEq(await balance(w.session.address), w.amount, 'funded ' + w.who);
}
async function newWallet() {
  const w = await createWallet(PW);
  return unlockWallet(w.stored, PW); // unlock path proves encrypted roundtrip
}

// --- stack restart / offline helpers (local only, env password) ---
function killStack() {
  execSync(`pkill -f 'klesmos-ap[i]' || true`);
  execSync(`pkill -f 'canop[y] start --data-dir ${DATA_DIR}' || true`);
  execSync(`sleep 2; pkill -f 'go-plugi[n]' || true`);
}
function startNode() {
  const log = openSync(LIVE_DIR + '/logs/canopy-staking.log', 'a');
  const p = spawn('./canopy',
    ['start', '--data-dir', DATA_DIR, '--password', process.env.KLESMOS_NODE_PASSWORD,
     '--nickname', 'klesmos-validator'],
    { cwd: LIVE_DIR, env: { ...process.env, KLESMOS_UNBONDING_BLOCKS: '10' },
      detached: true, stdio: ['ignore', log, log] });
  p.unref();
}
function startApi() {
  const log = openSync(LIVE_DIR + '/logs/api-staking.log', 'a');
  const p = spawn('./klesmos-api', [],
    { cwd: LIVE_DIR, env: process.env, detached: true, stdio: ['ignore', log, log] });
  p.unref();
}
async function waitStackUp(label) {
  for (let i = 0; i < 120; i++) {
    try {
      const st = await status();
      if (st.nodeUp && st.pluginUp && st.height > 0) { console.log('stack up', label, JSON.stringify(st)); return st; }
    } catch {}
    await sleep(1000);
  }
  throw new Error('stack did not come up: ' + label);
}

const proof = { build: null, api: API, validator: VALIDATOR, dataDir: DATA_DIR,
  localUnbondingBlocks: 10, productionDefaultUnbondingBlocks: 30240, steps, checks };
try {
  const st0 = await status();
  if (!st0.nodeUp || !st0.pluginUp) throw new Error('node/plugin not up ' + JSON.stringify(st0));
  proof.build = st0.version; proof.statusStart = st0;
  const fp0 = await feePool();
  proof.feePoolStart = fp0;
  assertEq(fp0.unbondingBlocks, 10, 'local unbonding blocks disclosed');
  assertEq(fp0.minStakeAmount, 100, 'min stake');
  assertEq(fp0.backingFeeBps, 100, 'backing fee bps');
  assertDeepEq(fp0.bondFeeBps, { tier1: 50, tier2: 25, tier3: 10 }, 'bond fee tiers bps');
  const validatorBefore = await balance(VALIDATOR);
  proof.validatorBefore = validatorBefore;
  console.log('validator balance', validatorBefore);
  if (validatorBefore < 947000) throw new Error('validator underfunded for planned proof: ' + validatorBefore);

  // ================= main: stake -> bond -> back -> trade -> miss =================
  const staker = await newWallet();
  const creator = await newWallet();
  const seller = await newWallet();
  const buyerA = await newWallet();
  const buyerB = await newWallet();
  proof.addresses = { staker: staker.address, creator: creator.address, seller: seller.address,
    buyerA: buyerA.address, buyerB: buyerB.address };
  await fund([
    { session: staker, amount: 80000, who: 'staker' },
    { session: creator, amount: 85000, who: 'creator' },
    { session: seller, amount: 70000, who: 'seller' },
    { session: buyerA, amount: 35000, who: 'buyerA' },
    { session: buyerB, amount: 35000, who: 'buyerB' },
  ]);

  await send(staker, 'klesmos_stake', { stakerAddress: staker.address, amount: 50000 }, 'stake');
  assertEq(await balance(staker.address), 20000, 'staker after stake 50000');
  let sk = await stakeOf(staker.address);
  assertEq(sk.amount, 50000, 'stake record amount');
  assertEq(sk.claimableRewards, 0, 'no rewards before fees');
  assertEq(sk.pool.totalStaked, 50000, 'pool totalStaked');

  await send(creator, 'register_creator',
    { creatorAddress: creator.address, handle: 'staking-creator', profileHash: '' }, 'register');
  let st = await status();
  await send(creator, 'post_bond', { creatorAddress: creator.address, amount: 60000,
    refundCap: 50000, raiseCap: 50000, termEndHeight: st.height + 80, heartbeatInterval: 12 }, 'post-bond');
  let bonds = (await j(API + '/api/bonds')).bonds;
  const bond = bonds[bonds.length - 1];
  proof.mainBondId = bond.id;
  assertEq(bond.coveragePercent, 100, 'main coverage');
  assertEq(bond.bondFeePaid, 300, 'bond fee tier1 0.5% of 60000');
  assertEq(bond.tier, 1, 'bond tier');
  assertEq(await balance(creator.address), 4700, 'creator after bond+fee');
  let fp = await feePool();
  assertEq(fp.pool.feesIn, 300, 'pool feesIn after bond fee');
  assertEq(fp.pool.distributed, 300, 'pool distributed after bond fee');
  assertEq((await stakeOf(staker.address)).claimableRewards, 300, 'staker claimable after bond fee');

  await send(seller, 'back', { backerAddress: seller.address, bondId: bond.id, amount: 20000 }, 'back');
  assertEq(await balance(seller.address), 39800, 'seller after back 20000 + 200 fee');
  assertEq(await balance(creator.address), 24700, 'creator received exact deposit');
  fp = await feePool();
  assertEq(fp.pool.feesIn, 500, 'pool feesIn after backing fee 200');
  assertEq((await stakeOf(staker.address)).claimableRewards, 500, 'staker claimable exact 500');
  let receipts = await receiptsOf(`?bondId=${bond.id}`);
  assertEq(receipts.length, 1, 'one receipt issued');
  const receipt = receipts[0];
  proof.mainReceiptId = receipt.id;
  assertEq(receipt.amount, 20000, 'receipt amount');
  assertEq(receipt.holderAddress, seller.address, 'receipt holder is seller');

  await send(seller, 'list_backing_receipt',
    { holderAddress: seller.address, receiptId: receipt.id, price: 16000 }, 'list-receipt');
  assertEq((await j(API + '/api/listings')).listings.length, 1, 'listing visible');
  await send(seller, 'cancel_receipt_listing',
    { holderAddress: seller.address, receiptId: receipt.id }, 'cancel-listing');
  assertEq((await j(API + '/api/listings')).listings.length, 0, 'listing cancelled');
  await send(seller, 'list_backing_receipt',
    { holderAddress: seller.address, receiptId: receipt.id, price: 15000 }, 'relist-receipt');
  assertEq(await balance(seller.address), 9800, 'seller after list/cancel/relist fees');

  const buys = await sendConcurrent([
    { session: buyerA, type: 'buy_backing_receipt', phase: 'buy-race-a',
      msg: { buyerAddress: buyerA.address, receiptId: receipt.id } },
    { session: buyerB, type: 'buy_backing_receipt', phase: 'buy-race-b',
      msg: { buyerAddress: buyerB.address, receiptId: receipt.id } },
  ]);
  const won = buys.filter(r => r.state === 'confirmed');
  const lost = buys.filter(r => r.state === 'failed');
  assertEq(won.length, 1, 'concurrent buys: exactly one wins');
  assertEq(lost.length, 1, 'concurrent buys: exactly one rejected');
  const winner = won[0].signer === buyerA.address ? buyerA : buyerB;
  const loser = winner === buyerA ? buyerB : buyerA;
  proof.concurrentBuy = { winner: winner.address, loser: loser.address,
    winnerHash: won[0].hash, loserHash: lost[0].hash, loserError: lost[0].error };
  assertEq(await balance(winner.address), 10000, 'winner paid price 15000 + fee');
  assertEq(await balance(loser.address), 35000, 'loser paid nothing (no double pay)');
  assertEq(await balance(seller.address), 24800, 'seller received sale price once');
  receipts = await receiptsOf(`?bondId=${bond.id}`);
  assertEq(receipts[0].holderAddress, winner.address, 'receipt holder is winner');
  assertEq(receipts[0].listingPrice, 0, 'listing cleared after sale');

  // miss deadline, settle, holder claims exact refund, seller gets nothing
  const cur1 = (await bondState(bond.id)).bond;
  await waitHeight(h => h > cur1.lastHeartbeatHeight + cur1.heartbeatInterval, 'main deadline missed');
  await send(loser, 'settle', { callerAddress: loser.address, bondId: bond.id }, 'settle-missed');
  assertEq(await balance(loser.address), 25000, 'loser settled (fee only)');
  const settled1 = (await bondState(bond.id)).bond;
  if (!settled1.settled || !settled1.missed) throw new Error('main bond not settled missed');
  await send(winner, 'claim_refund', { backerAddress: winner.address, bondId: bond.id }, 'holder-claim-refund');
  assertEq(await balance(winner.address), 20000, 'winner exact refund 20000 minus claim fee');
  await send(seller, 'claim_refund', { backerAddress: seller.address, bondId: bond.id },
    'seller-claim-rejected', 'failed');
  assertEq(await balance(seller.address), 24800, 'seller claim rejected, balance unchanged');
  await send(creator, 'claim_bond_back', { creatorAddress: creator.address, bondId: bond.id }, 'claim-bond-back');
  assertEq(await balance(creator.address), 54700, 'creator unused bond 40000 back minus fee');

  // exact fee rewards, unstake, early claim rejected, mature claim paid
  await send(staker, 'claim_fee_rewards', { stakerAddress: staker.address }, 'claim-fee-rewards');
  assertEq(await balance(staker.address), 10500, 'staker rewards 500 minus claim fee');
  fp = await feePool();
  assertEq(fp.pool.rewardsClaimed, 500, 'pool rewardsClaimed');
  assertEq(fp.pool.held, 0, 'pool held after reward claim');
  const begin = await send(staker, 'begin_unstake',
    { stakerAddress: staker.address, amount: 50000 }, 'begin-unstake');
  assertEq(await balance(staker.address), 500, 'staker after begin_unstake fee');
  sk = await stakeOf(staker.address);
  assertEq(sk.amount, 0, 'stake zero after begin_unstake');
  assertEq(sk.unbonds.length, 1, 'one unbond entry');
  assertEq(sk.unbonds[0].amount, 50000, 'unbond amount');
  assertEq(sk.unbonds[0].maturityHeight, begin.height + 10, 'unbond maturity = begin + 10 local blocks');
  proof.unbond = sk.unbonds[0];
  await send(staker, 'claim_unstaked', { stakerAddress: staker.address },
    'claim-unstaked-early-rejected', 'failed');
  assertEq(await balance(staker.address), 500, 'early claim_unstaked rejected, unchanged');
  await waitHeight(h => h >= sk.unbonds[0].maturityHeight, 'unbond matured');
  await send(staker, 'claim_unstaked', { stakerAddress: staker.address }, 'claim-unstaked');
  assertEq(await balance(staker.address), 40500, 'staker unstaked 50000 back minus fee');
  assertEq((await stakeOf(staker.address)).unbonds[0].claimed, true, 'unbond marked claimed');

  // ================= met lifecycle + mid-term restart =================
  const creator2 = await newWallet();
  const backer2 = await newWallet();
  proof.addresses.creator2 = creator2.address;
  proof.addresses.backer2 = backer2.address;
  await fund([
    { session: creator2, amount: 100000, who: 'creator2' },
    { session: backer2, amount: 40000, who: 'backer2' },
  ]);
  await send(creator2, 'register_creator',
    { creatorAddress: creator2.address, handle: 'met-creator-2', profileHash: '' }, 'met-register');
  st = await status();
  const metTermEnd = st.height + 54;
  await send(creator2, 'post_bond', { creatorAddress: creator2.address, amount: 60000,
    refundCap: 50000, raiseCap: 50000, termEndHeight: metTermEnd, heartbeatInterval: 30 }, 'met-post-bond');
  bonds = (await j(API + '/api/bonds')).bonds;
  const metBond = bonds[bonds.length - 1];
  proof.metBondId = metBond.id;
  await send(backer2, 'back', { backerAddress: backer2.address,
    bondId: metBond.id, amount: 20000 }, 'met-back');
  assertEq(await balance(backer2.address), 9800, 'backer2 after back + fee');
  assertEq(await balance(creator2.address), 39700, 'creator2 after deposit');
  const metReceipts = await receiptsOf(`?bondId=${metBond.id}`);
  assertEq(metReceipts.length, 1, 'met receipt issued');
  proof.metReceiptId = metReceipts[0].id;

  // restart node+plugin+API mid-term; state must be identical after
  const beforeRestart = {
    bond: await bondState(metBond.id), receipts: await receiptsOf(`?bondId=${metBond.id}`),
    feePool: await feePool(), stake: await stakeOf(staker.address),
    balances: { creator2: await balance(creator2.address), backer2: await balance(backer2.address),
      staker: await balance(staker.address) },
    status: await status(),
  };
  console.log('restarting stack mid-term at height', beforeRestart.status.height);
  killStack();
  await sleep(2000);
  startNode(); startApi();
  const afterUp = await waitStackUp('after mid-term restart');
  const afterRestart = {
    bond: await bondState(metBond.id), receipts: await receiptsOf(`?bondId=${metBond.id}`),
    feePool: await feePool(), stake: await stakeOf(staker.address),
    balances: { creator2: await balance(creator2.address), backer2: await balance(backer2.address),
      staker: await balance(staker.address) },
    status: afterUp,
  };
  assertDeepEq(afterRestart.bond, beforeRestart.bond, 'restart: bond+deposits identical');
  assertDeepEq(afterRestart.receipts, beforeRestart.receipts, 'restart: receipts identical');
  assertDeepEq(afterRestart.feePool, beforeRestart.feePool, 'restart: fee pool identical');
  assertDeepEq(afterRestart.stake, beforeRestart.stake, 'restart: stake identical');
  assertDeepEq(afterRestart.balances, beforeRestart.balances, 'restart: balances identical');
  checks.restartMidTerm = { heightBefore: beforeRestart.status.height,
    heightAfter: afterUp.height, bondId: metBond.id, stateIdentical: true };

  // Let the restarted node settle for a few blocks before signing again,
  // then heartbeat whenever the deadline needs extending past term end.
  await waitHeight(h => h >= afterUp.height + 3, 'post-restart blocks');
  for (;;) {
    const cur = (await bondState(metBond.id)).bond;
    const deadline = cur.lastHeartbeatHeight + cur.heartbeatInterval;
    if (deadline >= cur.termEndHeight) break;
    const h = (await status()).height;
    if (h < deadline - 6) { await sleep(700); continue; }
    await send(creator2, 'heartbeat', { creatorAddress: creator2.address, bondId: metBond.id,
      proof: 'https://example.com/met-update' }, 'met-heartbeat');
  }
  await waitHeight(h => h > metTermEnd, 'met term end passed');
  await send(creator2, 'settle', { callerAddress: creator2.address, bondId: metBond.id }, 'met-settle');
  const settledMet = (await bondState(metBond.id)).bond;
  if (!settledMet.settled || settledMet.missed) throw new Error('met bond not settled met');
  await send(backer2, 'claim_refund', { backerAddress: backer2.address, bondId: metBond.id },
    'met-receipt-claim-rejected', 'failed');
  assertEq(await balance(backer2.address), 9800, 'met receipt pays nothing, balance unchanged');
  await send(creator2, 'claim_bond_back', { creatorAddress: creator2.address, bondId: metBond.id },
    'met-claim-bond-back');
  assertEq(await balance(creator2.address), 69700, 'creator2 full bond 60000 back minus fees');

  // ================= cap-race stress with fees =================
  const creator3 = await newWallet();
  const stressBackers = [];
  for (let i = 0; i < 10; i++) stressBackers.push(await newWallet());
  proof.addresses.creator3 = creator3.address;
  proof.addresses.stressBackers = stressBackers.map(b => b.address);
  await fund([
    { session: creator3, amount: 112000, who: 'creator3' },
    ...stressBackers.map((b, i) => ({ session: b, amount: 21000, who: 'stress-backer' + i })),
  ]);
  await send(creator3, 'register_creator',
    { creatorAddress: creator3.address, handle: 'stress-creator-2', profileHash: '' }, 'stress-register');
  st = await status();
  await send(creator3, 'post_bond', { creatorAddress: creator3.address, amount: 90000,
    refundCap: 80000, raiseCap: 80000, termEndHeight: st.height + 80, heartbeatInterval: 14 },
    'stress-post-bond');
  bonds = (await j(API + '/api/bonds')).bonds;
  const stressBond = bonds[bonds.length - 1];
  proof.stressBondId = stressBond.id;
  assertEq(stressBond.bondFeePaid, 450, 'stress bond fee 0.5% of 90000');
  const fill = await sendConcurrent(stressBackers.slice(0, 5).map(b => ({
    session: b, type: 'back', phase: 'stress-fill',
    msg: { backerAddress: b.address, bondId: stressBond.id, amount: 10000 } })));
  assertEq(fill.filter(r => r.state === 'confirmed').length, 5, 'stress fill confirmed');
  const race = await sendConcurrent(stressBackers.slice(5).map(b => ({
    session: b, type: 'back', phase: 'stress-cap-race',
    msg: { backerAddress: b.address, bondId: stressBond.id, amount: 10000 } })));
  assertEq(race.filter(r => r.state === 'confirmed').length, 3, 'cap race accepted 3');
  assertEq(race.filter(r => r.state === 'failed').length, 2, 'cap race rejected 2');
  let cur = await bondState(stressBond.id);
  assertEq(cur.bond.totalDeposits, 80000, 'stress deposits exact cap');
  assertEq(cur.deposits.length, 8, 'stress accepted deposit records');
  const stressReceipts = await receiptsOf(`?bondId=${stressBond.id}`);
  assertEq(stressReceipts.length, 8, 'stress receipts issued to accepted only');
  const acceptedAddrs = new Set(cur.deposits.map(d => d.backerAddress));
  const accepted = stressBackers.filter(b => acceptedAddrs.has(b.address));
  const rejected = stressBackers.filter(b => !acceptedAddrs.has(b.address));
  proof.stress = { accepted: accepted.map(b => b.address), rejected: rejected.map(b => b.address),
    fillConfirmed: 5, raceAccepted: 3, raceRejected: 2, cap: 80000 };
  await send(rejected[0], 'back', { backerAddress: rejected[0].address, bondId: stressBond.id, amount: 1 },
    'stress-cap-full-rejected', 'failed');
  assertEq(await balance(rejected[0].address), 21000, 'cap-full back rejected, no fee');
  for (const b of accepted) assertEq(await balance(b.address), 900, 'accepted backer balance');
  assertEq(await balance(creator3.address), 81550, 'creator3 after deposits');
  const curS = (await bondState(stressBond.id)).bond;
  await waitHeight(h => h > curS.lastHeartbeatHeight + curS.heartbeatInterval, 'stress deadline missed');
  await send(creator3, 'settle', { callerAddress: creator3.address, bondId: stressBond.id }, 'stress-settle');
  const claimJobs = [];
  for (const b of accepted) {
    claimJobs.push({ session: b, type: 'claim_refund', phase: 'stress-claim-a',
      msg: { backerAddress: b.address, bondId: stressBond.id } });
    claimJobs.push({ session: b, type: 'claim_refund', phase: 'stress-claim-b',
      msg: { backerAddress: b.address, bondId: stressBond.id } });
  }
  const claims = await sendConcurrent(claimJobs);
  assertEq(claims.filter(r => r.state === 'confirmed').length, 8, 'stress claims paid once each');
  assertEq(claims.filter(r => r.state === 'failed').length, 8, 'stress duplicate claims rejected');
  for (const b of accepted) assertEq(await balance(b.address), 900, 'accepted after exact refund');
  await send(creator3, 'claim_bond_back', { creatorAddress: creator3.address, bondId: stressBond.id },
    'stress-claim-bond-back');
  assertEq(await balance(creator3.address), 71550, 'creator3 unused bond back');
  fp = await feePool();
  assertEq(fp.pool.feesIn, 2250, 'final pool feesIn 500+500+450+800');
  assertEq(fp.pool.rewardsClaimed, 500, 'final pool rewardsClaimed');
  assertEq(fp.pool.undistributed, 1750, 'final pool undistributed (no staker then)');
  assertEq(fp.pool.held, 1750, 'final pool held');
  assertEq(fp.pool.totalStaked, 0, 'final totalStaked');
  proof.feePoolFinal = fp;

  // ================= badge / alerts / admin / unsigned / web =================
  const badgeJson = await j(`${API}/api/badge/${bond.id}`);
  const badgeSvg = await raw(`${API}/api/badge/${bond.id}.svg`);
  assertEq(badgeSvg.status, 200, 'badge svg status');
  if (!badgeSvg.text.includes('Klesmos Bonded #' + bond.id)) throw new Error('badge svg content');
  const alerts = await j(API + '/api/alerts');
  if (!alerts.alerts.some(a => a.bondId === bond.id && a.kind === 'claim-open')) {
    throw new Error('alerts missing claim-open for main bond ' + JSON.stringify(alerts));
  }
  const admin1 = await raw(API + '/api/admin/keystore-get', { method: 'POST',
    headers: { 'Content-Type': 'application/json' }, body: '{}' });
  const admin2 = await raw(API + '/v1/admin/keystore-get', { method: 'POST',
    headers: { 'Content-Type': 'application/json' }, body: '{}' });
  assertEq(admin1.status, 404, 'admin path via API 404');
  assertEq(admin2.status, 404, 'admin v1 path via API 404');
  const unsigned = await raw(API + '/api/tx/submit', { method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ type: 'klesmos_stake', msg: { stakerAddress: staker.address, amount: 1000 } }) });
  assertEq(unsigned.status, 400, 'unsigned tx 400');
  const webRoot = await raw(WEB + '/');
  assertEq(webRoot.status, 200, 'web root 200');
  checks.badge = { bondId: bond.id, json: badgeJson, svgStatus: badgeSvg.status };
  checks.alerts = alerts;
  checks.admin404 = [admin1.status, admin2.status];
  checks.unsigned400 = unsigned.status;
  checks.webRootStatus = webRoot.status;

  proof.balances = {
    validator: await balance(VALIDATOR), staker: await balance(staker.address),
    creator: await balance(creator.address), seller: await balance(seller.address),
    winner: await balance(winner.address), loser: await balance(loser.address),
    creator2: await balance(creator2.address), backer2: await balance(backer2.address),
    creator3: await balance(creator3.address),
    stressAcceptedEach: 900, stressRejectedEach: 21000,
  };
  assertEq(proof.balances.validator, validatorBefore - 947000, 'validator final exact');

  // ================= node offline: honest states, then restart =================
  const heightBeforeOffline = (await status()).height;
  execSync(`pkill -f 'canop[y] start --data-dir ${DATA_DIR}' || true`);
  await sleep(3000);
  execSync(`pkill -f 'go-plugi[n]' || true`);
  await sleep(1000);
  const offStatus = await j(API + '/api/status');
  const offBonds = await raw(API + '/api/bonds');
  const offPool = await raw(API + '/api/fee-pool');
  const offWeb = await raw(WEB + '/');
  assertEq(offStatus.nodeUp, false, 'offline status nodeUp false');
  assertEq(offStatus.pluginUp, false, 'offline status pluginUp false');
  assertEq(offStatus.height, null, 'offline status height null (no fake height)');
  assertEq(offBonds.status, 502, 'offline bonds 502');
  assertEq(offPool.status, 502, 'offline fee-pool 502');
  assertEq(offWeb.status, 200, 'web still serves while node offline');
  checks.offline = { heightBeforeOffline, status: offStatus, bondsStatus: offBonds.status,
    feePoolStatus: offPool.status, webStatus: offWeb.status };
  startNode();
  const backUp = await waitStackUp('after offline restart');
  checks.offline.heightAfterRestart = backUp.height;
  if (backUp.height < heightBeforeOffline) throw new Error('height went backwards after offline restart');

  proof.statusEnd = await status();
  proof.counts = { steps: steps.length,
    confirmed: steps.filter(s => s.state === 'confirmed').length,
    failedExpected: steps.filter(s => s.state === 'failed').length };
  writeFileSync(PROOF_PATH, JSON.stringify(proof, null, 2));
  console.log('STAKING LIVE PASS proof', PROOF_PATH, 'steps', steps.length,
    'height', proof.statusEnd.height, 'version', proof.statusEnd.version);
} catch (e) {
  proof.error = String(e && e.message || e);
  try { writeFileSync(PROOF_PATH, JSON.stringify(proof, null, 2)); } catch {}
  console.error('STAKING LIVE FAIL', proof.error, 'partial proof', PROOF_PATH);
  process.exit(1);
}
