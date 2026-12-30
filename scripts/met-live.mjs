// Live met-term proof: wallet-signed bond, backer pays creator, creator
// heartbeats to term end, settle met, backer refund claim rejected,
// creator claims full bond back. Env: KLESMOS_WALLET_PASSWORD,
// KLESMOS_NODE_PASSWORD (fund helper), VALIDATOR_ADDR, GENESIS.
// Optional MET_PROOF path. Local chain only.
import { execFileSync } from 'node:child_process';
import { writeFileSync } from 'node:fs';
import { createWallet, unlockWallet, signTx } from '../web/src/wallet.js';
const API = process.env.KLESMOS_API || 'http://127.0.0.1:8080';
const PW = process.env.KLESMOS_WALLET_PASSWORD;
if (!PW || !process.env.VALIDATOR_ADDR) throw new Error('set KLESMOS_WALLET_PASSWORD and VALIDATOR_ADDR');
const sleep = ms => new Promise(r => setTimeout(r, ms));
const j = async (url, opt) => { const r = await fetch(url, opt); const t = await r.text(); if (!r.ok) throw new Error(url + ' ' + r.status + ' ' + t); return JSON.parse(t); };
const status = () => j(API + '/api/status');
const balance = async a => (await j(`${API}/api/account?address=${a}`)).amount ?? 0;
async function waitState(hash, sender) {
  for (let i = 0; i < 90; i++) {
    const q = await j(`${API}/api/tx/status?hash=${hash}&sender=${sender}`);
    if (q.state !== 'pending') return q;
    await sleep(700);
  }
  throw new Error('still pending ' + hash);
}
const steps = [];
async function send(session, type, msg, expect = 'confirmed') {
  const st = await status();
  const tx = await signTx(session, type, msg, st.height);
  const hash = await j(API + '/api/tx/submit', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(tx) });
  const q = await waitState(hash, session.address);
  const bal = await balance(session.address);
  steps.push({ type, expect, state: q.state, hash, height: q.height, signer: session.address, signerBalanceAfter: bal, error: q.error || null });
  console.log(type, q.state, 'height', q.height, 'hash', hash, 'balance', bal, q.error || '');
  if (q.state !== expect) throw new Error(`${type} expected ${expect} got ${q.state} ${q.error || ''}`);
  return q;
}
const creatorW = await createWallet(PW);
const backerW = await createWallet(PW);
for (const [w, amt] of [[creatorW, 140000], [backerW, 50000]]) {
  const out = execFileSync(process.env.HOME + '/workspace/klesmos/live/fund', [w.session.address, String(amt)],
    { env: process.env }).toString();
  const hash = JSON.parse(out); const q = await waitState(hash, process.env.VALIDATOR_ADDR);
  if (q.state !== 'confirmed') throw new Error('fund failed ' + (q.error || ''));
  steps.push({ type: 'fund_send', state: q.state, hash, height: q.height, to: w.session.address, amount: amt });
  console.log('funded', w.session.address, amt, q.state, q.height, hash);
}
const c = await unlockWallet(creatorW.stored, PW);
const b = await unlockWallet(backerW.stored, PW);
await send(c, 'register_creator', { creatorAddress: c.address, handle: 'met-creator', profileHash: '' });
let st = await status();
const termEnd = st.height + 36;
await send(c, 'post_bond', { creatorAddress: c.address, amount: 60000, refundCap: 50000, raiseCap: 50000, termEndHeight: termEnd, heartbeatInterval: 12 });
const bonds = (await j(API + '/api/bonds')).bonds;
const bond = bonds[bonds.length - 1];
if (bond.coveragePercent !== 100) throw new Error('coverage not 100');
await send(b, 'back', { backerAddress: b.address, bondId: bond.id, amount: 20000 });
// heartbeat until deadline reaches/passes term end
for (;;) {
  const cur = (await j(`${API}/api/bonds/${bond.id}`)).bond;
  const deadline = cur.lastHeartbeatHeight + cur.heartbeatInterval;
  st = await status();
  console.log('height', st.height, 'deadline', deadline, 'termEnd', cur.termEndHeight);
  if (deadline >= cur.termEndHeight) break;
  if (st.height < deadline - 2) { await sleep(700); continue; }
  await send(c, 'heartbeat', { creatorAddress: c.address, bondId: bond.id, proof: 'https://example.com/met-update' });
}
// wait past term end, settle met
for (;;) { st = await status(); if (st.height > termEnd) break; await sleep(700); }
await send(b, 'settle', { callerAddress: b.address, bondId: bond.id });
const settled = (await j(`${API}/api/bonds/${bond.id}`)).bond;
if (!settled.settled || settled.missed) throw new Error('bond not settled met ' + JSON.stringify(settled));
// backer gets no refund when term met
const bBefore = await balance(b.address);
await send(b, 'claim_refund', { backerAddress: b.address, bondId: bond.id }, 'failed');
if (await balance(b.address) !== bBefore) throw new Error('failed refund claim changed backer balance');
const cBefore = await balance(c.address);
await send(c, 'claim_bond_back', { creatorAddress: c.address, bondId: bond.id });
const cAfter = await balance(c.address);
if (cAfter - cBefore !== 60000 - 10000) throw new Error(`full bond back net ${cAfter - cBefore} want 50000`);
const proof = { build: (await status()).version, creator: c.address, backer: b.address, bondId: bond.id,
  termEndHeight: termEnd, steps, creatorBalance: cAfter, backerBalance: await balance(b.address), status: await status() };
writeFileSync(process.env.MET_PROOF || process.env.HOME + '/workspace/klesmos/live/met-proof.json', JSON.stringify(proof, null, 2));
console.log('MET LIVE PASS bond', bond.id, 'creatorBal', cAfter, 'backerBal', proof.backerBalance);
