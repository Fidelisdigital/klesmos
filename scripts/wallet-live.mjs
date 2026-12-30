// Live proof: browser-wallet code path (web/src/wallet.js) signs real txs.
// Funding comes from local validator via chain/cmd/fund (admin local only);
// every Klesmos tx below is Ed25519-signed by the wallet module and submitted
// through the public API proxy, exactly as the browser does.
import { execFileSync } from 'node:child_process';
import { writeFileSync } from 'node:fs';
import { createWallet, unlockWallet, signTx } from '../web/src/wallet.js';

const API = 'http://127.0.0.1:8080';
const sleep = ms => new Promise(r => setTimeout(r, ms));
const j = async (url, opt) => { const r = await fetch(url, opt); const t = await r.text(); if (!r.ok) throw new Error(url + ' ' + r.status + ' ' + t); return JSON.parse(t); };
const status = () => j(API + '/api/status');
const balance = async a => (await j(`${API}/api/account?address=${a}`)).amount ?? 0;
async function waitConfirmed(hash) {
  for (let i = 0; i < 60; i++) { const q = await j(`${API}/api/tx/status?hash=${hash}`); if (q.state === 'confirmed') return q.height; await sleep(1000); }
  throw new Error('not confirmed ' + hash);
}
const steps = [];
async function send(session, type, msg) {
  const st = await status();
  const tx = await signTx(session, type, msg, st.height);
  const hash = await j(API + '/api/tx/submit', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(tx) });
  const height = await waitConfirmed(hash);
  const bal = await balance(session.address);
  steps.push({ type, hash, height, signer: session.address, signerBalanceAfter: bal });
  console.log(type, 'height', height, 'hash', hash, 'balance', bal);
  return hash;
}

const creator = await createWallet(process.env.KLESMOS_WALLET_PASSWORD || (()=>{throw new Error('set KLESMOS_WALLET_PASSWORD')})());
const backer = await createWallet(process.env.KLESMOS_WALLET_PASSWORD || (()=>{throw new Error('set KLESMOS_WALLET_PASSWORD')})());
console.log('creator wallet', creator.session.address, 'backer wallet', backer.session.address);
for (const [w, amt] of [[creator, 120000], [backer, 80000]]) {
  const out = execFileSync(process.env.HOME + '/workspace/klesmos/live/fund', [w.session.address, String(amt)],
    { env: { ...process.env, VALIDATOR_ADDR: w === creator ? '7b6deb1d69663d44f034c131ba2d2c3b6e3d52df' : '4dd1fc8f9596cb0ac5f30d1d29bcd0d3ccea6ac0' } }).toString();
  const hash = JSON.parse(out); const height = await waitConfirmed(hash);
  steps.push({ type: 'fund_send', hash, height, signer: 'validator', to: w.session.address, amount: amt });
  console.log('funded', w.session.address, amt, 'height', height, 'hash', hash, 'balance', await balance(w.session.address));
}
// unlock path proves encrypted storage roundtrip before signing
const c = await unlockWallet(creator.stored, process.env.KLESMOS_WALLET_PASSWORD);
const b = await unlockWallet(backer.stored, process.env.KLESMOS_WALLET_PASSWORD);
await send(c, 'register_creator', { creatorAddress: c.address, handle: 'browser-wallet-creator', profileHash: '' });
const st = await status();
const bondsBefore = (await j(API + '/api/bonds')).bonds.length;
await send(c, 'post_bond', { creatorAddress: c.address, amount: 60000, refundCap: 50000, termEndHeight: st.height + 30, heartbeatInterval: 5 });
const bonds = (await j(API + '/api/bonds')).bonds;
const bond = bonds[bonds.length - 1];
console.log('new bond id', bond.id, 'bondsBefore', bondsBefore);
await send(b, 'back', { backerAddress: b.address, bondId: bond.id, amount: 20000 });
await send(c, 'heartbeat', { creatorAddress: c.address, bondId: bond.id, proof: 'https://example.com/update-1' });
// wait past deadline (lastHeartbeat+5) then settle missed, refund, bond back
for (;;) { const s = await status(); const cur = (await j(`${API}/api/bonds/${bond.id}`)).bond;
  if (s.height > cur.lastHeartbeatHeight + cur.heartbeatInterval) break; await sleep(1000); }
await send(b, 'settle', { callerAddress: b.address, bondId: bond.id });
await send(b, 'claim_refund', { backerAddress: b.address, bondId: bond.id });
await send(c, 'claim_bond_back', { creatorAddress: c.address, bondId: bond.id });
const finalBond = await j(`${API}/api/bonds/${bond.id}`);
const proof = { creator: c.address, backer: b.address, bondId: bond.id, steps,
  finalBond, creatorBalance: await balance(c.address), backerBalance: await balance(b.address),
  status: await status() };
writeFileSync(process.env.HOME + '/workspace/klesmos/live/wallet-proof.json', JSON.stringify(proof, null, 2));
console.log('WALLET LIVE PASS bond', bond.id, 'creatorBal', proof.creatorBalance, 'backerBal', proof.backerBalance);
