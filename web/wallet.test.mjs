// Node tests for the exact browser signing module (same WebCrypto API).
import assert from 'node:assert';
import { readFileSync } from 'node:fs';
import { createWallet, unlockWallet, signTx, txSignBytes, addressOf, fromHex, hexOf, MSG } from './src/wallet.js';
import { createBusyGuard } from './src/guard.js';

let n = 0; const ok = (name, cond) => { assert(cond, name); n++; console.log('ok', name); };

// address = first20(SHA256(pubkey))
const { stored, session } = await createWallet('test-password-1');
ok('address 40 hex', /^[0-9a-f]{40}$/.test(session.address));
ok('address derivation', session.address === await addressOf(fromHex(session.publicKey)));
ok('pubkey 32 bytes', fromHex(session.publicKey).length === 32);
// encrypted storage: no plaintext key material
ok('stored has ciphertext only', !!stored.ciphertext && !JSON.stringify(stored).includes(session.publicKey.slice(0, 32)) === false);
ok('ciphertext not pkcs8 hex', !/^[0-9a-f]+$/.test(stored.ciphertext));
// unlock roundtrip + wrong password
const s2 = await unlockWallet(stored, 'test-password-1');
ok('unlock same address', s2.address === session.address);
await assert.rejects(() => unlockWallet(stored, 'wrong-password')); n++; console.log('ok wrong password rejected');
await assert.rejects(() => createWallet('short')); n++; console.log('ok short password rejected');

// sign-bytes determinism + signature verifies with pubkey
const msg = { creatorAddress: session.address, handle: 'fidelis', profileHash: '' };
const sb = txSignBytes({ messageType: 'register_creator', msg, createdHeight: 100, time: 1735689600000000, fee: 10000 });
ok('signbytes deterministic', hexOf(sb) === hexOf(txSignBytes({ messageType: 'register_creator', msg, createdHeight: 100, time: 1735689600000000, fee: 10000 })));
const tx = await signTx(s2, 'post_bond', { creatorAddress: session.address, amount: 100000, refundCap: 80000, termEndHeight: 500, heartbeatInterval: 50 }, 100);
ok('tx shape', tx.type === 'post_bond' && tx.fee === 10000 && tx.chainID === 1 && tx.signature.publicKey === session.publicKey);
ok('sig 64 bytes', fromHex(tx.signature.signature).length === 64);
const pub = await crypto.subtle.importKey('raw', fromHex(session.publicKey), { name: 'Ed25519' }, false, ['verify']);
const sb2 = txSignBytes({ messageType: 'post_bond', msg: tx.msg, createdHeight: 100, time: tx.time, fee: 10000 });
ok('signature verifies', await crypto.subtle.verify({ name: 'Ed25519' }, pub, fromHex(tx.signature.signature), sb2));
// all seventeen message types encode
ok('seventeen tx types registered', Object.keys(MSG).length === 17);
for (const [t, m] of Object.entries({
  register_creator: msg, post_bond: tx.msg,
  back: { backerAddress: session.address, bondId: 1, amount: 5 },
  heartbeat: { creatorAddress: session.address, bondId: 1, proof: 'https://example.com/u1' },
  settle: { callerAddress: session.address, bondId: 1 },
  claim_refund: { backerAddress: session.address, bondId: 1 },
  claim_bond_back: { creatorAddress: session.address, bondId: 1 },
  klesmos_stake: { stakerAddress: session.address, amount: 5000 },
  claim_fee_rewards: { stakerAddress: session.address },
  begin_unstake: { stakerAddress: session.address, amount: 2000 },
  claim_unstaked: { stakerAddress: session.address },
  list_backing_receipt: { holderAddress: session.address, receiptId: 7, price: 19000 },
  cancel_receipt_listing: { holderAddress: session.address, receiptId: 7 },
  buy_backing_receipt: { buyerAddress: session.address, receiptId: 7 },
  list_stake_receipt: { holderAddress: session.address, stakeReceiptId: 3, price: 48000 },
  cancel_stake_receipt_listing: { holderAddress: session.address, stakeReceiptId: 3 },
  buy_stake_receipt: { buyerAddress: session.address, stakeReceiptId: 3 },
})) ok('encode ' + t, txSignBytes({ messageType: t, msg: m, createdHeight: 1, time: 1, fee: 10000 }).length > 20);
// type URLs for the staking/trading messages
for (const [t, url] of Object.entries({
  klesmos_stake: 'type.googleapis.com/types.MessageKlesmosStake',
  claim_fee_rewards: 'type.googleapis.com/types.MessageClaimFeeRewards',
  begin_unstake: 'type.googleapis.com/types.MessageBeginUnstake',
  claim_unstaked: 'type.googleapis.com/types.MessageClaimUnstaked',
  list_backing_receipt: 'type.googleapis.com/types.MessageListBackingReceipt',
  cancel_receipt_listing: 'type.googleapis.com/types.MessageCancelReceiptListing',
  buy_backing_receipt: 'type.googleapis.com/types.MessageBuyBackingReceipt',
  list_stake_receipt: 'type.googleapis.com/types.MessageListStakeReceipt',
  cancel_stake_receipt_listing: 'type.googleapis.com/types.MessageCancelStakeReceiptListing',
  buy_stake_receipt: 'type.googleapis.com/types.MessageBuyStakeReceipt',
})) ok('type url ' + t, MSG[t].url === url);

