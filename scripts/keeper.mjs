// Klesmos keeper: alerts only by default (dry-run). Optionally submits settle
// for missed bonds ONLY if a funded keeper wallet file + password are explicitly
// configured locally. It never heartbeats for a creator.
import { readFileSync } from 'node:fs';
import { unlockWallet, signTx } from '../web/src/wallet.js';
const API = process.env.KLESMOS_API || 'http://127.0.0.1:8080';
const j = async (u, o) => { const r = await fetch(u, o); const t = await r.text(); if (!r.ok) throw new Error(u+' '+r.status+' '+t); return JSON.parse(t); };
const { height, alerts } = await j(`${API}/api/alerts?window=${process.env.ALERT_WINDOW || 20}`);
console.log('height', height, 'alerts', JSON.stringify(alerts));
const due = alerts.filter(a => a.kind === 'missed-settle-due');
if (!process.env.KLESMOS_KEEPER_WALLET_FILE || !process.env.KLESMOS_KEEPER_PASSWORD) {
  console.log(`dry-run: ${due.length} settle(s) due, none submitted (no keeper wallet configured)`);
  process.exit(0);
}
const stored = JSON.parse(readFileSync(process.env.KLESMOS_KEEPER_WALLET_FILE, 'utf8'));
const session = await unlockWallet(stored, process.env.KLESMOS_KEEPER_PASSWORD);
for (const a of due) {
  const st = await j(API + '/api/status');
  const tx = await signTx(session, 'settle', { callerAddress: session.address, bondId: a.bondId }, st.height);
  const hash = await j(API + '/api/tx/submit', { method: 'POST', headers: {'Content-Type':'application/json'}, body: JSON.stringify(tx) });
  console.log('settle submitted bond', a.bondId, 'tx', hash);
}
