import { useCallback, useEffect, useRef, useState } from 'react'
import { createWallet, unlockWallet, signTx, type Session, type StoredWallet } from './wallet.js'
import { createBusyGuard } from './guard.js'
import './styles.css'

type Bond = { id: number; creatorAddress: string; amount: number; refundCap: number; totalDeposits: number
  raiseCap: number; totalCovered: number; coveredRemaining: number; coveragePercent: number
  lastProof: string; checkins: { height: number; proof: string }[]
  termEndHeight: number; heartbeatInterval: number; lastHeartbeatHeight: number; postedHeight: number
  settled: boolean; missed: boolean; bondReturned: boolean; bondFeePaid?: number; tier?: number }
type Deposit = { bondId: number; backerAddress: string; amount: number; claimed: boolean; coveredAmount: number; uncoveredAmount: number }
type Status = { version: string; nodeUp: boolean; pluginUp: boolean; height: number | null; faucetEnabled?: boolean; faucetAmount?: number; unit?: string; blockTimeMs?: number }
type ExplorerTx = { hash: string; type: string; height: number; sender: string; recipient?: string; amount?: number; fee: number; status: string; error?: string; msg?: unknown }
type ExplorerBlock = { height: number; hash: string; time: number; proposerAddress: string; eventCount: number; size: number }
type StakeReceipt = { id: number; amount: number; holderAddress: string; originalStakerAddress: string; listingPrice: number; createdHeight: number; status: number }
type Receipt = { id: number; bondId: number; amount: number; holderAddress: string
  originalBackerAddress: string; claimed: boolean; listingPrice: number; createdHeight: number }
type FeePoolResp = { pool: { totalStaked: number; undistributed: number; feesIn: number; distributed: number
    rewardsClaimed: number; held: number; accPerShare: string }
  minStakeAmount: number; unbondingBlocks: number; backingFeeBps: number
  bondFeeBps: { tier1: number; tier2: number; tier3: number } }
type StakeResp = { address: string; amount: number; bankedRewards: number; claimableRewards: number
  sinceHeight: number; minStakeAmount: number; unbondingBlocks: number
  unbonds: { id: number; ownerAddress: string; amount: number; startedHeight: number
    maturityHeight: number; claimed: boolean }[] }
const VERSION = 'klesmos build 2026-12-31.2'
const FEE = 10000 // CNPY per transaction, shown before signing
const UNIT = 'CNPY'
const u = (n: number | string) => `${n} ${UNIT}`
const blocksFor = (seconds:number, blockMs=20000) => Math.ceil(seconds*1000/blockMs)
const approxAt = (blocks:number, blockMs=20000) => { const s=Math.abs(blocks)*blockMs/1000; const txt=s<60?`~${Math.max(1,Math.round(s))} sec`:s<3600?`~${Math.max(1,Math.round(s/60))} min`:s<86400?`~${(s/3600).toFixed(1)} h`:`~${(s/86400).toFixed(1)} days`; return blocks>=0?`in ${txt}`:`${txt} ago` }
const short = (a: string) => a.slice(0, 8) + '…' + a.slice(-4)
const deadline = (b: Bond) => b.lastHeartbeatHeight + b.heartbeatInterval
const bondState = (b: Bond) => b.settled ? (b.missed ? 'Settled: missed — refunds open' : 'Settled: term met — no refunds') : 'Active'
// Protocol fees, rounded up (ceil), matching the chain rules: backing fee
// 1% paid by the backer on top of the deposit; bond fee by tier paid by the
// creator on top of the bond. Fees go to the fee pool for stakers.
const ceilBps = (amount: number, bps: number) =>
  Number.isInteger(amount) && amount > 0 ? Number((BigInt(amount) * BigInt(bps) + 9999n) / 10000n) : 0
const bondTier = (amount: number, termBlocks: number, bps = { tier1: 50, tier2: 25, tier3: 10 }, blockMs = 20000) =>
  amount >= 1000000 && termBlocks >= blocksFor(28*86400, blockMs) ? { tier: 3, bps: bps.tier3, label: '0.1%' }
  : amount >= 100000 && termBlocks >= blocksFor(7*86400, blockMs) ? { tier: 2, bps: bps.tier2, label: '0.25%' }
  : { tier: 1, bps: bps.tier1, label: '0.5%' }
// Proof is validated on chain (https link or hex hash). Render https as a link,
// anything else as inert text. React escapes text; no HTML is ever injected.
const Proof = ({ p }: { p: string }) =>
  p.startsWith('https://') ? <a href={p} target="_blank" rel="noreferrer noopener">{p}</a> : <span>{p}</span>