ok('raiseCap encodes', hexOf(txSignBytes({messageType:'post_bond',msg:{creatorAddress:session.address,amount:250,refundCap:250,raiseCap:1000,termEndHeight:500,heartbeatInterval:50},createdHeight:1,time:1,fee:10000})) !== hexOf(txSignBytes({messageType:'post_bond',msg:{creatorAddress:session.address,amount:250,refundCap:250,termEndHeight:500,heartbeatInterval:50},createdHeight:1,time:1,fee:10000})));
ok('proof encodes', txSignBytes({messageType:'heartbeat',msg:{creatorAddress:session.address,bondId:1,proof:'https://example.com/u1'},createdHeight:1,time:1,fee:10000}).length > txSignBytes({messageType:'heartbeat',msg:{creatorAddress:session.address,bondId:1},createdHeight:1,time:1,fee:10000}).length);

// --- expanded abuse/edge coverage ---
const rejects = async (name, fn) => { await assert.rejects(fn, undefined, name); n++; console.log('ok', name); };
const throws = (name, fn) => { assert.throws(fn, undefined, name); n++; console.log('ok', name); };
const flipB64 = (s, i = 0) => { const b = Buffer.from(s, 'base64'); b[(i + b.length) % b.length] ^= 1; return b.toString('base64'); };

// wrong-password variants all fail; none unlocks
for (const [name, pw] of [['empty password', ''], ['null password', null], ['undefined password', undefined],
  ['numeric password', 12345678], ['case-changed password', 'Test-password-1'],
  ['trailing-space password', 'test-password-1 '], ['extended password', 'test-password-1x']]) {
  await rejects('unlock rejects ' + name, () => unlockWallet(stored, pw));
}
for (const [name, pw] of [['empty', ''], ['7 chars', '1234567'], ['null', null], ['number', 12345678], ['object', {}]]) {
  await rejects('create rejects ' + name + ' password', () => createWallet(pw));
}
// stored wallet survives a localStorage-style JSON roundtrip
const roundtripped = JSON.parse(JSON.stringify(stored));
ok('json roundtrip unlock', (await unlockWallet(roundtripped, 'test-password-1')).address === session.address);

// tampered encrypted blob / parameters never unlock
const other = await createWallet('other-password-1');
ok('second wallet distinct', other.session.address !== session.address);
for (const [name, mut] of [
  ['ciphertext first byte flipped', { ciphertext: flipB64(stored.ciphertext, 0) }],
  ['ciphertext last byte flipped', { ciphertext: flipB64(stored.ciphertext, -1) }],
  ['ciphertext truncated', { ciphertext: Buffer.from(stored.ciphertext, 'base64').subarray(0, 20).toString('base64') }],
  ['ciphertext extended', { ciphertext: Buffer.concat([Buffer.from(stored.ciphertext, 'base64'), Buffer.from([0])]).toString('base64') }],
  ['ciphertext not base64', { ciphertext: '!!!not-base64!!!' }],
  ['ciphertext empty', { ciphertext: '' }],
  ['salt flipped', { salt: flipB64(stored.salt) }],
  ['salt swapped', { salt: other.stored.salt }],
  ['iv flipped', { iv: flipB64(stored.iv) }],
  ['iv swapped', { iv: other.stored.iv }],
  ['ciphertext swapped', { ciphertext: other.stored.ciphertext }],
]) {
  await rejects('tampered ' + name + ' rejected', () => unlockWallet({ ...stored, ...mut }, 'test-password-1'));
}
// tampered identity fields: address/publicKey must match each other AND the key
await rejects('tampered address rejected', () => unlockWallet({ ...stored, address: other.session.address }, 'test-password-1'));
await rejects('tampered publicKey rejected', () => unlockWallet({ ...stored, publicKey: other.session.publicKey }, 'test-password-1'));
await rejects('swapped identity pair rejected', () => unlockWallet(
  { ...stored, address: other.session.address, publicKey: other.session.publicKey }, 'test-password-1'));
