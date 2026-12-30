// Full-coverage live proof (build 2026-12-30.1): wallet-signed lifecycle +
// negative signing cases. Env: KLESMOS_WALLET_PASSWORD, KLESMOS_NODE_PASSWORD
// (fund helper), VALIDATOR_ADDR. Local chain only.
import { execFileSync } from 'node:child_process';
import { writeFileSync } from 'node:fs';
import { createWallet, unlockWallet, signTx } from '../web/src/wallet.js';
const API = 'http://127.0.0.1:8080';
const PW = process.env.KLESMOS_WALLET_PASSWORD;
if (!PW || !process.env.VALIDATOR_ADDR) throw new Error('set KLESMOS_WALLET_PASSWORD and VALIDATOR_ADDR (see README)');
const sleep = ms => new Promise(r => setTimeout(r, ms));
const j = async (url, opt) => { const r = await fetch(url, opt); const t = await r.text(); if (!r.ok) throw new Error(url + ' ' + r.status + ' ' + t); return JSON.parse(t); };
const status = () => j(API + '/api/status');
const balance = async a => (await j(`${API}/api/account?address=${a}`)).amount ?? 0;
async function waitState(hash, sender) {
  for (let i = 0; i < 60; i++) {
    const q = await j(`${API}/api/tx/status?hash=${hash}&sender=${sender}`);
    if (q.state !== 'pending') return q;
    await sleep(1000);
  }
  throw new Error('still pending ' + hash);
}
const steps = [];
async function submit(tx) {
  return j(API + '/api/tx/submit', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(tx) });
}
async function send(session, type, msg, expect = 'confirmed') {
  const st = await status();
  const tx = await signTx(session, type, msg, st.height);
  const hash = await submit(tx);
  const q = await waitState(hash, session.address);
  const bal = await balance(session.address);
  steps.push({ type, expect, state: q.state, hash, height: q.height, signer: session.address, signerBalanceAfter: bal, error: q.error || null });
  console.log(type, q.state, 'height', q.height, 'hash', hash, 'balance', bal, q.error || '');
  if (q.state !== expect) throw new Error(`${type} expected ${expect} got ${q.state} ${q.error || ''}`);
  return { tx, hash };
}
const creator = await createWallet(PW);
const backer = await createWallet(PW);
for (const [w, amt] of [[creator, 200000], [backer, 100000]]) {
  const out = execFileSync(process.env.HOME + '/workspace/klesmos/live/fund', [w.session.address, String(amt)],
    { env: { ...process.env, GENESIS: process.env.GENESIS || process.env.HOME + '/workspace/klesmos/live/data2/genesis.json' } }).toString();
  const hash = JSON.parse(out); const q = await waitState(hash, process.env.VALIDATOR_ADDR);
  steps.push({ type: 'fund_send', state: q.state, hash, height: q.height, to: w.session.address, amount: amt });
  console.log('funded', w.session.address, amt, q.state, q.height, hash);
}
const c = await unlockWallet(creator.stored, PW);
const b = await unlockWallet(backer.stored, PW);
await send(c, 'register_creator', { creatorAddress: c.address, handle: 'full-coverage-creator', profileHash: '' });
let st = await status();
await send(c, 'post_bond', { creatorAddress: c.address, amount: 60000, refundCap: 50000, raiseCap: 50000, termEndHeight: st.height + 60, heartbeatInterval: 6 });
const bonds = (await j(API + '/api/bonds')).bonds;
const bond = bonds[bonds.length - 1];
console.log('bond', bond.id, 'coverage', bond.coveragePercent);
if (bond.coveragePercent !== 100) throw new Error('coverage not 100');
// partial coverage must now be rejected on chain
st = await status();
await send(c, 'post_bond', { creatorAddress: c.address, amount: 25000, refundCap: 25000, raiseCap: 100000, termEndHeight: st.height + 60, heartbeatInterval: 6 }, 'failed');
const backRes = await send(b, 'back', { backerAddress: b.address, bondId: bond.id, amount: 20000 });
// resubmit identical signed tx: must not double-charge / double-record
const hash2 = await submit(backRes.tx);
const q2 = await waitState(hash2, b.address);
steps.push({ type: 'resubmit_same_signed_tx', state: q2.state, hash: hash2, height: q2.height, error: q2.error || null });
console.log('resubmit same signed tx ->', q2.state, hash2, q2.error || '');
const depAfter = (await j(`${API}/api/bonds/${bond.id}`)).deposits;
if (depAfter.length !== 1 || depAfter[0].amount !== 20000) throw new Error('resubmit double-recorded deposit ' + JSON.stringify(depAfter));
// wrong key: backer signs a heartbeat naming the creator
await send(b, 'heartbeat', { creatorAddress: c.address, bondId: bond.id, proof: 'https://example.com/u' }, 'failed');
// javascript: proof rejected
await send(c, 'heartbeat', { creatorAddress: c.address, bondId: bond.id, proof: 'javascript:alert(1)' }, 'failed');
await send(c, 'heartbeat', { creatorAddress: c.address, bondId: bond.id, proof: 'https://example.com/update-1' });
// wait past deadline, settle missed, exact refund, unused bond back
for (;;) { const s = await status(); const cur = (await j(`${API}/api/bonds/${bond.id}`)).bond;
  if (s.height > cur.lastHeartbeatHeight + cur.heartbeatInterval) break; await sleep(1000); }
await send(b, 'settle', { callerAddress: b.address, bondId: bond.id });
const bBefore = await balance(b.address);
await send(b, 'claim_refund', { backerAddress: b.address, bondId: bond.id });
const bAfter = await balance(b.address);
if (bAfter - bBefore !== 20000 - 10000) throw new Error(`refund net ${bAfter - bBefore} want 10000`);
await send(b, 'claim_refund', { backerAddress: b.address, bondId: bond.id }, 'failed'); // double claim
const cBefore = await balance(c.address);
await send(c, 'claim_bond_back', { creatorAddress: c.address, bondId: bond.id });
const cAfter = await balance(c.address);
if (cAfter - cBefore !== 40000 - 10000) throw new Error(`bond back net ${cAfter - cBefore} want 30000`);
const proof = { build: (await status()).version, creator: c.address, backer: b.address, bondId: bond.id,
  coveragePercent: bond.coveragePercent, steps, creatorBalance: cAfter, backerBalance: bAfter, status: await status() };
writeFileSync(process.env.FULL_PROOF || process.env.HOME + '/workspace/klesmos/live/full-proof.json', JSON.stringify(proof, null, 2));
console.log('FULL LIVE PASS bond', bond.id, 'creatorBal', cAfter, 'backerBal', bAfter);
