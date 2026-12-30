// Klesmos embedded browser wallet — Ed25519 via WebCrypto.
// Verified against Canopy upstream (lib/crypto/key.go): a 32-byte public key
// is Ed25519; address = first 20 bytes of SHA256(publicKey)
// (lib/crypto Address()); sign bytes = protobuf Transaction with signature
// omitted (lib/tx.go GetSignBytes). Private key never leaves the browser:
// storage holds only a password-encrypted (PBKDF2 + AES-GCM) PKCS8 blob.
const subtle = globalThis.crypto.subtle;
const enc = new TextEncoder();

export const hexOf = buf => [...new Uint8Array(buf)].map(b => b.toString(16).padStart(2, '0')).join('');
export const fromHex = h => {
  // Strict: silently mapping bad hex to zero bytes would sign a tx for
  // the wrong address instead of failing.
  if (typeof h !== 'string' || h.length % 2 || /[^0-9a-fA-F]/.test(h)) throw new Error('invalid hex');
  return Uint8Array.from((h.match(/../g) || []).map(x => parseInt(x, 16)));
};
const b64 = buf => btoa(String.fromCharCode(...new Uint8Array(buf)));
const unb64 = s => Uint8Array.from(atob(s), c => c.charCodeAt(0));

// --- protobuf encoding (proto3, zero values omitted) ---
function varint(n) {
  if (typeof n !== 'number' || !Number.isInteger(n) || n < 0) throw new Error('invalid unsigned integer');
  const o = []; let v = BigInt(n); while (v > 0x7fn) { o.push(Number(v & 0x7fn) | 0x80); v >>= 7n; } o.push(Number(v)); return Uint8Array.from(o);
}
const tag = (f, w) => varint((f << 3) | w);
function concat(parts) { const l = parts.reduce((a, p) => a + p.length, 0); const o = new Uint8Array(l); let i = 0; for (const p of parts) { o.set(p, i); i += p.length; } return o; }
const bytesField = (f, d) => { const v = typeof d === 'string' ? enc.encode(d) : d; return v.length ? concat([tag(f, 2), varint(v.length), v]) : new Uint8Array(0); };
const uintField = (f, n) => (n ? concat([tag(f, 0), varint(n)]) : new Uint8Array(0));

// Message encoders: field numbers from chain/proto/klesmos.proto + tx.proto.
export const MSG = {
  register_creator: { url: 'type.googleapis.com/types.MessageRegisterCreator',
    bytes: m => concat([bytesField(1, fromHex(m.creatorAddress)), bytesField(2, m.handle), bytesField(3, fromHex(m.profileHash || ''))]) },
  post_bond: { url: 'type.googleapis.com/types.MessagePostBond',
    bytes: m => concat([bytesField(1, fromHex(m.creatorAddress)), uintField(2, m.amount), uintField(3, m.refundCap), uintField(4, m.termEndHeight), uintField(5, m.heartbeatInterval), uintField(6, m.raiseCap || 0)]) },
  back: { url: 'type.googleapis.com/types.MessageBack',
    bytes: m => concat([bytesField(1, fromHex(m.backerAddress)), uintField(2, m.bondId), uintField(3, m.amount)]) },
  heartbeat: { url: 'type.googleapis.com/types.MessageHeartbeat',
    bytes: m => concat([bytesField(1, fromHex(m.creatorAddress)), uintField(2, m.bondId), bytesField(3, m.proof || '')]) },
  settle: { url: 'type.googleapis.com/types.MessageSettle',
    bytes: m => concat([bytesField(1, fromHex(m.callerAddress)), uintField(2, m.bondId)]) },
  claim_refund: { url: 'type.googleapis.com/types.MessageClaimRefund',
    bytes: m => concat([bytesField(1, fromHex(m.backerAddress)), uintField(2, m.bondId)]) },
  claim_bond_back: { url: 'type.googleapis.com/types.MessageClaimBondBack',
    bytes: m => concat([bytesField(1, fromHex(m.creatorAddress)), uintField(2, m.bondId)]) },
  klesmos_stake: { url: 'type.googleapis.com/types.MessageKlesmosStake',
    bytes: m => concat([bytesField(1, fromHex(m.stakerAddress)), uintField(2, m.amount)]) },
  claim_fee_rewards: { url: 'type.googleapis.com/types.MessageClaimFeeRewards',
    bytes: m => concat([bytesField(1, fromHex(m.stakerAddress))]) },
  begin_unstake: { url: 'type.googleapis.com/types.MessageBeginUnstake',
    bytes: m => concat([bytesField(1, fromHex(m.stakerAddress)), uintField(2, m.amount)]) },
  claim_unstaked: { url: 'type.googleapis.com/types.MessageClaimUnstaked',
    bytes: m => concat([bytesField(1, fromHex(m.stakerAddress))]) },
  list_backing_receipt: { url: 'type.googleapis.com/types.MessageListBackingReceipt',
    bytes: m => concat([bytesField(1, fromHex(m.holderAddress)), uintField(2, m.receiptId), uintField(3, m.price)]) },
  cancel_receipt_listing: { url: 'type.googleapis.com/types.MessageCancelReceiptListing',
    bytes: m => concat([bytesField(1, fromHex(m.holderAddress)), uintField(2, m.receiptId)]) },
  buy_backing_receipt: { url: 'type.googleapis.com/types.MessageBuyBackingReceipt',
    bytes: m => concat([bytesField(1, fromHex(m.buyerAddress)), uintField(2, m.receiptId)]) },
  list_stake_receipt: { url: 'type.googleapis.com/types.MessageListStakeReceipt',
    bytes: m => concat([bytesField(1, fromHex(m.holderAddress)), uintField(2, m.stakeReceiptId), uintField(3, m.price)]) },
  cancel_stake_receipt_listing: { url: 'type.googleapis.com/types.MessageCancelStakeReceiptListing',
    bytes: m => concat([bytesField(1, fromHex(m.holderAddress)), uintField(2, m.stakeReceiptId)]) },
  buy_stake_receipt: { url: 'type.googleapis.com/types.MessageBuyStakeReceipt',
    bytes: m => concat([bytesField(1, fromHex(m.buyerAddress)), uintField(2, m.stakeReceiptId)]) },
};