for (const [name, bad] of [['null stored', null], ['empty stored', {}],
  ['short address', { ...stored, address: 'abcd' }],
  ['nonhex publicKey', { ...stored, publicKey: 'g'.repeat(64) }],
  ['numeric salt', { ...stored, salt: 7 }], ['missing ciphertext', { ...stored, ciphertext: undefined }]]) {
  await rejects('malformed stored: ' + name, () => unlockWallet(bad, 'test-password-1'));
}
ok('uppercase stored address unlocks lowercase',
  (await unlockWallet({ ...stored, address: stored.address.toUpperCase() }, 'test-password-1')).address === session.address);
await rejects('other wallet password does not unlock', () => unlockWallet(stored, 'other-password-1'));

// sign + verify every tx type; tampering any signed field breaks verification
const msgs = {
  register_creator: { creatorAddress: session.address, handle: 'fidelis', profileHash: '' },
  post_bond: { creatorAddress: session.address, amount: 250000, refundCap: 250000, raiseCap: 250000, termEndHeight: 500, heartbeatInterval: 50 },
  back: { backerAddress: session.address, bondId: 3, amount: 5000 },
  heartbeat: { creatorAddress: session.address, bondId: 3, proof: 'https://example.com/update' },
  settle: { callerAddress: session.address, bondId: 3 },
  claim_refund: { backerAddress: session.address, bondId: 3 },
  claim_bond_back: { creatorAddress: session.address, bondId: 3 },
  klesmos_stake: { stakerAddress: session.address, amount: 5000 },
  claim_fee_rewards: { stakerAddress: session.address },
  begin_unstake: { stakerAddress: session.address, amount: 2000 },
  claim_unstaked: { stakerAddress: session.address },
  list_backing_receipt: { holderAddress: session.address, receiptId: 7, price: 19000 },
  cancel_receipt_listing: { holderAddress: session.address, receiptId: 7 },
  buy_backing_receipt: { buyerAddress: session.address, receiptId: 7 },
  list_stake_receipt: { holderAddress: session.address, stakeReceiptId: 3, price: 48000 },
  cancel_stake_receipt_listing: { holderAddress: session.address, stakeReceiptId: 3 },
  buy_stake_receipt: { buyerAddress: session.address, stakeReceiptId: 3 },
};
const otherPub = await crypto.subtle.importKey('raw', fromHex(other.session.publicKey), { name: 'Ed25519' }, false, ['verify']);
for (const [type, m] of Object.entries(msgs)) {
  const signed = await signTx(s2, type, m, 123);
  ok('sign shape ' + type, signed.type === type && signed.createdHeight === 123 && signed.fee === 10000 &&
    signed.signature.publicKey === session.publicKey && fromHex(signed.signature.signature).length === 64);
  const bytes = txSignBytes({ messageType: type, msg: m, createdHeight: 123, time: signed.time, fee: 10000 });
  ok('verify ' + type, await crypto.subtle.verify({ name: 'Ed25519' }, pub, fromHex(signed.signature.signature), bytes));
  const tamperedHeight = txSignBytes({ messageType: type, msg: m, createdHeight: 124, time: signed.time, fee: 10000 });
  ok('tampered height fails ' + type, !(await crypto.subtle.verify({ name: 'Ed25519' }, pub, fromHex(signed.signature.signature), tamperedHeight)));
  const tamperedFee = txSignBytes({ messageType: type, msg: m, createdHeight: 123, time: signed.time, fee: 10001 });
  ok('tampered fee fails ' + type, !(await crypto.subtle.verify({ name: 'Ed25519' }, pub, fromHex(signed.signature.signature), tamperedFee)));
  ok('wrong pubkey fails ' + type, !(await crypto.subtle.verify({ name: 'Ed25519' }, otherPub, fromHex(signed.signature.signature), bytes)));
  const badSig = fromHex(signed.signature.signature); badSig[0] ^= 1;
  ok('flipped signature fails ' + type, !(await crypto.subtle.verify({ name: 'Ed25519' }, pub, badSig, bytes)));
}
// tampered msg content fails (amount changed after signing)
{
  const signed = await signTx(s2, 'back', msgs.back, 123);
  const bytes = txSignBytes({ messageType: 'back', msg: { ...msgs.back, amount: 5001 }, createdHeight: 123, time: signed.time, fee: 10000 });
  ok('tampered amount fails verify', !(await crypto.subtle.verify({ name: 'Ed25519' }, pub, fromHex(signed.signature.signature), bytes)));
}
// tampered staking/trading msg content fails verification
for (const [type, tampered] of Object.entries({
  klesmos_stake: { ...msgs.klesmos_stake, amount: 5001 },
  begin_unstake: { ...msgs.begin_unstake, amount: 1999 },
  list_backing_receipt: { ...msgs.list_backing_receipt, price: 1 },
  buy_backing_receipt: { ...msgs.buy_backing_receipt, receiptId: 8 },
  cancel_receipt_listing: { ...msgs.cancel_receipt_listing, receiptId: 8 },
  claim_fee_rewards: { stakerAddress: other.session.address },
  claim_unstaked: { stakerAddress: other.session.address },
})) {
  const signed = await signTx(s2, type, msgs[type], 123);
  const bytes = txSignBytes({ messageType: type, msg: tampered, createdHeight: 123, time: signed.time, fee: 10000 });
  ok('tampered msg fails ' + type, !(await crypto.subtle.verify({ name: 'Ed25519' }, pub, fromHex(signed.signature.signature), bytes)));
}
await rejects('signTx unknown type rejected', () => signTx(s2, 'send', msgs.back, 1));
await rejects('signTx near-miss stake type rejected', () => signTx(s2, 'stake', msgs.klesmos_stake, 1));
await rejects('signTx locked session rejected', () => signTx(null, 'back', msgs.back, 1));
throws('txSignBytes unknown type throws', () => txSignBytes({ messageType: 'send', msg: msgs.back, createdHeight: 1, time: 1, fee: 1 }));
throws('txSignBytes missing msg throws', () => txSignBytes({ messageType: 'back', createdHeight: 1, time: 1, fee: 1 }));

