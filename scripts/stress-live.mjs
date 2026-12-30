// Live stress proof (build 2026-12-30.1): many backers fill a bond to its
// exact refund cap, concurrent backs race the remaining cap (only the cap
// total is accepted), concurrent duplicate claims pay exactly once, and
// balances/fees are checked to the unit. Leaves a second active bond open
// so a mid-term restart can be checked against it. Local chain only.
//
// Env: KLESMOS_WALLET_PASSWORD, KLESMOS_NODE_PASSWORD (fund helper),
// VALIDATOR_ADDR, GENESIS (path passed to fund helper).
// Optional: KLESMOS_API (default http://127.0.0.1:8080),
// STRESS_PROOF (default ~/workspace/klesmos/live/stress-proof.json).
//
// Money note: every tx fee is 10000 smallest units and fees leave the
// accessible supply, so this needs a validator holding at least
// REQUIRED_VALIDATOR (printed at start). The preflight checks that first
// and spends nothing if the validator is short.
import { execFileSync } from 'node:child_process';
import { writeFileSync } from 'node:fs';
import { createWallet, unlockWallet, signTx } from '../web/src/wallet.js';

const API = process.env.KLESMOS_API || 'http://127.0.0.1:8080';
const PW = process.env.KLESMOS_WALLET_PASSWORD;
const VALIDATOR = process.env.VALIDATOR_ADDR;
if (!PW || !VALIDATOR || !process.env.KLESMOS_NODE_PASSWORD) {
  throw new Error('set KLESMOS_WALLET_PASSWORD, KLESMOS_NODE_PASSWORD and VALIDATOR_ADDR (see README)');
}
const PROOF_PATH = process.env.STRESS_PROOF
  || process.env.HOME + '/workspace/klesmos/live/stress-proof.json';

const FEE = 10000;
const DEPOSIT = 10000;
const FILL_BACKERS = 12;          // 12 x 10000 = 120000 of the cap
const RACE_BACKERS = 8;           // race for the remaining 30000: 3 win, 5 fail
const CAP = 150000;               // refund cap = raise cap (100% coverage)
const BOND = 170000;              // bond B; unused after full fill = 20000
const BACKER_FUND = 25000;        // deposit 10000 + back fee + claim fee, refund back
const CREATOR_FUND = 190000;      // register fee + bond + post fee, then deposits arrive
const N_BACKERS = FILL_BACKERS + RACE_BACKERS;
const ACCEPTED = FILL_BACKERS + (CAP - FILL_BACKERS * DEPOSIT) / DEPOSIT; // 15
const REQUIRED_VALIDATOR = (CREATOR_FUND + FEE) + N_BACKERS * (BACKER_FUND + FEE);

const sleep = ms => new Promise(r => setTimeout(r, ms));
const j = async (url, opt) => {
  const r = await fetch(url, opt); const t = await r.text();
  if (!r.ok) throw new Error(url + ' ' + r.status + ' ' + t);
  return JSON.parse(t);
};
const status = () => j(API + '/api/status');
const balance = async a => (await j(`${API}/api/account?address=${a}`)).amount ?? 0;
const bondState = async id => j(`${API}/api/bonds/${id}`);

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

const steps = [];
function record(step) { steps.push(step); console.log(JSON.stringify(step)); return step; }
function assertEq(got, want, label) {
  if (got !== want) throw new Error(`${label}: got ${got} want ${want}`);
  console.log('ok', label, got);
}

// Sign one tx per session (small delay so same-signer txs get distinct
// timestamps/hashes), then submit them all concurrently and wait for all.
async function sendConcurrent(jobs) {
  const st = await status();
  const signed = [];
  for (const job of jobs) {
    signed.push({ ...job, tx: await signTx(job.session, job.type, job.msg, st.height) });
    await sleep(3);
  }
  const hashes = await Promise.all(signed.map(s => submit(s.tx)));
  const results = await Promise.all(signed.map(async (s, i) => {
    const q = await waitState(hashes[i], s.session.address);
    return record({
      phase: s.phase, type: s.type, state: q.state, hash: hashes[i],
      height: q.height, signer: s.session.address, amount: s.msg.amount ?? null,
      error: q.error || null,
    });
  }));
  return results;
}
async function send(session, type, msg, phase, expect = 'confirmed') {
  const [r] = await sendConcurrent([{ session, type, msg, phase }]);
  if (r.state !== expect) throw new Error(`${phase} ${type} expected ${expect} got ${r.state} ${r.error || ''}`);
  return r;
}