export function txSignBytes({ messageType, msg, createdHeight, time, fee, networkId = 1, chainId = 1 }) {
  if (!MSG[messageType]) throw new Error('unknown tx type: ' + messageType);
  if (!msg || typeof msg !== 'object') throw new Error('tx msg required');
  const any = concat([bytesField(1, MSG[messageType].url), bytesField(2, MSG[messageType].bytes(msg))]);
  return concat([bytesField(1, messageType), bytesField(2, any), uintField(4, createdHeight),
    uintField(5, time), uintField(6, fee), uintField(8, networkId), uintField(9, chainId)]);
}

export async function addressOf(publicKeyRaw) {
  const h = await subtle.digest('SHA-256', publicKeyRaw);
  return hexOf(h.slice(0, 20));
}

// --- key creation / encrypted storage ---
async function deriveKey(password, salt) {
  const base = await subtle.importKey('raw', enc.encode(password), 'PBKDF2', false, ['deriveKey']);
  return subtle.deriveKey({ name: 'PBKDF2', salt, iterations: 210000, hash: 'SHA-256' },
    base, { name: 'AES-GCM', length: 256 }, false, ['encrypt', 'decrypt']);
}

export async function createWallet(password) {
  if (typeof password !== 'string' || password.length < 8) throw new Error('password must be at least 8 characters');
  const pair = await subtle.generateKey({ name: 'Ed25519' }, true, ['sign', 'verify']);
  const pubRaw = new Uint8Array(await subtle.exportKey('raw', pair.publicKey));
  const pkcs8 = await subtle.exportKey('pkcs8', pair.privateKey);
  const salt = globalThis.crypto.getRandomValues(new Uint8Array(16));
  const iv = globalThis.crypto.getRandomValues(new Uint8Array(12));
  const ct = await subtle.encrypt({ name: 'AES-GCM', iv }, await deriveKey(password, salt), pkcs8);
  return {
    stored: { v: 1, address: await addressOf(pubRaw), publicKey: hexOf(pubRaw),
      salt: b64(salt), iv: b64(iv), ciphertext: b64(ct) },
    session: { address: await addressOf(pubRaw), publicKey: hexOf(pubRaw), privateKey: pair.privateKey },
  };
}

export async function unlockWallet(stored, password) {
  if (typeof password !== 'string' || !password) throw new Error('wrong password');
  if (!stored || typeof stored !== 'object' ||
      !/^[0-9a-fA-F]{40}$/.test(stored.address || '') ||
      !/^[0-9a-fA-F]{64}$/.test(stored.publicKey || '') ||
      typeof stored.salt !== 'string' || typeof stored.iv !== 'string' ||
      typeof stored.ciphertext !== 'string') {
    throw new Error('stored wallet malformed');
  }
  // The stored address must be the one derived from the stored public
  // key; a tampered copy must not present someone else's address.
  if ((await addressOf(fromHex(stored.publicKey))) !== stored.address.toLowerCase()) {
    throw new Error('stored wallet address mismatch');
  }
  let pkcs8;
  try {
    const salt = unb64(stored.salt), iv = unb64(stored.iv), ct = unb64(stored.ciphertext);
    if (salt.length !== 16 || iv.length !== 12 || ct.length <= 16) throw new Error('bad lengths');
    pkcs8 = await subtle.decrypt({ name: 'AES-GCM', iv },
      await deriveKey(password, salt), ct);
  } catch { throw new Error('wrong password'); }
  const privateKey = await subtle.importKey('pkcs8', pkcs8, { name: 'Ed25519' }, false, ['sign']);
  // Bind the decrypted key to the stored public key: sign a fixed
  // challenge and verify it, so a swapped-in public key/address pair
  // (even a self-consistent one) cannot ride on this private key.
  const challenge = enc.encode('klesmos wallet unlock check');
  const sig = await subtle.sign({ name: 'Ed25519' }, privateKey, challenge);
  const pub = await subtle.importKey('raw', fromHex(stored.publicKey), { name: 'Ed25519' }, false, ['verify']);
  if (!(await subtle.verify({ name: 'Ed25519' }, pub, sig, challenge))) {
    throw new Error('stored wallet key mismatch');
  }
  return { address: stored.address.toLowerCase(), publicKey: stored.publicKey.toLowerCase(), privateKey };
}

// Sign a Klesmos tx in-browser; returns JSON for POST /api/tx/submit
// (node msg-JSON route: bytes fields hex, per lib/codec.go).
export async function signTx(session, messageType, msg, createdHeight, fee = 10000) {
  if (!session || !session.privateKey) throw new Error('wallet locked');
  if (!MSG[messageType]) throw new Error('unknown tx type: ' + messageType);
  const time = Date.now() * 1000; // microseconds, as livedriver/tutorial
  const signBytes = txSignBytes({ messageType, msg, createdHeight, time, fee });
  const sig = await subtle.sign({ name: 'Ed25519' }, session.privateKey, signBytes);
  return { type: messageType, msg, signature: { publicKey: session.publicKey, signature: hexOf(sig) },
    time, createdHeight, fee, memo: '', networkID: 1, chainID: 1 };
}