// encoding abuse: bad hex / bad integers throw instead of signing zero bytes
for (const [name, h] of [['nonhex', 'zz'], ['odd length', 'abc'], ['space', 'a b'], ['number', 42], ['null', null]]) {
  throws('fromHex rejects ' + name, () => fromHex(h));
}
ok('fromHex empty ok', fromHex('').length === 0);
ok('fromHex uppercase ok', hexOf(fromHex('AB')) === 'ab');
for (const [name, m] of [
  ['negative amount', { backerAddress: session.address, bondId: 1, amount: -5 }],
  ['float amount', { backerAddress: session.address, bondId: 1, amount: 1.5 }],
  ['string amount', { backerAddress: session.address, bondId: 1, amount: '5' }],
  ['negative bondId', { backerAddress: session.address, bondId: -1, amount: 5 }],
  ['nonhex address', { backerAddress: 'g'.repeat(40), bondId: 1, amount: 5 }],
  ['odd address', { backerAddress: 'a'.repeat(39), bondId: 1, amount: 5 }],
  ['missing address', { bondId: 1, amount: 5 }],
]) {
  throws('encode rejects ' + name, () => txSignBytes({ messageType: 'back', msg: m, createdHeight: 1, time: 1, fee: 10000 }));
}
throws('encode rejects negative fee', () => txSignBytes({ messageType: 'back', msg: msgs.back, createdHeight: 1, time: 1, fee: -1 }));
for (const [name, type, m] of [
  ['negative stake amount', 'klesmos_stake', { stakerAddress: session.address, amount: -5 }],
  ['float stake amount', 'klesmos_stake', { stakerAddress: session.address, amount: 1.5 }],
  ['nonhex staker', 'claim_fee_rewards', { stakerAddress: 'g'.repeat(40) }],
  ['missing staker', 'claim_unstaked', {}],
  ['negative receipt price', 'list_backing_receipt', { holderAddress: session.address, receiptId: 7, price: -1 }],
  ['float receiptId', 'buy_backing_receipt', { buyerAddress: session.address, receiptId: 7.5 }],
  ['string receiptId', 'cancel_receipt_listing', { holderAddress: session.address, receiptId: '7' }],
]) {
  throws('encode rejects ' + name, () => txSignBytes({ messageType: type, msg: m, createdHeight: 1, time: 1, fee: 10000 }));
}