const proof = {
  build: (await status()).version, api: API, validator: VALIDATOR,
  params: { fee: FEE, deposit: DEPOSIT, fillBackers: FILL_BACKERS, raceBackers: RACE_BACKERS, cap: CAP, bond: BOND },
  steps,
};
try {
  const st0 = await status();
  if (!st0.nodeUp || !st0.pluginUp) throw new Error('node/plugin not up: ' + JSON.stringify(st0));
  proof.statusStart = st0; proof.build = st0.version;
  const validatorBefore = await balance(VALIDATOR);
  proof.validatorBefore = validatorBefore;
  console.log('status', JSON.stringify(st0));
  console.log('validator balance', validatorBefore, 'required', REQUIRED_VALIDATOR);
  if (validatorBefore < REQUIRED_VALIDATOR) {
    throw new Error(`validator underfunded for stress: has ${validatorBefore}, needs ${REQUIRED_VALIDATOR}; nothing spent`);
  }

  const creatorW = await createWallet(PW);
  const backerWs = [];
  for (let i = 0; i < N_BACKERS; i++) backerWs.push(await createWallet(PW));
  const creator = await unlockWallet(creatorW.stored, PW);
  const backers = [];
  for (const w of backerWs) backers.push(await unlockWallet(w.stored, PW));
  proof.creator = creator.address;
  proof.backers = backers.map(b => b.address);
  console.log('creator', creator.address, 'backers', N_BACKERS);

  // Fund everyone from the local validator (fund helper, admin local only),
  // submitting in batches and waiting for each batch to land.
  const fundJobs = [
    { address: creator.address, amount: CREATOR_FUND, who: 'creator' },
    ...backers.map((b, i) => ({ address: b.address, amount: BACKER_FUND, who: 'backer' + i })),
  ];
  for (let i = 0; i < fundJobs.length; i += 7) {
    const batch = fundJobs.slice(i, i + 7).map(job => {
      const out = execFileSync(process.env.HOME + '/workspace/klesmos/live/fund',
        [job.address, String(job.amount)], { env: process.env }).toString();
      return { ...job, hash: JSON.parse(out) };
    });
    await Promise.all(batch.map(async job => {
      const q = await waitState(job.hash, VALIDATOR);
      record({ phase: 'fund', type: 'fund_send', who: job.who, state: q.state, hash: job.hash, height: q.height, to: job.address, amount: job.amount, error: q.error || null });
      if (q.state !== 'confirmed') throw new Error('fund failed for ' + job.who + ' ' + (q.error || ''));
    }));
  }
  assertEq(await balance(VALIDATOR), validatorBefore - REQUIRED_VALIDATOR, 'validator after funding');
  assertEq(await balance(creator.address), CREATOR_FUND, 'creator funded');
  for (const b of backers) assertEq(await balance(b.address), BACKER_FUND, 'backer funded ' + b.address.slice(0, 8));

  await send(creator, 'register_creator',
    { creatorAddress: creator.address, handle: 'stress-creator', profileHash: '' }, 'register');
  let st = await status();
  const bondsBefore = (await j(API + '/api/bonds')).bonds.length;
  await send(creator, 'post_bond', {
    creatorAddress: creator.address, amount: BOND, refundCap: CAP, raiseCap: CAP,
    termEndHeight: st.height + 120, heartbeatInterval: 16,
  }, 'post-bond');
  const bonds = (await j(API + '/api/bonds')).bonds;
  assertEq(bonds.length, bondsBefore + 1, 'bond count after post');
  const bond = bonds[bonds.length - 1];
  if (bond.creatorAddress !== creator.address) throw new Error('new bond creator mismatch');
  assertEq(bond.coveragePercent, 100, 'coverage percent');
  proof.bondId = bond.id;
  console.log('stress bond id', bond.id, 'deadline', bond.lastHeartbeatHeight + bond.heartbeatInterval);

  // Phase 1: 12 backers fill 120000 of the 150000 cap, submitted together.
  const fill = await sendConcurrent(backers.slice(0, FILL_BACKERS).map(b => ({
    session: b, type: 'back', phase: 'fill-back',
    msg: { backerAddress: b.address, bondId: bond.id, amount: DEPOSIT },
  })));
  assertEq(fill.filter(r => r.state === 'confirmed').length, FILL_BACKERS, 'fill backs confirmed');
  let cur = await bondState(bond.id);
  assertEq(cur.bond.totalDeposits, FILL_BACKERS * DEPOSIT, 'deposits after fill');
  assertEq(cur.deposits.length, FILL_BACKERS, 'deposit records after fill');

  // Phase 2: 8 backers race the remaining 30000 at the same moment.
  // Exactly 3 can land; the other 5 must be rejected whole, cap exact.
  const race = await sendConcurrent(backers.slice(FILL_BACKERS).map(b => ({
    session: b, type: 'back', phase: 'race-back',
    msg: { backerAddress: b.address, bondId: bond.id, amount: DEPOSIT },
  })));
  const raceWon = race.filter(r => r.state === 'confirmed');
  const raceLost = race.filter(r => r.state === 'failed');
  assertEq(raceWon.length, 3, 'race backs accepted');
  assertEq(raceLost.length, RACE_BACKERS - 3, 'race backs rejected');
  cur = await bondState(bond.id);
  assertEq(cur.bond.totalDeposits, CAP, 'total deposits equals exact cap');
  assertEq(cur.bond.totalCovered, CAP, 'total covered equals exact cap');
  assertEq(cur.deposits.length, ACCEPTED, 'accepted deposit records');
  for (const d of cur.deposits) {
    assertEq(d.amount, DEPOSIT, 'deposit amount ' + d.backerAddress.slice(0, 8));
    assertEq(d.coveredAmount, DEPOSIT, 'deposit covered ' + d.backerAddress.slice(0, 8));
  }
  const acceptedAddrs = new Set(cur.deposits.map(d => d.backerAddress));
  const accepted = backers.filter(b => acceptedAddrs.has(b.address));
  const rejected = backers.filter(b => !acceptedAddrs.has(b.address));
  assertEq(accepted.length, ACCEPTED, 'accepted backers');
  assertEq(rejected.length, N_BACKERS - ACCEPTED, 'rejected backers');
  proof.acceptedBackers = accepted.map(b => b.address);
  proof.rejectedBackers = rejected.map(b => b.address);

  // Cap is full: even 1 more unit must be rejected, and cost no fee.
  const loserBalBefore = await balance(rejected[0].address);
  await send(rejected[0], 'back',
    { backerAddress: rejected[0].address, bondId: bond.id, amount: 1 }, 'cap-full-back', 'failed');
  assertEq(await balance(rejected[0].address), loserBalBefore, 'failed back charged no fee');

  // Mid balances: creator kept every deposit immediately; accepted backers
  // paid deposit+fee; rejected backers are untouched.
  assertEq(await balance(creator.address),
    CREATOR_FUND - FEE - (BOND + FEE) + CAP, 'creator balance after fill');
  for (const b of accepted) assertEq(await balance(b.address), BACKER_FUND - DEPOSIT - FEE, 'accepted backer balance');
  for (const b of rejected) assertEq(await balance(b.address), BACKER_FUND, 'rejected backer balance');

  // Creator never checks in: wait past the deadline, then settle missed.
  for (;;) {
    const s = await status(); const c = (await bondState(bond.id)).bond;
    if (s.height > c.lastHeartbeatHeight + c.heartbeatInterval) break;
    await sleep(1000);
  }
  await send(creator, 'settle', { callerAddress: creator.address, bondId: bond.id }, 'settle');
  cur = await bondState(bond.id);
  if (!cur.bond.settled || !cur.bond.missed) throw new Error('bond not settled missed');

  // Concurrent duplicate claims: every accepted backer claims twice at the
  // same moment. Exactly one claim per backer may pay.
  const claimJobs = [];
  for (const b of accepted) {
    claimJobs.push({ session: b, type: 'claim_refund', phase: 'claim-a', msg: { backerAddress: b.address, bondId: bond.id } });
    claimJobs.push({ session: b, type: 'claim_refund', phase: 'claim-b', msg: { backerAddress: b.address, bondId: bond.id } });
  }
  const claims = await sendConcurrent(claimJobs);
  assertEq(claims.filter(r => r.state === 'confirmed').length, ACCEPTED, 'claims confirmed');
  assertEq(claims.filter(r => r.state === 'failed').length, ACCEPTED, 'duplicate claims rejected');
  for (const b of accepted) {
    const mine = claims.filter(r => r.signer === b.address);
    assertEq(mine.filter(r => r.state === 'confirmed').length, 1, 'exactly one paid claim ' + b.address.slice(0, 8));
  }
  cur = await bondState(bond.id);
  assertEq(cur.deposits.filter(d => d.claimed).length, ACCEPTED, 'deposits marked claimed');
  // Refund equals the claim fee here, so a paid claim nets 0 and the failed
  // duplicate is free: accepted balances are unchanged by claiming.
  for (const b of accepted) {
    assertEq(await balance(b.address), BACKER_FUND - DEPOSIT - FEE + DEPOSIT - FEE, 'accepted backer after claim');
  }
  for (const b of rejected) assertEq(await balance(b.address), BACKER_FUND, 'rejected backer after claims');

  // Creator claims the unused bond: B - cap, minus its own fee.
  const creatorBeforeBondBack = await balance(creator.address);
  await send(creator, 'claim_bond_back', { creatorAddress: creator.address, bondId: bond.id }, 'claim-bond-back');
  assertEq(await balance(creator.address), creatorBeforeBondBack + (BOND - CAP) - FEE, 'creator after bond back');
  cur = await bondState(bond.id);
  if (!cur.bond.bondReturned) throw new Error('bond not marked returned');
  proof.finalBond = cur;

  // Leave a second active bond (one real back) for the mid-term restart check.
  st = await status();
  await send(creator, 'post_bond', {
    creatorAddress: creator.address, amount: 50000, refundCap: 50000, raiseCap: 50000,
    termEndHeight: st.height + 1000, heartbeatInterval: 500,
  }, 'post-active-bond');
  const bonds2 = (await j(API + '/api/bonds')).bonds;
  const active = bonds2[bonds2.length - 1];
  proof.activeBondId = active.id;
  await send(rejected[0], 'back',
    { backerAddress: rejected[0].address, bondId: active.id, amount: DEPOSIT }, 'active-bond-back');
  proof.activeBond = await bondState(active.id);
  assertEq(proof.activeBond.bond.totalDeposits, DEPOSIT, 'active bond deposits');
  if (proof.activeBond.bond.settled) throw new Error('active bond already settled');

  proof.balances = {
    validator: await balance(VALIDATOR),
    creator: await balance(creator.address),
    acceptedBackerEach: BACKER_FUND - 2 * FEE,
    rejectedBackerEach: BACKER_FUND,
    activeBondBacker: await balance(rejected[0].address),
  };
  assertEq(proof.balances.validator, validatorBefore - REQUIRED_VALIDATOR, 'validator final');
  proof.counts = {
    backers: N_BACKERS, fillConfirmed: FILL_BACKERS,
    raceAccepted: raceWon.length, raceRejected: raceLost.length,
    accepted: ACCEPTED, claimsConfirmed: ACCEPTED, claimsRejected: ACCEPTED,
    steps: steps.length,
  };
  proof.statusEnd = await status();
  writeFileSync(PROOF_PATH, JSON.stringify(proof, null, 2));
  console.log('STRESS LIVE PASS bond', bond.id, 'activeBond', active.id,
    'accepted', ACCEPTED, 'raceWon', raceWon.length, 'raceLost', raceLost.length,
    'proof', PROOF_PATH);
} catch (e) {
  proof.error = String(e && e.message || e);
  try { writeFileSync(PROOF_PATH, JSON.stringify(proof, null, 2)); } catch {}
  console.error('STRESS LIVE FAIL', proof.error, 'partial proof', PROOF_PATH);
  process.exit(1);
}