export default function App() {
  const [route, setRoute] = useState(location.hash || '#/')
  const [bonds, setBonds] = useState<Bond[] | null>(null)
  const [details, setDetails] = useState<Record<number, Deposit[]>>({})
  const [status, setStatus] = useState<Status | null>(null)
  const [error, setError] = useState('')
  const [session, setSession] = useState<Session | null>(null)
  const [balance, setBalance] = useState<number | null>(null)
  const [password, setPassword] = useState('')
  const [handle, setHandle] = useState('')
  const [backAmt, setBackAmt] = useState(10000)
  const [proof, setProof] = useState('')
  const [bondAmt, setBondAmt] = useState(25000)
  const [refundCap, setRefundCap] = useState(25000)
  const [alerts, setAlerts] = useState<{bondId:number;kind:string;deadlineHeight:number}[]>([])
  const [txMsg, setTxMsg] = useState('')
  const [busy, setBusy] = useState(false)
  const busyGuard = useRef(createBusyGuard())
  const [menu, setMenu] = useState(false)
  const [feePool, setFeePool] = useState<FeePoolResp | null>(null)
  const [stakeInfo, setStakeInfo] = useState<StakeResp | null>(null)
  const [receipts, setReceipts] = useState<Receipt[] | null>(null)
  const [listings, setListings] = useState<Receipt[] | null>(null)
  const [stakeReceipts, setStakeReceipts] = useState<StakeReceipt[] | null>(null)
  const [stakeListings, setStakeListings] = useState<StakeReceipt[] | null>(null)
  const [stakeListPrices, setStakeListPrices] = useState<Record<number, number>>({})
  const [explorer, setExplorer] = useState<{status:any;blocks:ExplorerBlock[];txs:ExplorerTx[]}|null>(null)
  const [explorerError, setExplorerError] = useState('')
  const [searchQ, setSearchQ] = useState('')
  const [searchResult, setSearchResult] = useState<any>(null)
  const [stakingError, setStakingError] = useState('')
  const [stakeAmt, setStakeAmt] = useState(10000)
  const [unstakeAmt, setUnstakeAmt] = useState(10000)
  const [listPrices, setListPrices] = useState<Record<number, number>>({})
  const [termBlocks, setTermBlocks] = useState(500)
  const [heartbeatBlocks, setHeartbeatBlocks] = useState(100)
  const stored: StoredWallet | null = (() => { try { return JSON.parse(localStorage.getItem('klesmos-wallet') || 'null') } catch { return null } })()
  const height = status?.height ?? null
  const blockMs = status?.blockTimeMs ?? 20000
  const approx = (blocks:number) => approxAt(blocks, blockMs)
  const presetDone = useRef(false)
  useEffect(()=>{ if(status?.blockTimeMs && !presetDone.current){ presetDone.current=true; setTermBlocks(blocksFor(10000,status.blockTimeMs)); setHeartbeatBlocks(blocksFor(2000,status.blockTimeMs)) } },[status?.blockTimeMs])

  useEffect(() => { const f = () => setRoute(location.hash || '#/'); addEventListener('hashchange', f); return () => removeEventListener('hashchange', f) }, [])

  const refresh = useCallback(async () => {
    const st = await fetch('/api/status').then(r => r.json()).catch(() => null)
    if (st) setStatus(st)
    const al = await fetch('/api/alerts').then(r => r.ok ? r.json() : null).catch(() => null)
    if (al) setAlerts(al.alerts ?? [])
    const d = await fetch('/api/bonds').then(async r => { if (!r.ok) throw 0; return r.json() }).catch(() => null)
    if (d) {
      setBonds(d.bonds ?? []); setError('')
      const det: Record<number, Deposit[]> = {}
      for (const b of d.bonds ?? []) {
        const x = await fetch(`/api/bonds/${b.id}`).then(r => r.json()).catch(() => null)
        if (x) det[b.id] = x.deposits ?? []
      }
      setDetails(det)
    } else setError('Node offline / chain data unavailable. Nothing is shown rather than invented data. Your wallet and funds are unaffected; retry when the node is back.')
    const fp = await fetch('/api/fee-pool').then(async r => { if (!r.ok) throw 0; return r.json() }).catch(() => null)
    if (fp) { setFeePool(fp); setStakingError('') }
    else { setFeePool(null); setStakingError('Fee pool / staking data unavailable (plugin offline or malformed). Nothing is shown rather than invented numbers.') }
    const rc = await fetch('/api/receipts').then(async r => { if (!r.ok) throw 0; return r.json() }).catch(() => null)
    setReceipts(rc ? (rc.receipts ?? []) : null)
    const li = await fetch('/api/listings').then(async r => { if (!r.ok) throw 0; return r.json() }).catch(() => null)
    setListings(li ? (li.listings ?? []) : null)
    const sr = await fetch('/api/stake-receipts').then(async r => { if (!r.ok) throw 0; return r.json() }).catch(() => null)
    setStakeReceipts(sr ? (sr.stakeReceipts ?? []) : null)
    const sl = await fetch('/api/stake-listings').then(async r => { if (!r.ok) throw 0; return r.json() }).catch(() => null)
    setStakeListings(sl ? (sl.stakeListings ?? []) : null)
    const exS = await fetch('/api/explorer/status').then(r => r.ok ? r.json() : null).catch(() => null)
    const exB = await fetch('/api/explorer/blocks?limit=15').then(r => r.ok ? r.json() : null).catch(() => null)
    const exT = await fetch('/api/explorer/txs?limit=25').then(r => r.ok ? r.json() : null).catch(() => null)
    if (exS && exB && exT) { setExplorer({ status: exS, blocks: exB.blocks ?? [], txs: exT.txs ?? [] }); setExplorerError('') }
    else { setExplorer(exS ? { status: exS, blocks: [], txs: [] } : null); setExplorerError('Explorer data unavailable (node offline or malformed). Nothing is shown rather than invented transactions.') }
    if (session) {
      const a = await fetch(`/api/account?address=${session.address}`).then(r => r.json()).catch(() => null)
      if (a) setBalance(a.amount ?? 0)
      const sk = await fetch(`/api/stake?address=${session.address}`).then(async r => { if (!r.ok) throw 0; return r.json() }).catch(() => null)
      setStakeInfo(sk)
    } else setStakeInfo(null)
    return st
  }, [session])
  useEffect(() => { refresh(); const t = setInterval(refresh, 5000); return () => clearInterval(t) }, [refresh])

  async function doWallet() {
    if (!busyGuard.current.tryAcquire()) return // double-click guard
    setBusy(true)
    try {
      if (stored) setSession(await unlockWallet(stored, password))
      else {
        const w = await createWallet(password)
        localStorage.setItem('klesmos-wallet', JSON.stringify(w.stored)); setSession(w.session)
        setTxMsg('Wallet created. Key is password-encrypted in this browser only. Back up your password — it cannot be recovered, and anyone with it controls the wallet. Next: fund this address, then register/post a bond or back a creator.')
      }
      setPassword('')
    } catch (e) { setTxMsg(String((e as Error).message || e)) }
    finally { busyGuard.current.release(); setBusy(false) }
  }

  async function doFaucet() {
    if (!session) return
    if (!busyGuard.current.tryAcquire()) return
    setBusy(true)
    try {
      const r = await fetch('/api/faucet', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ address: session.address }) })
      const b = await r.json().catch(() => ({}))
      if (!r.ok) throw new Error(b.error || 'faucet failed')
      setTxMsg(`Local test funds sent: ${b.amount} ${UNIT}. Tx ${b.txHash}. Wait for next block, balance refreshes automatically. Local testnet; denomination route being tested.`)
      await refresh()
    } catch (e) { setTxMsg(String((e as Error).message || e)) }
    finally { busyGuard.current.release(); setBusy(false) }
  }

  async function doSearch() {
    const q = searchQ.trim()
    if (!q) { setTxMsg('Enter a tx hash, address, or bond id / height to search.'); return }
    const r = await fetch(`/api/explorer/search?q=${encodeURIComponent(q)}`).catch(() => null)
    const b = r ? await r.json().catch(() => null) : null
    if (!r || !r.ok) { setSearchResult(null); setTxMsg(b?.error || 'Search failed: not found or node offline.'); return }
    setSearchResult(b)
  }

  async function send(type: string, msg: Record<string, unknown>) {
    if (!session) { setTxMsg('Unlock your wallet on the Account page first.'); location.hash = '#/account'; return }
    if (!busyGuard.current.tryAcquire()) return // double-click guard: one tx at a time
    setBusy(true)
    setTxMsg(`Signing ${type} in your browser… fee ${FEE} CNPY.`)
    try {
      const st = await refresh()
      const tx = await signTx(session, type, msg, st?.height ?? status?.height ?? 0)
      const r = await fetch('/api/tx/submit', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(tx) })
      const body = await r.text(); if (!r.ok) throw new Error(body)
      const hash = JSON.parse(body); setTxMsg(`${type} pending… tx ${hash}`)
      let done = false
      for (let i = 0; i < 40 && !done; i++) {
        await new Promise(res => setTimeout(res, 1000))
        const q = await fetch(`/api/tx/status?hash=${hash}&sender=${session.address}`).then(x => x.json()).catch(() => null)
        if (q?.state === 'confirmed') { setTxMsg(`${type} confirmed at height ${q.height} · tx ${hash}`); done = true }
        if (q?.state === 'failed') { setTxMsg(`${type} rejected on chain: ${q.error} · tx ${hash}. Nothing was charged beyond any fee the chain took; check your balance.`); done = true }
      }
      if (!done) setTxMsg(`${type} still pending after 40s · tx ${hash}. Check Profile/bond status before resubmitting.`)
      await refresh()
    } catch (e) { setTxMsg(`${type} failed: ${String((e as Error).message || e)}`) }
    finally { busyGuard.current.release(); setBusy(false) }
  }

  function nextAction(b: Bond): string {
    if (!session) return 'Next: create/unlock wallet to back or claim.'
    const mine = (details[b.id] ?? []).find(d => d.backerAddress === session.address)
    const isCreator = b.creatorAddress === session.address
    if (b.settled && b.missed) {
      if (mine && !mine.claimed && mine.coveredAmount > 0) return `Next for you: claim refund ${mine.coveredAmount} (minus ${FEE} fee).`
      if (isCreator && !b.bondReturned) return `Next for you: claim unused bond ${b.amount - b.totalCovered} (minus ${FEE} fee).`
      return 'Refunds open for backers of this bond.'
    }
    if (b.settled) return isCreator && !b.bondReturned ? `Next for you: claim full bond ${b.amount} back (minus ${FEE} fee).` : 'Term met: backers receive no refund; creator keeps deposits.'
    if (height !== null && height > deadline(b) && deadline(b) < b.termEndHeight) return 'Deadline missed: anyone can settle, then backers claim refunds.'
    if (isCreator) return `Next for you: check in before deadline block ${deadline(b)}.`
    return `Next: back up to ${b.refundCap - b.totalDeposits} more (100% refundable if creator misses), or wait for deadline.`
  }

  const receiptRow = (r: Receipt) => {
    const mine = !!session && r.holderAddress === session.address
    const price = listPrices[r.id] ?? r.amount
    return (
    <li key={r.id}>
      Receipt #{r.id} · <a href={`#/bond/${r.bondId}`}>Bond #{r.bondId}</a> · refund claim {u(r.amount)} if missed ·
      holder {short(r.holderAddress)}{mine ? ' (you)' : ''} · original backer {short(r.originalBackerAddress)} ·
      created block {r.createdHeight} · {r.claimed ? 'refund claimed' : r.listingPrice > 0 ? `listed for ${r.listingPrice}` : 'not listed'}
      {!r.claimed && session && mine && r.listingPrice === 0 && <span className="row">
        <input type="number" value={price} aria-label={`list price receipt ${r.id}`}
          onChange={e => setListPrices({ ...listPrices, [r.id]: +e.target.value })} />
        <button disabled={busy} onClick={() => {
          if (!Number.isInteger(price) || price <= 0) { setTxMsg('Listing price must be a positive whole number.'); return }
          if (!confirm(`List receipt #${r.id} for ${price}? Read this first:\n\n• A buyer pays you ${price} on chain and becomes the holder who can claim the ${r.amount} refund if the creator misses.\n• This receipt pays nothing if the term is met — say so to any buyer; the price is your market call.\n• You can cancel any time before it sells. Listing fee now: ${FEE}, not refunded.`)) return
          send('list_backing_receipt', { holderAddress: session.address, receiptId: r.id, price })
        }}>List receipt</button></span>}
      {!r.claimed && session && mine && r.listingPrice > 0 &&
        <button disabled={busy} onClick={() => send('cancel_receipt_listing', { holderAddress: session.address, receiptId: r.id })}>Cancel listing</button>}
      {!r.claimed && session && !mine && r.listingPrice > 0 &&
        <button disabled={busy} onClick={() => {
          if (!confirm(`Buy receipt #${r.id} for ${r.listingPrice}? Read this first:\n\n• You pay the seller ${r.listingPrice} plus the ${FEE} network fee, total ${r.listingPrice + FEE}.\n• If the creator misses a check-in deadline, you (the holder) can claim exactly ${r.amount} from the bond, minus the ${FEE} claim fee.\n• This receipt pays nothing if the term is met. No refund of the purchase price either way.`)) return
          send('buy_backing_receipt', { buyerAddress: session.address, receiptId: r.id })
        }}>Buy for {r.listingPrice}</button>}
      {!session && r.listingPrice > 0 && <> · <a href="#/account">Unlock wallet to buy</a></>}
    </li>)
  }

  const stakeReceiptRow = (r: StakeReceipt) => {
    const mine = !!session && r.holderAddress === session.address
    const price = stakeListPrices[r.id] ?? r.amount
    const statusTxt = r.status === 1 ? 'unbonding' : r.status === 2 ? 'claimed' : 'active'
    return (
    <li key={'sr' + r.id}>
      Stake receipt #{r.id} · staked {u(r.amount)} · holder {short(r.holderAddress)}{mine ? ' (you)' : ''} ·
      original staker {short(r.originalStakerAddress)} · created block {r.createdHeight} · {statusTxt}
      {r.listingPrice > 0 ? ` · listed for ${u(r.listingPrice)}` : ' · not listed'}
      {session && mine && r.status === 0 && r.listingPrice === 0 && <span className="row">
        <input type="number" value={price} aria-label={`list price stake receipt ${r.id}`}
          onChange={e => setStakeListPrices({ ...stakeListPrices, [r.id]: +e.target.value })} />
        <button disabled={busy} onClick={() => {
          if (!Number.isInteger(price) || price <= 0) { setTxMsg('Listing price must be a positive whole number of CNPY.'); return }
          if (!confirm(`List stake receipt #${r.id} for ${u(price)}? Read this first:\n\n• Buyer pays you ${u(price)} and receives the staked ${u(r.amount)} position: future fee rewards and unbonding rights move to buyer.\n• Rewards you already earned stay banked to you.\n• Listed stake cannot unstake until you cancel. Fee now ${FEE} CNPY, not refunded. No APY is promised to buyer.`)) return
          send('list_stake_receipt', { holderAddress: session.address, stakeReceiptId: r.id, price })
        }}>List stake receipt</button></span>}
      {session && mine && r.listingPrice > 0 &&
        <button disabled={busy} onClick={() => send('cancel_stake_receipt_listing', { holderAddress: session.address, stakeReceiptId: r.id })}>Cancel stake listing</button>}
      {session && !mine && r.listingPrice > 0 && r.status === 0 &&
        <button disabled={busy} onClick={() => {
          if (!confirm(`Buy stake receipt #${r.id} for ${u(r.listingPrice)}? Read this first:\n\n• You pay seller ${u(r.listingPrice)} plus ${FEE} CNPY network fee.\n• You receive staked ${u(r.amount)}: future fee-share rewards and unbonding rights are yours; rewards seller already earned stay theirs.\n• Fee-share only, no APY is promised. Unbonding period applies when you unstake.`)) return
          send('buy_stake_receipt', { buyerAddress: session.address, stakeReceiptId: r.id })
        }}>Buy stake receipt for {u(r.listingPrice)}</button>}
    </li>)
  }

  const bondCard = (b: Bond, full = false) => {
    const mine = session ? (details[b.id] ?? []).find(d => d.backerAddress === session.address) : undefined
    return (
    <article className="card" key={b.id}>
      <h3><a href={`#/bond/${b.id}`}>Bond #{b.id}</a> <span className="badge">{bondState(b)}</span></h3>
      <p>Creator {short(b.creatorAddress)} · Bond locked {u(b.amount)} · refund cap {u(b.refundCap)} · backed so far {b.totalDeposits} / {b.refundCap} CNPY
        {b.tier ? <> · <span className="badge">Tier {b.tier}</span> bond fee paid {u(b.bondFeePaid ?? 0)} (tier changes the fee only, never refund rules)</> : ''}</p>
      <p><strong>100% coverage:</strong> every deposit up to the cap is refundable in full if the creator misses a check-in deadline.
        {b.coveragePercent < 100 && <> (This older bond was posted under earlier rules at {b.coveragePercent}% coverage; uncovered part is not refunded.)</>}</p>
      <p>Check-in deadline: <strong>block {deadline(b)}</strong>{height !== null && <> ({approx(deadline(b) - height)}, approx. at {blockMs/1000}s/block; current height {height})</>}
        · term ends block {b.termEndHeight}{height !== null && <> ({approx(b.termEndHeight - height)})</>} · last check-in block {b.lastHeartbeatHeight}</p>
      <p>Refundable if missed: {u(b.totalDeposits)} total to backers{mine ? <> · <strong>your refundable amount: {mine.claimed ? '0 (already claimed)' : mine.coveredAmount}</strong> (you backed {mine.amount})</> : ''} · fee per transaction {FEE} CNPY, fees are not refunded.</p>
      <p><strong>{nextAction(b)}</strong></p>
      {full && <><h4>Backers</h4>{(details[b.id] ?? []).length === 0 ? <p>No backers yet.</p> :
        <ul>{details[b.id].map((d, i) => <li key={i}>{short(d.backerAddress)} — backed {d.amount}, refundable {d.coveredAmount}{d.uncoveredAmount ? `, uncovered ${d.uncoveredAmount}` : ''} {d.claimed ? '(refund claimed)' : ''}</li>)}</ul>}
        <h4>Backing receipts</h4>
        <p>Each backing creates a receipt. Whoever holds it at settlement claims the refund if the creator misses;
           a receipt pays nothing if the term is met. Holders can list receipts for sale; buyers pay the seller on chain.</p>
        {receipts === null ? <p>Receipt data unavailable right now (offline/loading) — nothing invented.</p>
          : receipts.filter(r => r.bondId === b.id).length === 0 ? <p>No backing receipts on chain for this bond yet.</p>
          : <ul>{receipts.filter(r => r.bondId === b.id).map(receiptRow)}</ul>}
        <h4>Check-in record</h4>
        {(b.checkins ?? []).length === 0 ? <p>No check-ins yet.</p> :
          <ul>{b.checkins.map((c, i) => <li key={i}>block {c.height} — proof: <Proof p={c.proof} /> (not delivery proof)</li>)}</ul>}
        <p>Badge: <img alt={`Klesmos bonded badge ${b.id}`} src={`/api/badge/${b.id}.svg`} /></p>
        <p className="row">
          <button disabled={busy} onClick={() => { navigator.clipboard?.writeText(`<img src="${location.origin}/api/badge/${b.id}.svg" alt="Klesmos Bonded #${b.id}">`); setTxMsg('Badge embed copied.') }}>Copy badge embed</button>
          <button disabled={busy} onClick={() => { navigator.clipboard?.writeText(`${location.origin}${location.pathname}#/bond/${b.id}`); setTxMsg('Share link copied.') }}>Copy share link</button>
        </p></>}
      {session && <p>Backing fee: 1% on top of your deposit (rounded up), paid into the fee pool for stakers.
        Back {backAmt} = deposit {backAmt} to the creator + fee {ceilBps(backAmt, feePool?.backingFeeBps ?? 100)} +
        network fee {FEE} = <strong>{backAmt + ceilBps(backAmt, feePool?.backingFeeBps ?? 100) + FEE} total</strong>.
        Refund if missed is exactly {backAmt}; the 1% fee is not refunded.</p>}
      {session && <div className="row">
        <input type="number" value={backAmt} onChange={e => setBackAmt(+e.target.value)} aria-label="back amount in CNPY" />
        <button disabled={busy} onClick={() => {
          const fee1 = ceilBps(backAmt, feePool?.backingFeeBps ?? 100)
          if (!confirm(`Back ${backAmt}? Read this first:\n\n• Your deposit ${backAmt} is paid to the creator immediately. It is NOT held in escrow.\n• Backing fee 1% on top: ${fee1} (rounded up) goes to the fee pool. Network fee: ${FEE}. You pay ${backAmt + fee1 + FEE} total.\n• If the creator meets the term, you get NO refund and no payment — your support is spent, the creator keeps deposits and gets their bond back.\n• If the creator misses a check-in deadline, you can claim exactly ${backAmt} back from the bond, minus the ${FEE} claim fee. The 1% backing fee is not refunded. Fees are never refunded.\n• You receive a backing receipt you can list for sale; it pays nothing if the term is met.`)) return
          send('back', { backerAddress: session.address, bondId: b.id, amount: backAmt })
        }}>Back</button>
        <label>Proof required (https link or hex hash, example https://example.com/update) <input placeholder="https://example.com/update" value={proof} onChange={e => setProof(e.target.value)} aria-label="heartbeat proof required" /></label>
        <button disabled={busy} onClick={() => { if (!/^(https:\/\/[^\s<>"]+|[0-9a-fA-F]{32,128})$/.test(proof.trim())) { setTxMsg('Proof is required: enter an https link or hex hash (example https://example.com/update) before checking in.'); return } send('heartbeat', { creatorAddress: session.address, bondId: b.id, proof: proof.trim() }) }}>Check in</button>
        <button disabled={busy} onClick={() => send('settle', { callerAddress: session.address, bondId: b.id })}>Settle</button>
        <button disabled={busy} onClick={() => send('claim_refund', { backerAddress: session.address, bondId: b.id })}>Claim refund</button>
        <button disabled={busy} onClick={() => send('claim_bond_back', { creatorAddress: session.address, bondId: b.id })}>Claim bond back</button>
      </div>}
    </article>
  )}

  const myBonds = session ? (bonds ?? []).filter(b => b.creatorAddress === session.address) : []
  const myBacking = session ? Object.entries(details).flatMap(([id, ds]) =>
    ds.filter(d => d.backerAddress === session.address).map(d => ({ ...d, bondId: +id }))) : []
  const detailId = route.startsWith('#/bond/') ? +route.slice(7) : null
  const detail = detailId ? (bonds ?? []).find(b => b.id === detailId) : null
  const journey = <ol>
    <li><a href="#/account">Create wallet</a> (in your browser, password-encrypted)</li>
    <li>Fund the address (balance shows on Account)</li>
    <li>Creator: register, then post a bond. Backer: open a bond and back it.</li>
    <li>Creator checks in before each deadline — or misses it.</li>
    <li>Settle, then claim: refund for backers if missed, bond back for creator.</li>
    <li>Optional: <a href="#/stake">stake</a> to share protocol fees, or trade backing receipts on <a href="#/listings">Listings</a>.</li>
  </ol>

  const accountGate = (
    <section className="card gate">
      <h2>{stored ? 'Welcome back — unlock your account' : 'Create your account'}</h2>
      <p>{stored ? 'Your wallet is saved password-encrypted in this browser. Refresh locks it; your password brings the same account back. Chain state persists on the node.'
        : 'Wallet is generated in your browser and stored only password-encrypted on this device. The key is never sent to the API. Refresh locks it; unlock with your password to continue.'}</p>
      <div className="row">
        <input type="password" placeholder="wallet password (8+ chars)" value={password} onChange={e => setPassword(e.target.value)} aria-label="wallet password" />
        <button disabled={busy} onClick={doWallet}>{stored ? 'Unlock account' : 'Create account'}</button>
      </div>
      {stored && <p>Wallet address {stored.address}. Wrong password simply fails to unlock; nothing is sent anywhere.</p>}
      <p className="unitNote">All amounts are in CNPY (local testnet; denomination route being tested, mainnet not proven). Height {height ?? 'unknown'}.</p>
    </section>
  )
  const howSections = (
    <section className="howGrid">
      <article className="card"><h3>1 · Creator bonds</h3><p>Creator locks a bond at least as large as total backing they can accept — 100% coverage, enforced by the plugin. Bond fee by tier goes to the fee pool.</p></article>
      <article className="card"><h3>2 · Backers back</h3><p>Deposit pays creator immediately, plus 1% backing fee to the fee pool. Backer receives a tradable backing receipt.</p></article>
      <article className="card"><h3>3 · Check in or miss</h3><p>Creator checks in before each block-height deadline with proof link/hash. Proof proves signing, not delivery.</p></article>
      <article className="card"><h3>4 · Exact refund</h3><p>Missed deadline: anyone settles, receipt holder claims exact deposit from bond. Term met: no refund, support spent, creator keeps deposits + full bond.</p></article>
      <article className="card"><h3>5 · Stake for fee share</h3><p>Stake CNPY and share real protocol fees collected while staked. No APY is promised. Each stake issues a tradable stake receipt.</p></article>
      <article className="card"><h3>6 · Trade receipts</h3><p>Backing receipts and stake receipts list/buy on chain. Backing receipt pays nothing if term met; stake receipt buyer gets future rewards + unbonding rights.</p></article>
    </section>
  )

  return (
    <div className="wrap">
      <header>
        <a className="logo" href="#/">Klesmos</a>
        <nav>
          {session && <><a href="#/bonds">Bonds</a><a href="#/stake">Stake</a><a href="#/listings">Listings</a><a href="#/how">How it works</a>
          <a href="#/account">Account</a><a href="#/profile">Profile</a><a href="#/explorer">Explorer</a></>}
          <span className="heightPill">height {height ?? 'unknown'}</span>
          <span className="menuWrap">
            <button onClick={() => setMenu(!menu)}>{session ? short(session.address) : 'Wallet'} ▾</button>
            {menu && <span className="menu">
              <a href="#/account" onClick={() => setMenu(false)}>Account / wallet</a>
              <a href="#/profile" onClick={() => setMenu(false)}>My profile</a>
              {session && <button onClick={() => { setSession(null); setBalance(null); setMenu(false) }}>Lock wallet</button>}
            </span>}
          </span>
        </nav>
      </header>
      {txMsg && <p className="notice" role="status"><span>{txMsg}</span><button className="dismiss" aria-label="Dismiss notification" onClick={() => setTxMsg('')}>×</button></p>}
      {error && <p className="notice" role="alert"><span>{error}</span><button className="dismiss" aria-label="Dismiss notification" onClick={() => setError('')}>×</button></p>}

      <main>
        {!session && <>
          <section className="hero">
            <p className="eyebrow">Klesmos · missed check-in protection · fee-share staking · receipt trading</p>
            <h1>Exact refund if a bonded creator stops checking in.</h1>
            <p className="pitch">Creator locks the bond. Backers pay directly and hold a receipt. Miss the deadline, holder claims the exact deposit back. Meet the term, support is spent. Stake to share real protocol fees, trade backing and stake receipts — one product, testing CNPY denomination on Canopy.</p>
            <p className="unitNote">Amounts in CNPY (local testnet; denomination route being tested). Backing is not staking. No APY is promised.</p>
          </section>
          {accountGate}
          <h2>How Klesmos works</h2>
          {howSections}
          <p className="limits">Limits plainly: missed check-in only, proof is not delivery proof, fees are not refunded, backing receipt pays nothing if term met, CNPY denomination still being tested on the live route.</p>
        </>}
        {session && route === '#/' && <>
          <h1>Exact refund if a bonded creator stops checking in.</h1>
          <p>Creator locks a bond at least as large as the total they can accept. Backers pay the creator directly;
             if the creator misses a check-in deadline, every backer can claim their exact deposit back from the bond.
             If the creator meets the term, backers get no refund — support is spent. Testing CNPY-denominated bonds on Canopy.
             Missed check-in only: a check-in proves the key holder signed, proof link is not delivery proof. Backing is not staking.</p>
          <h2>How Klesmos works</h2>{howSections}<h2>Start here</h2>{journey}
          <p className="row"><a className="btn" href="#/bonds">See bonded creators</a>
             <a className="btn" href="#/account">{stored ? 'Unlock wallet' : 'Create wallet'}</a>
             <a className="btn" href="#/stake">Stake for fee share</a>
             <a className="btn" href="#/listings">Receipt listings</a>
             <a href="https://canopynetwork.org">Get CNPY (official Canopy site)</a></p>
          <p>Protocol fees (1% on backing, tiered fee on bonds) go to a fee pool shared by Klesmos stakers.
             No APY is promised — rewards are only real fees actually collected. Backing receipts can be traded;
             a receipt pays nothing if the term is met.</p>
          {alerts.length > 0 && <><h2>Alerts</h2><ul>{alerts.map((a,i)=><li key={i}><a href={`#/bond/${a.bondId}`}>Bond #{a.bondId}</a> — {a.kind}, deadline block {a.deadlineHeight}</li>)}</ul></>}
          <h2>Latest bonds</h2>
          {bonds === null ? <p>Loading real chain data…</p> : bonds.length === 0 ? <p>No bonds on chain yet.</p> :
            bonds.slice(-3).reverse().map(b => bondCard(b))}
        </>}

        {session && route === '#/bonds' && <>
          <h1>Bonded creators</h1>
          {bonds === null ? <p>Loading real chain data…</p> : bonds.length === 0 ? <p>No bonds on chain yet.</p> :
            [...bonds].reverse().map(b => bondCard(b))}
        </>}

        {session && detailId !== null && <>
          <h1>Bond #{detailId}</h1>
          {bonds === null ? <p>Loading real chain data…</p> : detail ? bondCard(detail, true) : <p>Bond not found on chain.</p>}
          <p><a href="#/bonds">← All bonds</a></p>
        </>}

        {session && route === '#/listings' && <>
          <h1>Receipt listings</h1><h2>Backing receipt listings</h2>
          <p>A receipt is the right to claim its refund amount from the bond <strong>only if the creator misses</strong> a
             check-in deadline. <strong>A receipt pays nothing if the term is met.</strong> Price is set by the seller;
             buying pays the seller on chain and makes you the holder. No purchase-price refund either way.</p>
          {stakingError && <p className="notice" role="alert">{stakingError}</p>}
          {listings === null ? <p>Listing data unavailable right now (offline/loading) — nothing invented.</p>
            : listings.length === 0 ? <p>No backing receipts listed for sale on chain yet.</p>
            : <ul>{listings.map(receiptRow)}</ul>}
          <h2>Stake receipt listings</h2>
          <p>A stake receipt is staked principal plus future fee-share rewards and unbonding rights.
             Seller keeps rewards already earned. Fee-share only, <strong>no APY is promised</strong>.
             Amounts in CNPY (local testnet; denomination route being tested).</p>
          {stakeListings === null ? <p>Stake listing data unavailable right now (offline/loading) — nothing invented.</p>
            : stakeListings.length === 0 ? <p>No stake receipts listed for sale on chain yet.</p>
            : <ul>{stakeListings.map(stakeReceiptRow)}</ul>}
        </>}

        {session && route === '#/stake' && <>
          <h1>Stake for fee share</h1>
          <p><strong>Fee-share only.</strong> Staking locks your balance in the Klesmos stake pool and earns a pro-rata
             share of protocol fees actually collected: 1% on each backing deposit and a tiered bond fee
             (0.5% / 0.25% / 0.1%). Nothing is minted. <strong>No APY is promised</strong> — low bond/backing volume
             means low or zero rewards. Stake does <strong>not</strong> back refunds; the creator bond alone pays refunds.
             There is no slashing. Principal risk is chain/contract risk. Backing a creator is not staking.</p>
          {stakingError && <p className="notice" role="alert">{stakingError}</p>}
          <h2>Fee pool (real chain data)</h2>
          {feePool === null ? <p>Fee pool data unavailable right now (offline/loading) — nothing invented.</p> : <>
            <ul>
              <li>Total staked: {u(feePool.pool.totalStaked)}</li>
              <li>Fees collected (fees in): {u(feePool.pool.feesIn)} · held in pool: {u(feePool.pool.held)} ·
                undistributed (collected while nobody staked): {u(feePool.pool.undistributed)}</li>
              <li>Distributed to stakers: {u(feePool.pool.distributed)} · rewards claimed: {u(feePool.pool.rewardsClaimed)}</li>
              <li>Undistributed fees were collected while nobody was staked. They are not lost: they join the next
                distribution when a new fee arrives while stakers are staked. So claimable can be 0 while the pool
                still holds undistributed fees — stake first, then the next bond/backing fee distributes them pro rata.</li>
              <li>All amounts in CNPY (local testnet; denomination route being tested).</li>
              <li>Minimum stake: {u(feePool.minStakeAmount)} · unbonding period: {feePool.unbondingBlocks} blocks
                ({approx(feePool.unbondingBlocks)} at {blockMs/1000}s/block, approximate)</li>
              <li>Fee rates: backing {(feePool.backingFeeBps / 100)}% on top of deposit · bond tier 1 {(feePool.bondFeeBps.tier1 / 100)}%,
                tier 2 {(feePool.bondFeeBps.tier2 / 100)}% (bond ≥ 100,000 and term ≥ 30,240 blocks),
                tier 3 {(feePool.bondFeeBps.tier3 / 100)}% (bond ≥ 1,000,000 and term ≥ 120,960 blocks), all rounded up</li>
            </ul></>}
          <h2>My stake</h2>
          {!session ? <p>Unlock your wallet to stake, claim fee rewards, or unstake. <a href="#/account">Go to Account</a></p> : <>
            {stakeInfo === null ? <p>Your stake data is unavailable right now (offline/loading) — nothing invented. Actions below still sign real transactions; check the result before resubmitting.</p> : <>
              <p>Staked: <strong>{u(stakeInfo.amount)}</strong>{stakeInfo.amount > 0 && <> since block {stakeInfo.sinceHeight}</>} ·
                claimable fee rewards: <strong>{u(stakeInfo.claimableRewards)}</strong> (banked {u(stakeInfo.bankedRewards)}) ·
                balance {balance ?? '…'}</p>
              <h3>Unbonding</h3>
              {stakeInfo.unbonds.length === 0 ? <p>No unbonding entries. Unstaking starts a {stakeInfo.unbondingBlocks}-block
                unbonding period ({approx(stakeInfo.unbondingBlocks)}); no rewards are earned during unbonding, then you claim the principal.</p>
                : <ul>{stakeInfo.unbonds.map(u => <li key={u.id}>Unbond #{u.id} — {u.amount}, started block {u.startedHeight},
                    matures block {u.maturityHeight}{height !== null && <> ({approx(u.maturityHeight - height)})</>} · {u.claimed ? 'claimed' : height !== null && height >= u.maturityHeight ? 'matured — claimable' : 'waiting'}</li>)}</ul>}
            </>}
            <div className="row">
              <label>Stake amount (CNPY) <input type="number" value={stakeAmt} onChange={e => setStakeAmt(+e.target.value)} /></label>
              <button disabled={busy} onClick={() => {
                if (!confirm(`Stake ${stakeAmt}? Read this first:\n\n• Minimum stake ${feePool?.minStakeAmount ?? stakeInfo?.minStakeAmount ?? 100}. Network fee ${FEE} on top, total ${stakeAmt + FEE}.\n• Fee-share only: rewards come only from real protocol fees collected. No APY is promised.\n• Unstaking takes ${feePool?.unbondingBlocks ?? stakeInfo?.unbondingBlocks ?? blocksFor(7*86400, blockMs)} blocks of unbonding with no rewards, then you claim principal.`)) return
                send('klesmos_stake', { stakerAddress: session.address, amount: stakeAmt })
              }}>Stake</button>
              <button disabled={busy || (stakeInfo !== null && stakeInfo.claimableRewards === 0)}
                onClick={() => send('claim_fee_rewards', { stakerAddress: session.address })}>
                Claim fee rewards{stakeInfo ? ` (${stakeInfo.claimableRewards})` : ''}</button>
            </div>
            <div className="row">
              <label>Unstake amount (CNPY) <input type="number" value={unstakeAmt} onChange={e => setUnstakeAmt(+e.target.value)} /></label>
              <button disabled={busy} onClick={() => {
                if (!confirm(`Begin unstaking ${unstakeAmt}? It earns no rewards during the ${feePool?.unbondingBlocks ?? stakeInfo?.unbondingBlocks ?? blocksFor(7*86400, blockMs)}-block unbonding period, then you claim it with Claim unstaked (another ${FEE} fee). This transaction also costs ${FEE}.`)) return
                send('begin_unstake', { stakerAddress: session.address, amount: unstakeAmt })
              }}>Begin unstake</button>
              <button disabled={busy || (stakeInfo !== null && !stakeInfo.unbonds.some(u => !u.claimed && height !== null && height >= u.maturityHeight))}
                onClick={() => send('claim_unstaked', { stakerAddress: session.address })}>Claim unstaked</button>
            </div>
          </>}
          {session && <><h2>My stake receipts</h2>
            <p>Each stake issues one tradable stake receipt. List it to sell your staked position;
               buyer gets future rewards + unbonding rights, you keep rewards already earned.
               Listed stake cannot unstake — cancel listing first.</p>
            {stakeReceipts === null ? <p>Stake receipt data unavailable right now — nothing invented.</p>
              : stakeReceipts.filter(r => r.holderAddress === session.address).length === 0
                ? <p>No stake receipts yet — stake above to receive one.</p>
                : <ul>{stakeReceipts.filter(r => r.holderAddress === session.address).map(stakeReceiptRow)}</ul>}</>}
          <p>Trade backing and stake receipts on <a href="#/listings">Listings</a> — a backing receipt pays nothing if the term is met.</p>
        </>}

        {session && route === '#/explorer' && <>
          <h1>Explorer</h1>
          <p>Chain / terminal status, recent blocks and transactions from real node RPC only.
             Amounts in CNPY (local testnet; denomination route being tested). Admin RPC is never exposed here.</p>
          {explorerError && <p className="notice" role="alert"><span>{explorerError}</span><button className="dismiss" aria-label="Dismiss notification" onClick={() => setExplorerError('')}>×</button></p>}
          <section className="card">
            <h2>Chain status</h2>
            {explorer === null ? <p>Status unavailable right now — nothing invented.</p> : <ul>
              <li>Build: {explorer.status.version} · height: <strong>{explorer.status.height ?? 'unknown'}</strong></li>
              <li>Node: {explorer.status.nodeUp ? 'up' : 'down'} · plugin: {explorer.status.pluginUp ? 'up' : 'down'} ·
                pending txs: {explorer.status.pendingCount ?? 'unknown'} · validators: {explorer.status.validatorCount ?? 'unknown'}</li>
              <li>Supply: {explorer.status.supply ? `${explorer.status.supply.total} total · ${explorer.status.supply.staked} staked (${UNIT})` : 'unavailable'}</li>
              <li>{explorer.status.terminalNote}</li>
            </ul>}
            <div className="row">
              <input placeholder="Search tx hash (64 hex), address (40 hex), bond id or height" value={searchQ}
                onChange={e => setSearchQ(e.target.value)} aria-label="explorer search" style={{minWidth:'min(520px,90vw)'}} />
              <button disabled={busy} onClick={doSearch}>Search</button>
            </div>
            {searchResult && <pre className="searchResult">{JSON.stringify(searchResult, null, 2)}</pre>}
          </section>
          <section className="card">
            <h2>Recent blocks</h2>
            {explorer === null || explorer.blocks.length === 0 ? <p>No blocks shown (offline or empty) — nothing invented.</p> :
              <ul>{explorer.blocks.map(b => <li key={b.hash}>Block <strong>{b.height}</strong> · hash {short(b.hash)} ·
                proposer {short(b.proposerAddress)} · events {b.eventCount} · size {b.size} bytes</li>)}</ul>}
          </section>
          <section className="card">
            <h2>Recent transactions</h2>
            {explorer === null || explorer.txs.length === 0 ? <p>No transactions yet on this chain, or explorer offline — nothing invented.</p> :
              <ul>{explorer.txs.map((t,i) => <li key={t.hash+i}>
                <strong>{t.type || 'tx'}</strong> · height {t.height} · {t.status} · hash {short(t.hash)} ·
                sender {t.sender ? short(t.sender) : 'unknown'}{t.amount !== undefined ? ` · amount ${u(t.amount)}` : ''} · fee {t.fee} CNPY
                {t.error ? ` · error: ${t.error}` : ''}
                {' '}<button disabled={busy} onClick={() => { setSearchQ(t.hash); fetch(`/api/explorer/tx?hash=${t.hash}`).then(r=>r.json()).then(setSearchResult).catch(()=>setTxMsg('Tx detail unavailable')) }}>Detail</button>
              </li>)}</ul>}
          </section>
        </>}

        {session && route === '#/how' && <>
          <h1>How it works</h1>
          {journey}
          <ol>
            <li>Creator locks bond B and publishes refund cap C, with C ≤ B. Total backing can never exceed C, so <strong>coverage is always 100%</strong> — the plugin rejects any bond that tries to raise more than its refund cap.</li>
            <li>Backers pay the creator <strong>immediately</strong>. Deposits are not escrowed; the bond is the refund source.</li>
            <li>Creator checks in before each block-height deadline, with an https proof link or hash. Proof is not delivery proof.</li>
            <li><strong>Missed deadline:</strong> anyone settles; each backer claims exactly their deposit from the bond (minus their {FEE} claim fee); creator claims the unused bond.</li>
            <li><strong>Term met:</strong> backers receive <strong>no refund and no payment</strong> — support is spent. Creator keeps deposits and gets the full bond back.</li>
          </ol>
          <h2>Fees, staking and receipt trading</h2>
          <ol>
            <li><strong>Backing fee 1%</strong> on top of each deposit (rounded up): back 20,000, pay 20,200 plus network fee; refund if missed is still exactly 20,000. The fee is not refunded.</li>
            <li><strong>Bond fee by tier</strong> on top of the bond (rounded up): 0.5%, or 0.25% for bond ≥ 100,000 with term ≥ 30,240 blocks, or 0.1% for bond ≥ 1,000,000 with term ≥ 120,960 blocks. Tier never changes refund rules.</li>
            <li>Fees go to the fee pool. <a href="#/stake">Stakers</a> share collected fees pro rata. No APY is promised; nothing is minted; stake does not back refunds. Unstaking has an unbonding period shown on the Stake page, with no rewards during it.</li>
            <li>Each backing creates a <strong>receipt</strong>. The holder at settlement claims the refund if missed; a receipt <strong>pays nothing if the term is met</strong>. Holders can list receipts and buyers pay sellers on chain — see <a href="#/listings">Listings</a>.</li>
          </ol>
          <p>Limits, plainly: missed check-in only, fees ({FEE} per transaction) are not refunded, a refund smaller than the claim fee costs more to claim than it returns,
             and CNPY denomination is still being tested on the live route.</p>
        </>}

        {session && route === '#/account' && <>
          <h1>Account / wallet</h1>
          {session ? <>
            <p>Address {session.address}</p>
            <p>Balance {balance ?? 'loading…'} {UNIT} (real chain balance). Each transaction costs {FEE} CNPY.</p>
            {status?.faucetEnabled
              ? <p className="row"><button disabled={busy} onClick={doFaucet}>Get local test funds ({status.faucetAmount ?? 200000} CNPY)</button>
                  <span>Local/dev faucet only — test funds, local testnet. No terminal needed.</span></p>
              : <p>Faucet disabled on this deployment. Fund this address before transacting.</p>}
            <button disabled={busy} onClick={() => { setSession(null); setBalance(null) }}>Lock wallet</button>
            <h2>Creator: register, then post a bond</h2>
            <div className="row">
              <input placeholder="handle" value={handle} onChange={e => setHandle(e.target.value)} />
              <button disabled={busy} onClick={() => send('register_creator', { creatorAddress: session.address, handle, profileHash: '' })}>Register creator</button>
            </div>
            <div className="row">
              <label>Bond locked (CNPY) <input type="number" value={bondAmt} onChange={e => setBondAmt(+e.target.value)} /></label>
              <label>Refund cap (CNPY, = max total backing) <input type="number" value={refundCap} onChange={e => setRefundCap(+e.target.value)} /></label>
              <label>Term (blocks, {approx(termBlocks)}) <input type="number" value={termBlocks} onChange={e => setTermBlocks(+e.target.value)} /></label>
              <label>Check-in interval (blocks, {approx(heartbeatBlocks)}) <input type="number" value={heartbeatBlocks} onChange={e => setHeartbeatBlocks(+e.target.value)} /></label>
              <span>Coverage 100% — cap must be ≤ bond; you can never accept more than the cap.</span>
            </div>
            <p>Bond fee: tier {bondTier(bondAmt, termBlocks, feePool?.bondFeeBps, blockMs).tier} at {bondTier(bondAmt, termBlocks, feePool?.bondFeeBps, blockMs).label}
              {' '}of the bond (rounded up), paid on top into the fee pool for stakers.
              Post bond {bondAmt} = bond locked {bondAmt} + fee {ceilBps(bondAmt, bondTier(bondAmt, termBlocks, feePool?.bondFeeBps, blockMs).bps)} +
              network fee {FEE} = <strong>{bondAmt + ceilBps(bondAmt, bondTier(bondAmt, termBlocks, feePool?.bondFeeBps, blockMs).bps) + FEE} total</strong>.
              Tier 2 (0.25%) needs bond ≥ 100,000 and term ≥ 30,240 blocks; tier 3 (0.1%) needs bond ≥ 1,000,000 and term ≥ 120,960 blocks.
              The fee is not refunded and tier never changes refund rules.</p>
            <div className="row">
              <button disabled={busy} onClick={() => {
                if (height === null) { setTxMsg('Current height unknown (node offline) — cannot set the term end honestly. Retry when the node is back.'); return }
                if (!Number.isInteger(termBlocks) || termBlocks <= 0 || !Number.isInteger(heartbeatBlocks) || heartbeatBlocks <= 0) { setTxMsg('Term and check-in interval must be positive whole blocks.'); return }
                const t = bondTier(bondAmt, termBlocks, feePool?.bondFeeBps, blockMs)
                const feeB = ceilBps(bondAmt, t.bps)
                if (!confirm(`Post bond ${bondAmt}? Read this first:\n\n• Bond locked ${bondAmt}, refund cap ${refundCap} (100% coverage). Term ends block ${height + termBlocks}; check in at least every ${heartbeatBlocks} blocks.\n• Bond fee tier ${t.tier} (${t.label}, rounded up): ${feeB} on top into the fee pool. Network fee ${FEE}. You pay ${bondAmt + feeB + FEE} total. The bond fee is not refunded.\n• Miss a deadline: backers claim exact deposits from the bond, you claim the unused bond. Meet the term: you keep deposits and claim the full bond back.`)) return
                send('post_bond', { creatorAddress: session.address, amount: bondAmt, refundCap, raiseCap: refundCap, termEndHeight: height + termBlocks, heartbeatInterval: heartbeatBlocks })
              }}>Post bond</button>
            </div>
            <p>Or back a creator: <a href="#/bonds">open Bonds</a>.</p>
          </> : <>
            <p>{stored ? 'Unlock your embedded wallet.' : 'Create an embedded wallet. It is generated in your browser and stored only password-encrypted on this device. The key is never sent to the API.'}</p>
            <div className="row">
              <input type="password" placeholder="wallet password (8+ chars)" value={password} onChange={e => setPassword(e.target.value)} />
              <button disabled={busy} onClick={doWallet}>{stored ? 'Unlock wallet' : 'Create wallet'}</button>
            </div>
            {stored && <p>Wallet address {stored.address}. Wrong password simply fails to unlock; nothing is sent anywhere.</p>}
          </>}
        </>}

        {session && route === '#/profile' && <>
          <h1>Profile</h1>
          {!session ? <p>Unlock your wallet to see your bonds, backing, claims and check-in record. <a href="#/account">Go to Account</a></p> : <>
            <p>{session.address} · balance {balance ?? '…'} CNPY ({UNIT})</p>
            <h2>My bonds</h2>
            {myBonds.length === 0 ? <p>No bonds posted by this wallet yet.</p> : myBonds.map(b => bondCard(b, true))}
            <h2>My backing & claims</h2>
            {myBacking.length === 0 ? <p>This wallet has not backed any bond yet.</p> :
              <ul>{myBacking.map((d, i) => <li key={i}><a href={`#/bond/${d.bondId}`}>Bond #{d.bondId}</a> — backed {d.amount}, refundable if missed {d.coveredAmount}, refund {d.claimed ? 'claimed' : 'not claimed'}</li>)}</ul>}
            <h2>My stake & fee rewards</h2>
            {stakeInfo === null ? <p>Stake data unavailable right now (offline/loading) — nothing invented. <a href="#/stake">Open Stake</a></p> : <>
              <p>Staked {u(stakeInfo.amount)} · claimable fee rewards {u(stakeInfo.claimableRewards)} (banked {u(stakeInfo.bankedRewards)}) ·
                unbonding entries {stakeInfo.unbonds.filter(u => !u.claimed).length} unclaimed
                {stakeInfo.unbonds.filter(u => !u.claimed).length > 0 && <> ({stakeInfo.unbonds.filter(u => !u.claimed).map(u => `#${u.id} ${u.amount} matures block ${u.maturityHeight}`).join('; ')})</>}.
                {' '}<a href="#/stake">Stake / claim / unstake</a> — fee-share only, no APY is promised.</p></>}
            <h2>My backing receipts & claims</h2>
            {receipts === null ? <p>Receipt data unavailable right now (offline/loading) — nothing invented.</p>
              : receipts.filter(r => r.holderAddress === session.address).length === 0
                ? <p>This wallet holds no backing receipts yet. Receipts are created when you back a bond, or bought on <a href="#/listings">Listings</a>.</p>
                : <ul>{receipts.filter(r => r.holderAddress === session.address).map(receiptRow)}</ul>}
            <p>Refund claims: if a bond settled missed, use Claim refund on that bond — the receipt holder claims.
               A receipt pays nothing if the term is met.</p>
            <h2>My stake receipts</h2>
            {stakeReceipts === null ? <p>Stake receipt data unavailable right now — nothing invented.</p>
              : stakeReceipts.filter(r => r.holderAddress === session.address).length === 0
                ? <p>No stake receipts yet. Stake on the <a href="#/stake">Stake page</a> to receive one.</p>
                : <ul>{stakeReceipts.filter(r => r.holderAddress === session.address).map(stakeReceiptRow)}</ul>}
            <h2>Check-in record</h2>
            {myBonds.length === 0 ? <p>No check-ins yet — post a bond first.</p> :
              <ul>{myBonds.map(b => <li key={b.id}>Bond #{b.id}: posted {b.postedHeight}, last check-in {b.lastHeartbeatHeight}, deadline block {deadline(b)}, last proof {b.lastProof ? <Proof p={b.lastProof} /> : 'none'}, {bondState(b)}</li>)}</ul>}
          </>}
        </>}
      </main>

      <footer>
        {VERSION} · API {status ? 'up' : 'unknown'} · node {status?.nodeUp ? 'up' : 'down/unknown'} ·
        plugin {status?.pluginUp ? 'up' : 'down/unknown'} · height {height ?? 'unknown'} ·
        100% coverage · deposits pay creator immediately · term met = no refund · fees not refunded ·
        amounts in CNPY (local testnet; denomination route being tested, mainnet not proven) · backing is not staking · staking is fee-share only, no APY promised · backing receipt pays nothing if term met · stake receipts tradable.
      </footer>
    </div>
  )
}