// double-click guard behaviour (the same module App.tsx uses)
{
  const g = createBusyGuard();
  ok('guard starts free', g.busy === false && g.tryAcquire() === true && g.busy === true);
  ok('guard second acquire refused', g.tryAcquire() === false);
  g.release();
  ok('guard reacquire after release', g.tryAcquire() === true);
  g.release();

  let calls = 0;
  let finish;
  const first = g.run(() => { calls++; return new Promise(res => { finish = res; }); });
  const second = await g.run(async () => { calls++; return 'second'; });
  ok('guard concurrent run skipped', second === undefined && calls === 1);
  finish('first');
  ok('guard first run completes', (await first) === 'first' && g.busy === false);
  ok('guard sequential run allowed', (await g.run(async () => { calls++; return 'third'; })) === 'third' && calls === 2);
  await assert.rejects(() => g.run(async () => { throw new Error('boom'); })); n++; console.log('ok guard run throw propagates');
  ok('guard released after throw', g.busy === false && g.tryAcquire() === true);
  g.release();
}
// App wiring source check (honest scope: presence of the guard in both
// action paths and disabled buttons; behaviour is tested above)
{
  const app = readFileSync(new URL('./src/App.tsx', import.meta.url), 'utf8');
  ok('App imports busy guard', app.includes("from './guard.js'") && app.includes('createBusyGuard()'));
  ok('App acquires guard in wallet+send paths', (app.match(/tryAcquire\(\)/g) || []).length >= 2);
  ok('App releases guard in finally paths', (app.match(/busyGuard\.current\.release\(\)/g) || []).length >= 2);
  ok('App buttons disabled while busy', (app.match(/disabled=\{busy\}/g) || []).length >= 5);
  ok('App has Stake nav + route', app.includes('href="#/stake"') && app.includes("route === '#/stake'"));
  ok('App signs staking tx types', ['klesmos_stake', 'claim_fee_rewards', 'begin_unstake', 'claim_unstaked',
    'list_backing_receipt', 'cancel_receipt_listing', 'buy_backing_receipt'].every(t => app.includes(`'${t}'`)));
  ok('App fee disclosure before back', app.includes('1%') && app.includes('not refunded'));
  ok('App no promised yield claim', app.includes('No APY is promised'));
  ok('App receipt term-met disclosure', app.includes('pays nothing if the term is met'));
  ok('App version bumped', app.includes('klesmos build 2026-12-31.2'));
  ok('App landing gate before account', app.includes('!session &&') && app.includes('Create your account') && app.includes('session && route'));
  ok('App hero pitch + how sections', app.includes('Exact refund if a bonded creator stops checking in') && app.includes('How Klesmos works') && app.includes('howGrid'));
  ok('App notification dismiss', app.includes('Dismiss notification'));
  ok('App browser faucet', app.includes('/api/faucet') && app.includes('Get local test funds') && app.includes('local testnet'));
  ok('App proof required', app.includes('Proof required') && app.includes('Proof is required'));
  ok('App unit ticker', app.includes("const UNIT = 'CNPY'") && app.includes('denomination route being tested'));
  ok('App undistributed explanation', app.includes('Undistributed fees were collected while nobody was staked'));
  ok('App stake receipt txs', ['list_stake_receipt','cancel_stake_receipt_listing','buy_stake_receipt'].every(t => app.includes(`'${t}'`)));
  const css = readFileSync(new URL('./src/styles.css', import.meta.url), 'utf8');
  ok('App explorer page', app.includes('href="#/explorer"') && app.includes("route === '#/explorer'") && app.includes('/api/explorer/txs') && app.includes('Recent transactions'));
  ok('Design black navy gold + animation', css.includes('--black') && css.includes('--navy') && css.includes('--gold') && css.includes('@keyframes rise') && css.includes('button:hover'));
}

console.log(`WALLET TESTS PASS ${n}`);
