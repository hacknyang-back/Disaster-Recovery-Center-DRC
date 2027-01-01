// 합성 작업의 양만 바꾸고 실제 화면의 갱신 함수를 반복 호출한다.
'use strict';
const assert = require('node:assert/strict');
module.exports = async function check(page, url) {
  await page.addInitScript(() => {
    const start = window.setInterval;
    window.setInterval = function (fn, delay, ...args) {
      if (delay !== 1500) return start.call(window, fn, delay, ...args);
      window.tick = async () => {
        fn();
        await new Promise(resolve => setTimeout(resolve, 0));
      };
      return 0;
    };
    const request = window.fetch.bind(window);
    window.fetch = async (path, opts) => {
      if (path !== '/api/state') return request(path,opts);
      if (!window.snapshot) window.snapshot = await (await request(path,opts)).json();
      return {ok:true, status:200, json:async () => structuredClone(window.snapshot)};
    };
  });
  await page.goto(url);
  await page.locator('.drc-answer').waitFor();
  const cdp = await page.context().newCDPSession(page);
  const stats = async () => {
    await cdp.send('HeapProfiler.collectGarbage');
    const {nodes,jsEventListeners} = await cdp.send('Memory.getDOMCounters');
    const {usedSize} = await cdp.send('Runtime.getHeapUsage');
    return {nodes,jsEventListeners,usedSize};
  };
  await page.evaluate(async () => {
    window.snapshot.jobs = [{id:'test', kind:'backup', step:'합성 시험', start:window.snapshot.now, done:0,total:100}];
    for(let i=0;i<6;i++)await window.tick();
  });
  const before = await stats();
  const result = await page.evaluate(async () => {
    let home=0, bars=0, wrong=0;
    const answer = () => document.querySelector('.drc-answer');
    const bar = () => document.querySelector('[role=progressbar][aria-label="합성 시험"]');
    for(let i=1;i<=100;i++){
      window.snapshot.jobs[0].done=i;
      const a=answer();
      await window.tick();
      if(a!==answer())home++;
      const b=bar();
      if(b?.getAttribute('aria-valuenow')!==String(i))wrong++;
      await window.tick();
      if(b!==bar())bars++;
    }
    window.snapshot.jobs=[];
    await window.tick();
    return {home,bars,wrong,stale:!!bar()};
  });
  console.log(JSON.stringify({phase:'probe',before,after:await stats(),result}));
  assert.deepEqual(result,{home:0,bars:0,wrong:0,stale:false});
};
