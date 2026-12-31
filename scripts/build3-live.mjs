// Live proof build 2026-12-30.3: faucet, stake receipt trade, bond/back,
// backing receipt trade, heartbeat proof error, missed refund, fee rewards
// to stake-receipt buyer, unbond maturity, offline honest. Wallet-signed
// through public API as browser does. Local chain, unbonding 10 blocks.
import { execFileSync, execSync, spawn } from 'node:child_process';
import { writeFileSync, openSync } from 'node:fs';
import { createWallet, unlockWallet, signTx } from '../web/src/wallet.js';
const API='http://127.0.0.1:8080', WEB='http://127.0.0.1:5173';
const PW=process.env.KLESMOS_WALLET_PASSWORD, VALIDATOR=process.env.VALIDATOR_ADDR, DATA_DIR=process.env.KLESMOS_DATA_DIR;
const LIVE=process.env.HOME+'/workspace/klesmos/live';
if(!PW||!VALIDATOR||!DATA_DIR||!process.env.KLESMOS_NODE_PASSWORD) throw new Error('env missing');
const sleep=ms=>new Promise(r=>setTimeout(r,ms));
const j=async(u,o)=>{const r=await fetch(u,o);const t=await r.text();if(!r.ok)throw new Error(u+' '+r.status+' '+t);return JSON.parse(t)};
const raw=async(u,o)=>{const r=await fetch(u,o);return{status:r.status,text:await r.text()}};
const status=()=>j(API+'/api/status');
const balance=async a=>(await j(`${API}/api/account?address=${a}`)).amount??0;
const steps=[],checks={};
const record=s=>{steps.push(s);console.log(JSON.stringify(s));return s};
const eq=(g,w,l)=>{if(g!==w)throw new Error(`${l} got ${g} want ${w}`);console.log('ok',l,g);checks[l]=g};
async function waitState(hash,sender){for(let i=0;i<160;i++){const q=await j(`${API}/api/tx/status?hash=${hash}&sender=${sender}`);if(q.state!=='pending')return q;await sleep(600)}throw new Error('pending '+hash)}
async function send(session,type,msg,phase,expect='confirmed'){
 const st=await status();const tx=await signTx(session,type,msg,st.height);await sleep(3);
 const hash=await j(API+'/api/tx/submit',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(tx)});
 const q=await waitState(hash,session.address);
 const r=record({phase,type,state:q.state,hash,height:q.height,signer:session.address,signerBalanceAfter:await balance(session.address),error:q.error||null});
 if(r.state!==expect)throw new Error(`${phase} ${type} expected ${expect} got ${r.state} ${r.error}`);
 return r;
}
async function waitHeight(pred,label){for(let i=0;i<300;i++){const st=await status();if(pred(st.height))return st.height;await sleep(600)}throw new Error('wait '+label)}
async function fund(session,amount,who){
 const out=execFileSync(LIVE+'/fund',[session.address,String(amount)],{env:process.env}).toString();
 const hash=JSON.parse(out);const q=await waitState(hash,VALIDATOR);
 record({phase:'fund',type:'fund_send',who,state:q.state,hash,height:q.height,to:session.address,amount});
 eq(await balance(session.address),amount,'funded '+who);
}
async function wallet(){const w=await createWallet(PW);return unlockWallet(w.stored,PW)}
const proof={build:'klesmos build 2026-12-31.2',validator:VALIDATOR,dataDir:DATA_DIR,localUnbondingBlocks:10,productionDefaultUnbondingBlocks:30240,steps,checks};
try{
 const st0=await status();eq(st0.version,'klesmos build 2026-12-31.2','version');
 if(!st0.nodeUp||!st0.pluginUp)throw new Error('stack down');
 eq(st0.faucetEnabled,true,'faucet enabled local');
 const creator=await wallet(),backer=await wallet(),receiptBuyer=await wallet(),staker=await wallet(),stakeBuyer=await wallet();
 // browser faucet funds creator 200000
 const fr=await j(API+'/api/faucet',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({address:creator.address})});
 record({phase:'faucet',type:'faucet',state:'submitted',hash:fr.txHash,amount:fr.amount,to:creator.address,label:fr.label});
 const fq=await waitState(fr.txHash,VALIDATOR);eq(fq.state,'confirmed','faucet confirmed');
 eq(await balance(creator.address),200000,'creator faucet balance');
 await fund(backer,100000,'backer');await fund(receiptBuyer,100000,'receiptBuyer');
 await fund(staker,100000,'staker');await fund(stakeBuyer,100000,'stakeBuyer');
 // stake + stake receipt trade
 await send(staker,'klesmos_stake',{stakerAddress:staker.address,amount:50000},'stake');
 let srs=(await j(API+'/api/stake-receipts?address='+staker.address)).stakeReceipts;
 eq(srs.length,1,'stake receipt issued');eq(srs[0].amount,50000,'stake receipt amount');
 await send(staker,'list_stake_receipt',{holderAddress:staker.address,stakeReceiptId:1,price:48000},'stake-list');
 await send(staker,'begin_unstake',{stakerAddress:staker.address,amount:1},'listed-unstake-rejected','failed');
 await send(stakeBuyer,'buy_stake_receipt',{buyerAddress:stakeBuyer.address,stakeReceiptId:1},'stake-buy');
 srs=(await j(API+'/api/stake-receipts')).stakeReceipts;
 eq(srs[0].holderAddress,stakeBuyer.address,'stake receipt holder buyer');
 // bond + back (fees 300+200 to sole staker = stakeBuyer)
 await send(creator,'register_creator',{creatorAddress:creator.address,handle:'fidelis',profileHash:''},'register');
 const st1=await status();
 await send(creator,'post_bond',{creatorAddress:creator.address,amount:60000,refundCap:50000,raiseCap:50000,termEndHeight:st1.height+60,heartbeatInterval:10},'post-bond');
 await send(backer,'back',{backerAddress:backer.address,bondId:1,amount:20000},'back');
 const pool=await j(API+'/api/fee-pool');eq(pool.pool.feesIn,500,'fees in 500');eq(pool.pool.totalStaked,50000,'total staked');
 eq((await j(API+'/api/stake?address='+stakeBuyer.address)).claimableRewards,500,'stake buyer rewards 500');
 eq((await j(API+'/api/stake?address='+staker.address)).claimableRewards,0,'stake seller rewards 0');
 // backing receipt trade
 await send(backer,'list_backing_receipt',{holderAddress:backer.address,receiptId:1,price:15000},'receipt-list');
 await send(receiptBuyer,'buy_backing_receipt',{buyerAddress:receiptBuyer.address,receiptId:1},'receipt-buy');
 // heartbeat empty proof rejected naming proof
 const hb=await send(creator,'heartbeat',{creatorAddress:creator.address,bondId:1,proof:''},'heartbeat-empty-proof','failed');
 if(!/proof is required/i.test(hb.error||''))throw new Error('heartbeat error does not name proof: '+hb.error);
 checks.heartbeatProofError=hb.error;
 // miss deadline, settle, refund holder, seller rejected, bond back
 const bond=(await j(API+'/api/bonds/1')).bond;const deadline=bond.lastHeartbeatHeight+bond.heartbeatInterval;
 await waitHeight(h=>h>deadline,'miss deadline');
 await send(receiptBuyer,'settle',{callerAddress:receiptBuyer.address,bondId:1},'settle-missed');
 const rbBefore=await balance(receiptBuyer.address);
 await send(receiptBuyer,'claim_refund',{backerAddress:receiptBuyer.address,bondId:1},'claim-refund-holder');
 eq(await balance(receiptBuyer.address),rbBefore+20000-10000,'exact refund minus fee');
 await send(backer,'claim_refund',{backerAddress:backer.address,bondId:1},'claim-refund-seller','failed');
 await send(creator,'claim_bond_back',{creatorAddress:creator.address,bondId:1},'claim-bond-back');
 // stake buyer rewards + unbond
 const sbBefore=await balance(stakeBuyer.address);
 await send(stakeBuyer,'claim_fee_rewards',{stakerAddress:stakeBuyer.address},'claim-fee-rewards-buyer');
 eq(await balance(stakeBuyer.address),sbBefore+500-10000,'fee rewards exact 500 minus fee');
 await send(staker,'claim_fee_rewards',{stakerAddress:staker.address},'claim-fee-rewards-seller','failed');
 const bu=await send(stakeBuyer,'begin_unstake',{stakerAddress:stakeBuyer.address,amount:50000},'begin-unstake-buyer');
 await send(stakeBuyer,'claim_unstaked',{stakerAddress:stakeBuyer.address},'claim-unstaked-early','failed');
 await waitHeight(h=>h>=bu.height+10,'unbond maturity');
 const sb2=await balance(stakeBuyer.address);
 await send(stakeBuyer,'claim_unstaked',{stakerAddress:stakeBuyer.address},'claim-unstaked-mature');
 eq(await balance(stakeBuyer.address),sb2+50000-10000,'principal exact minus fee');
 srs=(await j(API+'/api/stake-receipts')).stakeReceipts;eq(srs[0].status,2,'stake receipt claimed status');
 // explorer shows real proof txs
 const exStatus=await j(API+'/api/explorer/status');eq(exStatus.nodeUp,true,'explorer nodeUp');
 const exBlocks=await j(API+'/api/explorer/blocks?limit=5');if(!exBlocks.blocks.length)throw new Error('explorer blocks empty');checks.explorerBlocks=exBlocks.blocks.length;
 const exTxs=await j(API+'/api/explorer/txs?limit=25');
 const proofHashes=new Set(steps.filter(x=>x.hash).map(x=>x.hash));
 const shown=exTxs.txs.filter(t=>proofHashes.has(t.hash));
 if(shown.length<5)throw new Error('explorer txs missing proof hashes '+shown.length+'/'+exTxs.txs.length);
 checks.explorerTxsShown=exTxs.txs.length;checks.explorerProofHashesShown=shown.length;
 const someHash=shown[0].hash;
 const exTx=await j(API+'/api/explorer/tx?hash='+someHash);eq(exTx.tx.hash,someHash,'explorer tx detail hash');
 const exSearch=await j(API+'/api/explorer/search?q='+creator.address);eq(exSearch.kind,'address','explorer search address');
 const exBond=await j(API+'/api/explorer/search?q=1');eq(exBond.kind,'bondOrHeight','explorer search bond');
 if(!exBond.bond)throw new Error('explorer bond search empty');
 // admin/unsigned/web
 eq((await raw(API+'/api/admin/keystore-get')).status,404,'admin proxy 404');
 eq((await raw(API+'/api/tx/submit',{method:'POST',headers:{'Content-Type':'application/json'},body:'{}'})).status,400,'unsigned 400');
 eq((await raw(WEB+'/')).status,200,'web 200');
 // offline honest: kill node+plugin, api/web stay
 execSync(`pkill -f 'canop[y] start --data-dir ${DATA_DIR}' || true`);execSync(`sleep 2; pkill -f 'go-plugi[n]' || true`);await sleep(2500);
 const off=await status();eq(off.nodeUp,false,'offline nodeUp false');eq(off.height,null,'offline height null');
 eq((await raw(API+'/api/bonds')).status,502,'offline bonds 502');
 eq((await raw(API+'/api/explorer/blocks')).status,502,'offline explorer blocks 502');
 eq((await raw(WEB+'/')).status,200,'offline web 200');
 // restart node resume
 const log=openSync(LIVE+'/logs/canopy-build3.log','a');
 const p=spawn('./canopy',['start','--data-dir',DATA_DIR,'--password',process.env.KLESMOS_NODE_PASSWORD,'--nickname','klesmos-validator'],
  {cwd:LIVE,env:{...process.env,KLESMOS_UNBONDING_BLOCKS:'10',HOME:LIVE+'/home',CANOPY_DATA_DIR:DATA_DIR,CANOPY_PLUGIN_HOME:DATA_DIR+'/plugin/go',PATH:DATA_DIR+'/plugin/go:'+process.env.PATH},detached:true,stdio:['ignore',log,log]});p.unref();
 for(let i=0;i<120;i++){try{const st=await status();if(st.nodeUp&&st.pluginUp){checks.restartHeight=st.height;break}}catch{}await sleep(1000)}
 if(!checks.restartHeight)throw new Error('restart failed');
 proof.finalStatus=await status();proof.finalFeePool=await j(API+'/api/fee-pool');
 proof.balances={creator:await balance(creator.address),backer:await balance(backer.address),receiptBuyer:await balance(receiptBuyer.address),staker:await balance(staker.address),stakeBuyer:await balance(stakeBuyer.address),validator:await balance(VALIDATOR)};
 writeFileSync(LIVE+'/build3-proof-2026-12-30.json',JSON.stringify(proof,null,2));
 console.log('BUILD3 LIVE PROOF PASS',JSON.stringify(proof.balances),JSON.stringify(checks));
}catch(e){proof.error=String(e.message||e);writeFileSync(LIVE+'/build3-proof-2026-12-30.json',JSON.stringify(proof,null,2));console.error(e);process.exit(1)}
