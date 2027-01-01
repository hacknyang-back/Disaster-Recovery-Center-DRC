// TestWindowsBinaryEndurance에서만 실행한다. 합성 접속 정보는 표준 입력으로 받는다.
'use strict';
const fs=require('node:fs'), path=require('node:path'), crypto=require('node:crypto');
const {spawn,execFileSync}=require('node:child_process');
const assert=require('node:assert/strict');
const sleep=ms=>new Promise(resolve=>setTimeout(resolve,ms));
let step='start';
async function run(cfg){
 const {Dir:root,Bin:bin,Far:q,Engine:engine,Smoke:smoke}=cfg;
 assert.ok(/^127\.0\.0\.1:\d+$/.test(q.Endpoint)&&q.Bucket==='noah-test'&&q.Prefix==='noah/test/');
 const pw=require(path.join(bin,'node_modules','playwright-core'));
 const src=path.join(root,'src'),repo=path.join(root,'local'),into=path.join(root,'out'),file=path.join(src,'합성.bin');
 const exe=path.join(bin,'drc.exe'),home=path.join(root,'state');
 const env={...process.env,DRC_ENGINE:engine,DRC_HOME:home,TEMP:root,TMP:root};
 const opts={cwd:root,env,windowsHide:true,stdio:'ignore'};
 function cli(...args){return execFileSync(exe,args,{...opts,timeout:180000,stdio:['ignore','pipe','ignore']}).toString()}
 fs.mkdirSync(src);fs.mkdirSync(into);
 fs.writeFileSync(file,crypto.randomBytes(1024));
 cli('add',src);cli('keep',repo);cli('backup');
 let agent,browser,page,cdp;
 async function close(){
   if(browser){await browser.close();browser=null}
   if(agent&&agent.exitCode===null&&agent.signalCode===null){
     const stopped=new Promise(resolve=>agent.once('exit',resolve));
     agent.kill();await stopped
   }
 }
 async function open(){
   step='agent';agent=spawn(exe,['agent'],opts);
   let url;
   for(let i=0;i<100&&!url;i++){
     await sleep(300);
     try{url=cli('ui').match(/http:\/\/127\.0\.0\.1:\d+\/#enter=[0-9a-f]+/)[0]}catch{}
   }
   assert.ok(url);
   browser=await pw.chromium.launch({executablePath:path.join(bin,'chrome-headless-shell-win64','chrome-headless-shell.exe'),args:['--disable-background-networking','--disable-component-update'],env});
   page=await browser.newPage();
   await page.route('**/*',route=>new URL(route.request().url()).hostname==='127.0.0.1'?route.continue():route.abort());
   if(smoke && !cdp){
     const probe=await browser.newPage();
     await probe.route('**/*',route=>new URL(route.request().url()).hostname==='127.0.0.1'?route.continue():route.abort());
     step='progress';
     try{await require('./progress.cjs')(probe,url)}finally{await probe.close()}
     url=cli('ui').match(/http:\/\/127\.0\.0\.1:\d+\/#enter=[0-9a-f]+/)[0];
   }
   cdp=await page.context().newCDPSession(page);
   await page.goto(url);await page.locator('.drc-answer').waitFor({timeout:90000});
 }
 const api=(p,body)=>page.evaluate(async([p,b])=>{
   const opts={headers:{'X-DRC-Key':sessionStorage.getItem('drc.key')}};
   if(b!==null){opts.method='POST';opts.body=JSON.stringify(b);opts.headers['Content-Type']='application/json'}
   const r=await fetch('/api/'+p,opts);if(!r.ok)throw Error('api');return r.json();
 },[p,body??null]);
 const until=async fn=>{const untilTime=performance.now()+240000;
   while(performance.now()<untilTime){const s=await api('state'),result=fn(s);if(result)return result;await sleep(350)}
   throw Error('timeout')
 };
 async function wait(j,fail=false){
   assert.ok(j.job);const done=await until(s=>s.done.find(x=>x.id===j.job));
   assert.equal(Boolean(done.error),fail);return done.result
 }
 const quiet=()=>until(s=>!s.jobs.length&&s);
 const control=action=>api('windows/load',{action});
 const sum=b=>crypto.createHash('sha256').update(b).digest('hex');
 const count=dir=>fs.existsSync(dir)?fs.readdirSync(dir).length:0;
 // 자연 회수 상태를 보기 위해 연속 시험 중에는 GC를 강제하지 않는다.
 const pulse=async(phase,i,extra={})=>{
   const {nodes,jsEventListeners:listeners}=await cdp.send('Memory.getDOMCounters');
   const {usedSize:heap}=await cdp.send('Runtime.getHeapUsage');
   console.log(JSON.stringify({phase,i,pid:agent.pid,tmp:count(path.join(home,'tmp')),work:count(path.join(home,'work')),
     nodes,listeners,heap,nodeHeap:process.memoryUsage().heapUsed,...extra}));
 };
 try{
   await open();let s=await quiet();const item=s.target.items[0].id;
   step='configure';
   const fit=await api('far',{endpoint:'http://'+q.Endpoint,region:q.Region,bucket:q.Bucket,prefix:q.Prefix,up:q.Up,read:q.Read,lock:q.Lock,kbps:1024});
   const store=fit.id;assert.ok(store);
   await quiet();
   const start=performance.now(),wall=Date.now();
   const rounds=smoke?2:60;
   for(let i=0;i<=rounds;i++){
     if(i>0&&!smoke){
       const delay=start+i*120000-performance.now();
       if(delay>0)await sleep(delay);
       await pulse('idle',i,{skew:Math.round(Date.now()-wall-(performance.now()-start))});
     }
     const restart=smoke?i===1:i===31||i===46;
     if(restart){await quiet();await close();await open();await quiet()}
     const b=crypto.randomBytes(2<<20);
     fs.writeFileSync(file,b);
     step='pause';
     await control(i%2?'gentle':'normal');
     await control('pause');await control('pause');
     const job=await api('backup',{item});
     assert.equal((await api('backup',{item})).job,job.job);
     assert.ok((await api('state')).jobs.some(j=>j.id===job.job&&!j.start));
     step='backup';await control('resume');await control('resume');
     const saved=await wait(job);assert.equal(saved.result,'ok');
     await quiet();
     const cancel=i%5===0, fault=smoke?i===1:i%10===2;
     if(cancel||fault){
       step=cancel?'cancel':'fault';
       const marker=path.join(root,'pause'),seen=path.join(root,'paused');
       if(fs.existsSync(seen))fs.unlinkSync(seen);
       fs.writeFileSync(marker,'');
       try{
         const j=await api('far/copy',{});
         await until(s=>s.jobs.some(x=>x.id===j.job)&&fs.existsSync(seen));
         if(cancel)await api('cancel',{job:j.job});
         else fs.unlinkSync(marker);
         await wait(j,true)
       } finally {if(fs.existsSync(marker))fs.unlinkSync(marker)}
     }
     step='copy';
     const sent=await wait(await api('far/copy',{}));
     assert.equal(sent.result,'ok');
     step='restore';
     const restored=await wait(await api('restore',{item,store,snapshot:saved.snapshot,parent:into}));
     assert.ok(restored.ok);
     assert.equal(sum(fs.readFileSync(path.join(restored.path,path.basename(file)))),sum(b));
     await quiet();
     await pulse('work',i,{cancel,fault,restart,elapsed:Math.round(performance.now()-start)});
   }
 }finally{await close()}
}
let input='';process.stdin.setEncoding('utf8');process.stdin.on('data',s=>input+=s);
process.stdin.on('end',()=>run(JSON.parse(input)).catch(()=>{console.log(JSON.stringify({failed:step}));process.exitCode=1}));
