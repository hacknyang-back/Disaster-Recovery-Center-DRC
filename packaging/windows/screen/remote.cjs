// TestWindowsExecutable에서 시작한다. 경로와 임시 저장소 열쇠는 표준 입력으로만 받는다.
'use strict';
const path = require('node:path');
const fs = require('node:fs');
const crypto = require('node:crypto');
const assert = require('node:assert/strict');
const { spawn, execFileSync } = require('node:child_process');
const sleep = ms => new Promise(resolve => setTimeout(resolve, ms));
const log = s => process.stdout.write(s + ' ');

async function run(cfg) {
  const { Dir: root, Old: old, Bin: bin, Engine: engine, Far: q } = cfg;
  const playwright = require(path.join(bin, 'node_modules', 'playwright-core'));
  const src = path.join(root, '자료'), repo = path.join(root, '사본'), out = path.join(root, '꺼낸 곳');
  const current = path.join(bin, 'drc.exe');
  const legacy = process.env.DRC_TEST_BASE04;
  let exe = legacy || current;
  if (legacy) assert.equal(path.resolve(legacy), path.join(bin, 'private', 'base04end03.exe'));
  const env = { ...process.env, DRC_HOME: path.join(root, 'state'), DRC_ENGINE: engine, TEMP: root, TMP: root };
  const opts = { env, windowsHide: true, cwd: root, timeout: 120000, stdio: ['ignore','pipe','ignore'] };
  const call = (name, ...args) => execFileSync(name, args, opts).toString();
  fs.mkdirSync(src); fs.mkdirSync(out);
  const first = crypto.randomBytes(4 << 20), second = Buffer.from(first);
  crypto.randomFillSync(second, 0, 1 << 20);
  const filename = '장부 & [원본].bin';
  fs.writeFileSync(path.join(src, filename), first);
  assert.match(call(old, 'version'), /0\.3\.0/);
  call(old, 'add', src);
  call(old, 'keep', repo);
  call(old, 'backup');
  log('v03');
  const launch = () => spawn(exe, ['agent'], { env, windowsHide: true, cwd: root, stdio: 'ignore' });
  let agent = launch();
  let browser;
  try {
    async function ticket() {
      for (let i=0; i<80; i++) {
        await sleep(250);
        try { return call(exe, 'ui').match(/http:\/\/127\.0\.0\.1:\d+\/#enter=[0-9a-f]+/)[0]; } catch {}
      }
      throw Error('agent');
    }
    const url = await ticket();
    browser = await playwright.chromium.launch({executablePath: path.join(bin, 'chrome-headless-shell-win64','chrome-headless-shell.exe'),
      args:['--disable-background-networking','--disable-component-update'], env});
    const page = await browser.newPage({ viewport: { width: 1230, height: 860 } });
    const faults = [];
    page.on('pageerror', () => faults.push(true));
    await page.route('**/*', r => new URL(r.request().url()).hostname === '127.0.0.1' ? r.continue() : r.abort());
    page.setDefaultTimeout(90000);
    const button = name => page.getByRole('button',{name, exact:true}).first();
    const go = name => page.evaluate(n => {location.hash = '#/' + n;},name);
    const state = () => page.evaluate(async () => (await fetch('/api/state', { headers:{'X-DRC-Key':sessionStorage.getItem('drc.key')} })).json());
    async function until(test) {
      for (let i=0; i<360; i++) {
        const s = await state();
        if (test(s)) return s;
        await sleep(500);
      }
      throw Error('timeout');
    }
    const waitJob = (kind, count) => until(s => s.done.filter(j => j.kind === kind && !j.error).length >= count && !s.jobs.some(j => j.kind === kind));
    async function restore(far, index, expected) {
      await go('restore');
      const store = page.getByLabel('어느 사본에서');
      await store.waitFor();
      if (far) {
        const loaded = page.waitForResponse(r => r.url().includes('/api/copies?') && r.url().includes(far));
        await store.selectOption(far);
        await loaded;
      }
      await page.getByRole('button',{name:'펼치기',exact:true}).nth(index).click();
      await page.getByLabel(/되살릴 곳/).first().fill(out);
      const previous = (await state()).done.filter(j => j.kind === 'restore').length;
      await button('전부 되살리기').click();
      const s = await waitJob('restore', previous + 1);
      const done = s.done.findLast(j => j.kind === 'restore');
      assert.equal(done.result.quality, 'limited');
      assert.ok(fs.readFileSync(path.join(done.result.path, filename)).equals(expected));
      await page.getByText(/내용 복원 성공.*속성 제한/).first().waitFor();
    }
    await page.goto(url);
    await page.getByText('마지막 정상 백업',{exact:true}).first().waitFor();
    await until(s=>!s.jobs.length);
    log('home');
    if (!legacy) {
      await page.getByText('백업 이후 지난 시간',{exact:true}).first().waitFor();
      await page.getByText('원격 복원 검증',{exact:true}).first().waitFor();
      const targetNode=await page.locator('.hn-server-card').first().elementHandle();
      assert.ok(targetNode);
      await button('저부하로 전환').click();
      await button('일반으로 전환').waitFor();
      await button('30분 일시정지').click();
      await button('지금 재개').click();
      await button('30분 일시정지').waitFor();
      await button('일반으로 전환').click();
      await button('저부하로 전환').waitFor();
      assert.ok(await targetNode.evaluate(el=>el.isConnected));
      await targetNode.dispose();
      log('controls');
    }
    await restore('',0,first);
    log('local03');
    await go('home');
    fs.mkdirSync(path.join(src,'새 하위 폴더'));
    fs.writeFileSync(path.join(src, filename), second);
    await button('지금 백업').click();
    await waitJob('backup',1);
    await page.getByText(/새 하위 폴더 1개/).first().waitFor();
    log('backup04');
    await go('stores');
    await page.getByLabel('저장소 회사').selectOption('other');
    await page.getByLabel('버킷 이름',{exact:true}).fill(q.Bucket);
    await page.getByText(/자세히: 주소/).first().click();
    await page.getByLabel('저장소 주소').fill('http://'+q.Endpoint);
    await page.getByLabel('지역',{exact:true}).fill(q.Region);
    await page.getByLabel('앞에 붙는 이름').fill(q.Prefix);
    await page.getByLabel(/올리기 속도 한도/).fill('1024');
    for (const [role, key] of [['올리는',q.Up],['읽기',q.Read],['잠금 지기',q.Lock]]) {
      for (const [name,value] of [['이름',key.Access],['비밀값',key.Secret]]) {
        const input = page.getByLabel(role+' 열쇠 '+name,{exact:true});
        assert.equal(await input.getAttribute('type'),'password');
        await input.fill(value);
      }
    }
    log('masked');
    await button('검사하고 시작').click();
    await until(s=>s.jobs.some(j=>j.kind==='copy'));
    await page.getByRole('progressbar').first().waitFor();
    log('progress');
    // 실제 에이전트가 전송 중에 비정상 종료한 뒤 새 프로세스에서 이어 간다.
    assert.ok((await state()).jobs.some(j => j.kind === 'copy'));
    if (legacy) {
      await waitJob('copy',1);
      log('base04-copied');
    }
    await page.goto('about:blank');
    const ended = new Promise(resolve => agent.once('exit',resolve));
    assert.ok(agent.kill());
    await ended;
    exe = current;
    agent = launch();
    await page.goto(await ticket());
    await page.getByText('마지막 정상 백업',{exact:true}).first().waitFor();
    await go('stores');
    await button('지금 복사').waitFor();
    if (legacy) {
      const far = (await state()).target.stores.find(t=>t.place==='far').id;
      await until(s=>!s.jobs.length);
      fs.renameSync(src,src+'-offline');
      fs.renameSync(repo,repo+'-offline');
      await restore(far,0,second);
      assert.equal(faults.length,0);
      log('base04-restored');
      return;
    }
    const pending = await state();
    if (!pending.jobs.some(j=>j.kind==='copy') && !pending.done.some(j=>j.kind==='copy' && !j.error)) {
      await button('지금 복사').click();
    }
    const s = await waitJob('copy',1);
    log('process-restart');
    const far = s.target.stores.find(t=>t.place==='far').id;
    const content = await page.locator('body').innerText() + JSON.stringify(s);
    for (const k of [q.Up,q.Read,q.Lock]) assert.ok(!content.includes(k.Secret) && !content.includes(k.Access));
    await button('다시 검사').click();
    await waitJob('fit',1);
    log('check');
    await until(s=>!s.jobs.length);
    fs.renameSync(src,src+'-offline');
    fs.renameSync(repo,repo+'-offline');
    await restore(far,1,first);
    log('s303');
    await go('home');
    await page.getByText('마지막 복원 검증',{exact:true}).first().waitFor();
    await page.setViewportSize({width:390,height:844});
    assert.ok(await page.evaluate(()=>document.body.scrollWidth<=innerWidth+1));
    log('mobile');
    await page.setViewportSize({width:1230,height:860});
    await restore(far,0,second);
    assert.equal(faults.length,0);
    log('s304');
    await go('home');
    await button('지금 백업').click();
    await until(s => s.done.some(j => j.kind==='backup' && j.error));
    await page.getByText(/끝내지 못함/).first().waitFor();
    log('source-offline');
    fs.renameSync(src+'-offline',src);
    fs.renameSync(repo+'-offline',repo);
    await until(s => !s.jobs.length);
    await go('stores');
    const pause = path.join(root,'pause');
    fs.writeFileSync(pause,'');
    try {
      await button('지금 복사').click();
      const blocked = await until(s=>s.jobs.some(j=>j.kind==='copy') && fs.existsSync(path.join(root,'paused')));
      log('paused');
      const before = blocked.done.filter(j=>j.kind==='backup' && !j.error).length;
      const start = Date.now();
      await go('home');
      await button('지금 백업').click();
      const copied = await waitJob('backup',before+1);
      assert.ok(copied.jobs.some(j=>j.kind==='copy'));
      log('local-while-offline-ms='+ (Date.now()-start));
    } finally {
      fs.unlinkSync(pause);
    }
    const failed = await until(s=>s.done.some(j=>j.kind==='copy' && j.error));
    await page.getByText('원격 복사 중단',{exact:true}).first().waitFor();
    log('remote-failure');
    await go('stores');
    await button('지금 복사').click();
    await waitJob('copy',failed.done.filter(j=>j.kind==='copy' && !j.error).length+1);
    await go('home');
    await page.getByText('마지막 정상 백업',{exact:true}).first().waitFor();
    await page.getByText('원격 복사 중단',{exact:true}).first().waitFor({state:'hidden'});
    assert.equal(faults.length,0);
    log('gui-resumed');
  } finally {
    await browser?.close();
    try {call(exe,'stop');} catch {}
    if (agent.exitCode === null) agent.kill();
  }
}
(async () => {
  let raw='';
  for await (const s of process.stdin) raw += s;
  await run(JSON.parse(raw));
})().catch(e => {
  // Playwright 오류에는 붙여 넣은 비밀값이나 일회용 주소가 있을 수 있다.
  log('FAILED_LINE_' + (String(e.stack).match(/remote\.cjs:(\d+)/)?.[1] || 'unknown'));
  process.exitCode=1;
});
