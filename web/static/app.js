// 노아의 화면. 모든 글자는 HN.h로 넣어서 HTML로 해석되지 않는다. 판정은 서버가 증거에서 계산한 것을 그대로 보인다.
(() => {
'use strict';
const { h, icon } = HN, KEY = 'drc.key';
let key = '', state = null, shell = null, view = null, at = null, page = null, dead = false;

// ── 서버
async function call(method, path, body) {
  const r = await fetch(path, { method, headers: { 'X-DRC-Key': key, ...(body ? { 'Content-Type': 'application/json' } : {}) }, body: body ? JSON.stringify(body) : undefined });
  const v = await r.json().catch(() => ({ error: '답을 읽지 못했습니다' }));
  if (!r.ok) { if (r.status === 401) locked(v.error); throw Object.assign(new Error(v.error || '안 됐습니다'), { detail: v.detail }); }
  return v;
}
const get = p => call('GET', p), post = (p, b = {}) => call('POST', p, b), q = o => new URLSearchParams(Object.entries(o).filter(([, v]) => v)).toString();

// ── 글자
const two = n => String(n).padStart(2, '0');
const kst = t => new Date(new Date(t).getTime() + 9 * 3600e3);
const day = t => { const d = kst(t); return `${d.getUTCMonth() + 1}월 ${d.getUTCDate()}일`; };
const when = t => { if (!t) return '-'; const d = kst(t); return `${d.getUTCFullYear()}-${two(d.getUTCMonth() + 1)}-${two(d.getUTCDate())} ${two(d.getUTCHours())}:${two(d.getUTCMinutes())}`; };
const size = n => { const u = ['B', 'KB', 'MB', 'GB', 'TB']; let i = 0; while (n >= 1024 && i < 4) { n /= 1024; i++; } return `${i && n < 10 ? n.toFixed(1) : Math.round(n)} ${u[i]}`; };
const num = n => Number(n || 0).toLocaleString('ko');
const span = s => { s = Math.max(0, Math.round(s)); return s < 60 ? `${s}초` : s < 3600 ? `${Math.floor(s / 60)}분${s % 60 ? ` ${s % 60}초` : ''}` : `${Math.floor(s / 3600)}시간${Math.floor(s / 60) % 60 ? ` ${Math.floor(s / 60) % 60}분` : ''}`; };
// 글 방향을 뒤집는 글자로 이름을 속이지 못하게 보이게 바꾼다
const plain = s => String(s ?? '').replace(/[\u0000-\u001f\u007f\u200e\u200f\u202a-\u202e\u2066-\u2069]/g, c => `‹${c.codePointAt(0).toString(16)}›`);
const MARK = { green: 'check', yellow: 'alert', red: 'close', gray: 'info' }, BADGE = { green: 'ok', yellow: 'warn', red: 'err', gray: '' };
const badge = (color, word) => h(`span.hn-badge${BADGE[color] ? '.' + BADGE[color] : ''}`, icon(MARK[color] || 'info'), ' ' + word);
const AXIS = { ok: 'green', met: 'green', late: 'yellow', over: 'yellow', cannot: 'yellow', bad: 'red', none: 'gray', unknown: 'gray', unset: 'gray' };
const PLACE = { office: '가까운 사본', far: '다른 장소 사본' };
const itemOf = id => state.target.items.find(i => i.id === id), label = it => plain(it ? it.name || it.scope.path || it.id : '없앤 항목');
const office = () => state.target.stores.find(s => s.place === 'office');

// ── 부품
const head = (title, help, ...rest) => h('header.hn-page-head', h('div', h('h1.hn-h1', title), help ? h('p.hn-lead', help) : null), ...rest);
const panel = (title, ...body) => h('section.hn-panel', title ? h('div.hn-panel-head', h('h2', title)) : null, h('div.hn-panel-body', h('div.drc-stack', ...body)));
const ask = id => h('a.hn-btn.ghost', { href: '#/learn/' + id, title: '설명 보기', 'aria-label': '이것이 무엇인지 설명 보기' }, '?');
function button(text, run, cls = '') {
  const b = h('button.hn-btn' + cls, { type: 'button' }, text);
  b.addEventListener('click', async () => { b.disabled = true; try { await run(); } catch (e) { fail(text, e); } finally { b.disabled = false; } });
  return b;
}
const out = h('div', { 'aria-live': 'polite' });
const tell = (...n) => { out.replaceChildren(...n); if (n.length) out.scrollIntoView({ block: 'nearest' }); };
const fail = (title, e) => tell(HN.result({ status: 'failed', title, reason: plain(e.message + (e.detail ? ` (자세히: ${String(e.detail).slice(0, 600)})` : '')) }));
/** 모두 같을 때만 초록, 다르면 빨강, 나머지는 노랑 */
const told = (res, title, text) => tell(HN.result(res === 'ok' ? { status: 'success', title, observed: text } : { status: res === 'mismatch' ? 'failed' : 'unverified', title, reason: text }));
const good = (title, observed) => tell(HN.result({ status: 'success', title, observed }));
const field = (name, input, note) => h('label.drc-label', name, input, note ? h('span.drc-note', note) : null);
const input = (value = '', o = {}) => { const e = h('input.hn-input', { type: 'text', autocomplete: 'off', spellcheck: 'false', ...o }); e.value = value; return e; };
const choice = (value, list) => { const e = h('select.hn-input', list.map(([v, t]) => h('option', { value: v }, t))); if (!list.some(([v]) => String(v) === String(value))) e.append(h('option', { value }, String(value).replace(/^daily@(\d\d:\d\d)$/, '날마다 $1').replace(/^every@(\d+)$/, '$1분마다'))); e.value = value; return e; };

/** 폴더 고르기: 직접 적거나 목록에서 고른다 */
function folderInput(value, placeholder) {
  const text = input(value, { placeholder, class: 'drc-path' }), list = h('div.drc-pick', { hidden: true, role: 'group', 'aria-label': '폴더 목록' });
  const open = async p => {
    const d = await get('/api/dirs?' + q({ path: p }));
    text.value = d.at; list.hidden = false;
    list.replaceChildren(...(d.up !== d.at ? [h('button', { type: 'button', onclick: () => open(d.up).catch(e => fail('폴더 열기', e)) }, icon('logout'), '윗폴더로')] : []),
      ...d.dirs.map(n => h('button', { type: 'button', onclick: () => open(d.at.replace(/\/$/, '') + '/' + n).catch(e => fail('폴더 열기', e)) }, icon('box'), plain(n))));
    if (!d.dirs.length) list.append(h('p.drc-note.drc-pad', '안에 폴더가 없습니다. 이 폴더를 쓰면 됩니다.'));
  };
  const el = h('div.drc-stack', h('div.drc-row', h('div.grow', text), button('폴더 고르기', () => open(text.value.trim()))), list);
  return { el, get value() { return text.value.trim(); }, focus: () => text.focus() };
}

const JOB = { backup: '백업', drill: '되살려 보기', restore: '되살리기', read_part: '저장한 자료 읽어 보기', copy: '다른 장소로 보내기', lock: '잠금 늘리기', fit: '다른 장소 검사', exercise: '재해 훈련: 되살리기' };
function progress() {
  const on = state.jobs.filter(j => j.start), rest = state.jobs.length - on.length; // 다른 장소로 보내는 일은 백업과 나란히 돈다
  if (!state.jobs.length) return null;
  return h('section.hn-panel', h('div.hn-panel-body', h('div.drc-stack', on.map(j => { const pct = j.total > 0 ? Math.min(100, Math.floor(j.done * 100 / j.total)) : null, amount = j.step === '파일과 폴더의 속성을 확인합니다' ? n => num(n) + '개' : j.kind === 'lock' ? n => `조각 ${num(n)}개` : size;
    return h('div.drc-stack', h('div.drc-row', h('strong.grow', `${JOB[j.kind] || j.kind}${j.item ? ' · ' + label(itemOf(j.item)) : ''}: ${plain(j.step)}`), button('멈추기', () => post('/api/cancel', { job: j.id }).then(refresh))),
      j.detail?.startsWith('복원 ') ? h('p.drc-note', plain(j.detail)) : null,
      pct == null ? h('p.drc-note', j.done > 0 ? `${amount(j.done)} 했습니다` : '하고 있습니다') : h('div', { role: 'progressbar', 'aria-valuenow': String(pct), 'aria-valuemin': '0', 'aria-valuemax': '100', 'aria-label': j.step }, h('div.drc-bar', h('i', { style: `width:${pct}%` })), h('p.drc-note', `${amount(j.done)} / ${amount(j.total)} (${pct}%)`))); }),
    rest > 0 ? h('p.drc-note', `기다리는 일 ${rest}개${state.load?.until ? " · 일시정지 중입니다. 지금 재개하거나 자동 재개 시각까지 기다리세요." : ""}`) : null)));
}
/** 시킨 일이 끝날 때까지 기다렸다가 결과를 알린다 */
async function follow(j, title, done) {
  await refresh();
  for (;;) {
    const r = await get('/api/wait?' + q({ job: j.job }));
    if (!r.end) continue;
    await refresh();
    if (r.error) throw Object.assign(new Error(r.error), { detail: r.detail });
    return done ? done(r) : good(title, '끝났습니다');
  }
}
const backupNow = it => post('/api/backup', { item: it.id }).then(j => follow(j, '백업', r => told(r.result.result === 'ok' && (it.scope?.exclude?.length || it.scope?.volatile?.length || r.result.sudden_change) ? 'partial' : r.result.result, '백업', `${when(r.result.as_of)} 사본, ${it.kind === 'folder' ? `파일 ${num(r.result.files)}개` : size(r.result.bytes)}. ${r.result.result === 'ok' ? '' : '비교하지 못할 것이 있습니다. '}되살려 보기 전에는 "모름"입니다`)));
const drillNow = (it, store, snapshot, past) => post('/api/drill', { item: it.id, store, snapshot, ...(past ? { at: past } : {}) }).then(j => follow(j, '되살려 보기', r => { const f = r.result.files, m = r.result.db || {}; told(r.result.result === 'ok' && (r.result.range?.exclude?.length || f?.volatile || f?.meta_diff) ? 'partial' : r.result.result, '되살려 보기', `${f ? `파일 ${num(f.total)}개 가운데 ${num(f.hash_equal)}개` : `표 ${num(m.tables)}개 가운데 ${num(m.content_equal)}개`}의 내용이 원본 기록과 같음. ${span(r.result.seconds.total)} 걸림`); }));

// ── 처음 시작
function hello(box) {
  const what = folderInput('', '예: /home/me/문서'), where = folderInput('', '예: /media/me/외장디스크/노아'), more = h('p.drc-note', '보관할 곳은 비어 있는 폴더이거나 아직 없는 폴더여야 합니다. 노아가 만듭니다. 원본과 다른 디스크가 좋습니다.');
  const start = button('시작', async () => {
    if (!what.value) { what.focus(); throw new Error('지킬 폴더를 골라 주세요'); }
    if (!where.value) { where.focus(); throw new Error('보관할 곳을 골라 주세요'); }
    const j = await post('/api/setup', { folder: what.value, store: where.value });
    await refresh(); location.hash = '#/home'; show(at);
    await follow(j, '첫 백업', r => told(r.result.result, '첫 백업', r.result.result === 'ok' ? '끝났습니다. 이제 되살려 보고 원본과 견줍니다' : '끝났지만 담지 못했거나 도중에 바뀐 파일이 있습니다. 이제 되살려 보고 원본과 견줍니다'));
  }, '.primary');
  box.append(h('div.drc-hello', h('div.top', h('img.face', { src: '/img/noah.webp', alt: '노아: 선장 모자를 쓰고 방주를 든 고양이', width: '120', height: '120' }), h('div', h('h1.hn-h1', '안녕하세요, 노아입니다'), h('p.hn-lead', '자료를 백업하고, 정말 되살아나는지 되살려 봅니다. 둘만 고르면 시작합니다.'))), out,
    h('section.hn-panel', h('div.hn-panel-body', h('div.drc-stack', h('h2', { class: 'drc-row' }, h('span', h('span.drc-num', '1'), '무엇을 지킬까요?')), what.el))),
    h('section.hn-panel', h('div.hn-panel-body', h('div.drc-stack', h('h2', { class: 'drc-row' }, h('span', h('span.drc-num', '2'), '어디에 둘까요?')), where.el, more))),
    h('div.drc-row', start, h('span.drc-note', '날마다 새벽 2시에 백업합니다. 나중에 바꿀 수 있습니다.')),
    h('details', h('summary', '자세히'), h('div.drc-note.drc-stack', h('p', '사본은 노아가 만든 암호로 잠급니다. 시작한 뒤에 복구 종이를 인쇄하세요. 이 컴퓨터가 고장 나면 그 종이가 있어야 열 수 있습니다.'), h('p', '원본은 읽기만 합니다. 되살릴 때도 새 폴더에만 씁니다.'), h('p', '첫 백업이 끝나면 저절로 한 번 되살려 보고 견줍니다.')))));
}

// ── 첫 화면
const ACT = { add_far: '#/stores', paper: '#/paper', lock: '#/stores', goal: '#/items', add_item: '#/items' };
function backupControls() {
  const m = state.load;
  if (!m) return null;
  const choose = async action => {
    await post('/api/windows/load', { action });
    await refresh(false); show(at);
  };
  return h('section.hn-panel.drc-pad', h('div.drc-row',
    h('strong.grow', m.until ? '다음 백업과 전송 대기 중' : m.gentle ? '저부하 백업' : '일반 백업'),
    button(m.gentle ? '일반으로 전환' : '저부하로 전환', () => choose(m.gentle ? 'normal' : 'gentle')),
    button(m.until ? '지금 재개' : '30분 일시정지', () => choose(m.until ? 'resume' : 'pause'))),
    m.until ? h('p', when(m.until) + '부터 자동 재개합니다. 일꾼을 다시 켜도 재개합니다.') : null,
    h('p.drc-note', '진행 중인 작업은 마칩니다. 다음 백업과 복사부터 적용하며 복원과 잠금 연장은 계속합니다.'),
    m.gentle ? h('p.drc-note', '해시와 전송을 각각 한 줄로 처리합니다. 전송은 초당 최대 4 MiB이며 더 낮게 정한 한도를 지킵니다. 완료가 늦어질 수 있습니다.') : null);
}
function answer(v) {
  const lag = Object.values(state.protection || {}).some(f => f.lag);
  const a = lag && v.answer.color === 'green' ? { ...v.answer, color: 'yellow', word: '원격 사본 확인 필요',
    reasons: ['최근 로컬 사본을 다른 장소에 보냈다는 기록이 없습니다.', ...(v.answer.reasons || [])],
    next: { code: 'add_far', text: '원격 복사 확인하기' } } : v.answer;
  const n = a.next, it = n.item && itemOf(n.item);
  let act = null;
  if (n.code === 'drill' && it) act = button(n.text, () => drillNow(it, n.store), '.primary');
  else if (n.code === 'backup' && it) act = button(n.text, () => backupNow(it), '.primary');
  else if (n.code === 'reset_records') act = h('p.drc-note', '아래에서 기록장을 새로 시작하세요');
  else if (ACT[n.code]) act = h('a.hn-btn.primary', { href: ACT[n.code] }, plain(n.text));
  else if (n.code === 'see') act = h('p.drc-note', '아래에서 까닭을 보세요');
  return h('section.hn-panel.drc-answer', h('div.drc-row', h('h2.grow', '사무실이 통째로 사라져도 살릴 수 있나?'), ask('place')),
    h('p.word.drc-tone-' + a.color, icon(MARK[a.color]), h('span', plain(a.word))),
    h('ul', (a.reasons || []).map(r => h('li', plain(r)))), act ? h('div.drc-row', act) : null);
}
function cell(c, withItem) {
  const it = itemOf(c.item), p = c.proven, names = r => (r.names || []).length ? h('details', h('summary', `이름 ${r.names.length}개 보기`), h('ul.drc-plain', r.names.map(n => h('li.drc-path', plain(n))))) : null;
  const axes = [['백업', c.on_time], ['잃는 시간', c.rpo], ['걸리는 시간', c.rto]];
  if (c.place === 'far') axes.splice(1, 0, ['잠금', state.verdict.locks[c.store]]);
  return h('div.drc-cell', h('div.drc-row', h('strong.grow', withItem ? label(it) + ' · ' + PLACE[c.place] : PLACE[c.place]), badge(c.color, c.state === 'proven' ? '되살려 봤음' : c.word)),
    p ? h('p.drc-note', `${when(p.as_of)} 사본을 ${when(p.tested_at)}에 되살려 봤습니다. ${span(p.seconds)} 걸렸습니다.${c.untested > 0 ? ` 새 사본 ${c.untested}개는 아직 되살려 보지 않았습니다.` : ''}`) : c.newest ? h('p.drc-note', `가장 새 사본: ${when(c.newest.as_of)}`) : null,
    h('ul.drc-plain', (c.reasons || []).map(r => h('li', h('span', plain(r.text)), names(r)))),
    (c.declared || []).length ? h('ul.drc-plain.drc-note', c.declared.map(d => h('li', '· ' + plain(d)))) : null,
    h('dl.drc-axes', axes.filter(([, a]) => a).flatMap(([k, a]) => [h('dt', k), h('dd', plain(a.text), a.fix && AXIS[a.state] !== 'green' ? h('span.drc-note', ' → ' + plain(a.fix)) : null)])));
}
// Windows가 백업할 때 기록한 범위다. 화면을 열 때 원본 폴더를 훑지 않는다.
function protection(it, v) {
  const f = state.protection?.[it.id];
  if (!f) return null;
  const r = f.last, latest = r?.start || r?.end || r?.as_of;
  const verified = v.cells.filter(c => c.item === it.id && c.proven).map(c => c.proven).sort((a,b) => Date.parse(b.tested_at) - Date.parse(a.tested_at))[0];
  const since = t => {
    const elapsed = (Date.parse(state.now) - Date.parse(t)) / 1000;
    if (!Number.isFinite(elapsed) || elapsed < 0) return '시계를 확인하세요';
    return elapsed < 60 ? '방금' : elapsed < 86400 ? span(Math.floor(elapsed / 60) * 60) + ' 전' : num(Math.floor(elapsed / 86400)) + '일 전';
  };
  const names = (title, p) => !p?.count ? null : h('details',
    h('summary', title + ' ' + num(p.count) + '개'),
    h('ul.drc-plain', (p.sample || []).map(n => h('li.drc-path', plain(n)))),
    p.count > (p.sample?.length || 0) ? h('p.drc-note', '일부 이름만 표시합니다.') : null);
  const causes = { file_unreadable: '읽지 못함', file_changing: '백업 중 바뀜', file_special: '지원하지 않는 파일이나 링크', file_bad_name: '담지 못한 이름', db_folder: '사용 중인 DB 폴더', must_missing: '필수 자료 없음' };
  const issues = (r?.problems || []).filter(p => causes[p.code]);
  const far = state.target.stores.find(s => s.place === 'far');
  const remoteProof = far && v.cells.find(c => c.item === it.id && c.store === far.id)?.proven;
  const lock = far && v.locks?.[far.id];
  const copy = far && state.done.findLast(j => j.kind === 'copy' && j.store === far.id);
  const scoped = r?.scope?.exclude?.length || r?.scope?.volatile?.length;
  const last = !r ? '기록 없음' : r.result === 'partial' ? '일부 누락 또는 확인 필요' :
    r.result !== 'ok' ? '끝내지 못함' : r.sudden_change ? '큰 변화 확인 필요' : scoped ? '정한 범위만 백업' : '백업 완료';
  return h('div.drc-stack',
    h('p.drc-path', '보호 중인 폴더 · ', plain(it.scope.path)),
    h('dl.drc-axes', h('dt', '마지막 백업 시도'), h('dd', latest ? when(latest) + ' · ' + last : last),
      h('dt', '마지막 정상 백업'), h('dd', f.good ? when(f.good) + ' (' + since(f.good) + ')' + (f.prior_scope ? ' · 이전 범위' : '') : '아직 없음'),
      h('dt', '백업 이후 지난 시간'), h('dd', f.good ? since(f.good).replace(/ 전$/, '') + ' · 그 뒤의 변경은 잃을 수 있습니다' : '정상 사본이 없어 계산할 수 없습니다'),
      h('dt', '정상 원격 사본'), h('dd', !far ? '설정 안 함' : f.remote ? when(f.remote) + ' 자료 · ' + since(f.remote) : '확인할 수 없음'),
      h('dt', '원격 전송 완료'), h('dd', f.sent ? when(f.sent) : '정상 사본 전송 기록 없음'),
      h('dt', '원격 잠금'), h('dd', lock?.text || (far ? '확인할 수 없음' : '설정 안 함')),
      h('dt', '원격 복원 검증'), h('dd', remoteProof ? when(remoteProof.tested_at) + ' · ' + when(remoteProof.as_of) + ' 사본' : '검증 기록 없음'),
      h('dt', '복구 준비'), h('dd', v.paper?.text || '복구 종이 확인 필요'),
      h('dt', '마지막 복원 검증'), h('dd', verified ? when(verified.tested_at) + ' 검사 · ' + when(verified.as_of) + (verified.store === far?.id ? ' 원격 사본' : ' 로컬 사본') : '실제로 복원해 비교한 기록이 없습니다')),
    h('p.drc-note', '마지막 정상 백업은 로컬 기준입니다. 백업을 마치고 원격에 보낸 뒤에도 복원 검증은 따로 해야 합니다.'),
    !f.good || r?.result !== 'ok' ? h('p', h('strong', '먼저 할 일 '), !r ? '보호할 폴더가 맞는지 확인하고 지금 백업을 누르세요.' : '아래의 누락과 실패 원인을 확인하고 지금 백업을 다시 누르세요.') :
    !verified || Date.parse(verified.as_of) < Date.parse(f.good) ? h('p', '최근 정상 사본을 확인하려면 아래에서 되살려 보기를 실행하세요.') : null,
    f.lag ? h('p', badge('yellow', '원격 사본이 뒤처졌습니다'), ' ', h('a', { href: '#/stores' }, '연결 확인 후 지금 복사')) : null,
    f.previous_bytes >= 1048576 && r?.snapshot && (r.bytes || 0) < f.previous_bytes / 2 ? h('p', '파일 용량이 절반 미만으로 줄었습니다. 올바른 폴더인지 확인하세요.') : null,
    (r?.sudden_change || r?.result === 'partial') && f.good ? h('p', h('a', {href:'#/restore'}, '되살리기에서 ' + when(f.good) + ' 정상 사본을 찾아 새 폴더에 복원하세요.')) : null,
    f.previous && r?.snapshot && f.previous > (r.files || 0) ? h('p', '파일 ' + num(f.previous) + '개에서 ' + num(r.files) + '개로 줄었습니다.') : null,
    f.deleted ? h('p', '이전 이름으로 찾을 수 없는 파일 ' + num(f.deleted) + '개. 삭제하거나 옮겼는지 확인하세요.') : null,
    names('새 하위 폴더', f.new_folders),
    names('이름이 길어 Linux에서 복원하지 못할 수 있습니다. 이 사본은 Windows에서 복원하세요', f.long_names),
    names('규칙으로 제외한 파일 또는 폴더', f.excluded),
    scoped ? h('p.drc-note', '제외한 자료는 복원되지 않습니다. 늘 바뀌는 파일은 내용을 확인하지 않습니다. 고치기에서 범위를 확인하세요.') : null,
    issues.length ? h('strong', '백업하지 못한 파일과 확인이 필요한 항목') : null,
    issues.map(p => names(causes[p.code], p)),
    names('다른 프로그램이 잠근 파일', f.locked), names('읽기 권한이 없는 항목', f.denied),
    f.locked?.count || issues.some(p => p.code === 'file_changing') ? h('p', '작업을 저장하고 파일을 닫은 뒤 지금 백업을 누르세요.') : null,
    f.denied?.count ? h('p', '이 폴더를 등록한 계정으로 파일을 열 수 있는지 확인하세요.') : null,
    !far ? h('a', { href: '#/stores' }, '원격 사본 없음 · 다른 장소 설정하기') : null,
    copy?.error ? h('p', badge('yellow', '원격 복사 중단'), ' ', plain(copy.error), ' ', h('a', { href: '#/stores' }, '연결과 빈 공간 확인 후 다시 검사하기')) : null);
}
function suddenText(r) {
  const f = state.protection?.[r.item];
  const compared = f?.last?.id === r.id && f.previous ? '이전 ' + num(f.previous) + '개, ' : '';
  return label(itemOf(r.item)) + ' · ' + when(r.as_of) + ' 백업. ' + compared + '현재 ' + num(r.files) + '개. 추가·변경·사라진 파일이 ' + num(r.changed) + '개입니다. 본인이 한 작업인지 먼저 확인하세요.';
}
function home(box) {
  const v = state.verdict;
  if (!state.target.items.length || !state.target.stores.length) return hello(box);
  const sudden = state.runs.filter(r => r.sudden_change && !state.checks.some(c => c.what === 'ack' && c.value.run === r.id));
  box.append(h('div.drc', out, progressBox(), state.broken ? panel('기록장이 깨졌습니다', h('p', '무엇이 되살아났는지 알 수 없어 모두 "모름"입니다. 백업은 정한 시각에 계속합니다. 새로 시작하면 깨진 기록장은 옆에 옮겨 두고, 사본은 그대로 둡니다.'), h('div.drc-row', button('기록장을 새로 시작하기', () => post('/api/records/reset').then(refresh).then(() => { show(at); good('기록장', '새로 시작했습니다. 곧 다시 백업하고 되살려 봅니다'); }), '.primary'))) : null, ...(v.alarms || []).map(a => h('section.hn-panel.drc-pad', badge('red', '경보'), ' ', plain(a.text))), answer(v), backupControls(),
    ...sudden.slice(-1).map(r => { const why = input('', { placeholder: '예: 사진을 정리해서 옮겼음', 'aria-label': '무엇을 했는지' }); return panel('갑자기 많이 바뀌었습니다', h('p', suddenText(r)), h('div.drc-row', h('div.grow', why), button('내가 한 일이 맞음', () => post('/api/ack', { run: r.id, reason: why.value }).then(refresh).then(() => good('확인', '기록에 남겼습니다'))))); }),
    h('div.drc-cols', state.target.items.map(it => panel(label(it), protection(it, v), ...v.cells.filter(c => c.item === it.id).map(c => cell(c)),
      h('div.drc-row', button('지금 백업', () => backupNow(it)), button('지금 되살려 보기', () => drillNow(it)), h('a.hn-btn.ghost', { href: '#/items' }, '고치기')),
      h('p.drc-note', state.next[it.id] ? `다음 백업: ${when(state.next[it.id])}` : it.schedule.full === 'manual' ? '사람이 누를 때만 백업합니다' : '곧 백업합니다')))),
    panel('복구 종이', h('p', '이 컴퓨터와 복구 종이를 함께 잃으면 사본이 있어도 암호를 풀 수 없습니다. 인쇄해 컴퓨터와 다른 안전한 곳에 보관하세요.'), h('div.drc-row', h('p.grow', plain(v.paper.text)), v.paper.state === 'ok' ? badge('green', '확인함') : h('a.hn-btn', { href: '#/paper' }, plain(v.paper.fix || '보기'))))));
}

// ── 되살리기
function restore(box) {
  const pick = choice(state.target.items[0]?.id, state.target.items.map(i => [i.id, label(i)])), store = choice(state.target.stores[0]?.id, state.target.stores.map(s => [s.id, PLACE[s.place]]));
  const copies = h('div'), files = h('div');
  if (!state.target.items.length) return box.append(h('div.drc', head('되살리기'), HN.block('empty', { title: '아직 지키는 것이 없습니다' })));
  async function browse(snap, dir = '') {
    const r = await get('/api/files?' + q({ item: pick.value, store: store.value, snapshot: snap.id, dir })), to = input(state.home, { class: 'drc-path' });
    const go = sub => post('/api/restore', { item: pick.value, store: store.value, snapshot: snap.id, sub, parent: to.value.trim() }).then(j => follow(j, '되살리기', x => told(x.result.quality === 'limited' ? 'partial' : x.result.ok ? 'ok' : x.result.files?.mismatch || x.result.files?.missing ? 'mismatch' : '', '되살리기', `${plain(x.result.path)} 에 두었습니다. ${plain(x.result.text)}`)));
    files.replaceChildren(panel(`${when(snap.as_of)} 사본 ${dir ? '· ' + plain(dir) : ''}`, h('p.drc-note', '사본 전체 크기 ' + size(snap.bytes || 0) + '. 고른 자료의 크기와 빈 공간을 되살리기 전에 확인합니다.'), field('되살릴 곳 (이 안에 새 폴더를 만듭니다. 있던 파일은 덮지 않습니다)', to),
      h('div.drc-row', button(dir ? '이 폴더 되살리기' : '전부 되살리기', () => go(dir), '.primary'), dir ? button('윗폴더로', () => browse(snap, dir.includes('/') ? dir.slice(0, dir.lastIndexOf('/')) : '')) : null),
      h('div.hn-table-wrap', h('table.hn-table.drc-fold', h('thead', h('tr', h('th', '이름'), h('th.num', '크기'), h('th', '바뀐 때'), h('th', ''))), h('tbody', r.files.map(f => { const path = dir ? dir + '/' + f.name : f.name; return h('tr', h('td', f.dir ? h('button.hn-btn.ghost', { type: 'button', onclick: () => browse(snap, path).catch(e => fail('폴더 열기', e)) }, icon('box'), ' ' + plain(f.name)) : plain(f.name)), h('td.num', f.dir ? '' : size(f.size)), h('td', f.dir ? '' : when(f.mod)), h('td', button('되살리기', () => go(path)))); })))),
      r.more ? h('p.drc-note', `너무 많아 ${num(r.more)}개는 보이지 않습니다. 폴더째 되살리세요.`) : null));
    files.scrollIntoView({ block: 'start' });
  }
  function rewind(l) { // DB: 정한 시각으로 되돌린다. 있던 DB는 건드리지 않는다
    const to = input(state.home, { class: 'drc-path' }), at = h('input.hn-input', { type: 'datetime-local', step: '1' }), last = state.verdict.cells.find(c => c.item === pick.value && c.store === store.value)?.newest, t0 = last?.as_of || l[0].as_of, end = `${when(t0)}:${two(kst(t0).getUTCSeconds())}`; // 초를 버리면 막 뜬 사본보다 앞의 시각이 된다
    at.value = end.replace(' ', 'T');
    const go = body => post('/api/restore', { item: pick.value, store: store.value, parent: to.value.trim(), ...body }).then(j => follow(j, '되살리기', x => { const t = `${plain(x.result.path)} 에 두었습니다. ${plain(x.result.text)}`; tell(HN.result(x.result.ok ? { status: 'success', title: '되살리기', observed: t } : { status: 'unverified', title: '되살리기', reason: t }),
      h('p', '되살린 DB는 꺼 두었습니다. 켜려면 이 명령을 칩니다. 이 컴퓨터 안에서만 열립니다.'), h('pre.drc-cmd', plain(x.result.start)), (x.result.notes || []).map(n => h('p.drc-note', plain(n)))); }));
    files.replaceChildren(panel('어느 때로 되돌릴까요?', h('p.drc-note', '실수로 지운 직전의 시각을 고르세요. 새 폴더에 되살리고, 지금 도는 DB는 건드리지 않습니다.'), field('되살릴 곳 (이 안에 새 폴더를 만듭니다)', to), field('시각 (한국 시각)', at, `받아 둔 마지막은 ${end}입니다`),
      h('div.drc-row', button('이 시각으로 되돌리기', () => { if (!at.value) { at.focus(); throw new Error('시각을 골라 주세요'); } return go({ at: new Date(at.value + (at.value.length < 17 ? ':00' : '') + '+09:00').toISOString() }); }, '.primary'), button('받아 둔 끝까지 되살리기', () => go({})))));
  }
  async function load() {
    copies.replaceChildren(HN.block('loading')); files.replaceChildren();
    const db = itemOf(pick.value).kind !== 'folder';
    try {
      const l = await get('/api/copies?' + q({ item: pick.value, store: store.value })), bad = l.findIndex(c => c.sudden);
      copies.replaceChildren(l.length ? panel(db ? 'DB 전체 사본. 그 사이는 변경 기록이 잇습니다' : '날짜를 고르세요', bad >= 0 && l[bad + 1] ? h('p', `${when(l[bad].as_of)}에 갑자기 많이 바뀌었습니다. 그 앞의 ${when(l[bad + 1].as_of)} 사본을 권합니다.`) : null,
        h('div.hn-table-wrap', h('table.hn-table.drc-fold', h('thead', h('tr', h('th', '사본의 때'), db ? null : h('th.num', '파일'), h('th.num', '크기'), h('th', '되살려 봤나'), db ? null : h('th', ''))), h('tbody', l.map(c => h('tr', h('td', when(c.as_of), c.sudden ? h('div', badge('yellow', '갑자기 많이 바뀐 날')) : null), db ? null : h('td.num', { 'data-k': '파일 ' }, num(c.files)), h('td.num', size(c.bytes)), h('td', c.tested ? badge({ proven: 'green', fail: 'red', partial: 'yellow' }[c.result] || 'gray', `${day(c.tested)} ${{ proven: '모두 같음', fail: '실패', partial: '일부만' }[c.result] || '모름'}`) : badge('gray', '해 보지 않음')), db ? null : h('td', button('펼치기', () => browse(c))))))))) : HN.block('empty', { title: '아직 사본이 없습니다', detail: '백업이 끝나면 여기에 나옵니다' }));
      if (db && l.length) rewind(l);
    } catch (e) { copies.replaceChildren(HN.block('error', { title: '사본 목록을 읽지 못했습니다', detail: plain(e.message) })); }
  }
  pick.addEventListener('change', load); store.addEventListener('change', load);
  box.append(h('div.drc', head('되살리기', '날짜를 고르고, 필요한 것만 새 폴더에 꺼냅니다.'), out, progressBox(), h('div.drc-row', field('무엇을', pick), field('어느 사본에서', store)), copies, files));
  load();
}

// ── 되살려 보기
function drills(box) {
  const l = [...state.drills].reverse(), word = { ok: ['green', '모두 같음'], partial: ['yellow', '일부만'], mismatch: ['red', '원본과 다름'], corrupt: ['red', '자료가 깨짐'], failed: ['red', '실패'], interrupted: ['gray', '도중에 멈춤'], not_run: ['gray', '시작하지 못함'] };
  box.append(h('div.drc', head('되살려 보기', '떼어 놓은 시험 칸에 되살린 다음, 백업할 때의 원본 기록과 하나씩 견줍니다.', ask('why')), out, progressBox(),
    h('div.drc-row', state.target.items.flatMap(it => state.target.stores.map(s => button(`${label(it)} · ${PLACE[s.place]} 되살려 보기`, () => drillNow(it, s.id))))),
    l.length ? h('div.drc-stack', l.map(d => { const [c, w] = word[d.result] || ['gray', d.result], f = d.files, m = d.db, s = d.seconds;
      return h('section.hn-panel', h('div.hn-panel-body', h('div.drc-stack', h('div.drc-row', h('strong.grow', `${when(d.start)} · ${label(itemOf(d.item))} · ${PLACE[d.from.place]}`), badge(c, w)),
        h('dl.drc-axes', h('dt', '사본'), h('dd', `${when(d.from.as_of)}`), f ? [h('dt', '비교한 것'), h('dd', `파일 ${num(f.total)}개 가운데 내용이 같음 ${num(f.hash_equal)}개`)] : null,
          m ? [h('dt', '비교한 것'), h('dd', `표 ${num(m.tables)}개 가운데 내용이 같음 ${num(m.content_equal)}개, 줄 ${num(d.data.rows)}개. 기준점 ${m.marks_tried}번 가운데 ${m.marks_got}번 얻음`)] : null,
          f ? [h('dt', '비교 못 한 것'), h('dd', f.changing + f.unreadable + f.special + f.size_only + f.extra ? `도중에 바뀜 ${num(f.changing)}, 읽지 못함 ${num(f.unreadable)}, 특수 파일 ${num(f.special)}, 크기만 ${num(f.size_only)}, 기록에 없음 ${num(f.extra)}` : '없음', f.volatile ? `. 미리 정해 둔 늘 바뀌는 파일 ${num(f.volatile)}개` : '')] : null,
          h('dt', '걸린 시간'), h('dd', `받기와 되살리기 ${span(s.fetch + s.start + s.replay)}, 비교하기 ${span(s.compare)}, 모두 ${span(s.total)}`), h('dt', '크기와 컴퓨터'), h('dd', `${size(d.data.bytes)}, CPU ${d.machine.cpus}개, 메모리 ${size(d.machine.memory_mb * 1048576)}${d.machine.link === 'same_machine' ? ', 이 컴퓨터에 붙은 저장소' : ''}`)),
        (d.problems || []).length ? h('p', '까닭: ' + d.problems.map(p => plain(p.code)).join(', ')) : null, (f?.names || m?.names || []).length ? h('details', h('summary', '이름 보기'), h('ul.drc-plain', (f?.names || m.names).map(n => h('li.drc-path', plain(n))))) : null))); })) : HN.block('empty', { title: '아직 되살려 보지 않았습니다' })));
}

// ── 지킬 것
const lines = a => (a || []).join('\n'), unlines = e => e.value.split('\n').map(s => s.replace(/\r$/, '')).filter(s => s.trim());
function items(box) {
  const add = folderInput('', '예: /srv/shop/uploads'), name = input('', { placeholder: '안 적으면 폴더 이름' });
  box.append(h('div.drc', head('지킬 것', '무엇을 백업하고, 얼마나 잃어도 되는지 정합니다.'), out, progressBox(), state.target.items.map(it => {
    const nm = input(it.name), g = it.goal || {}, sc = it.scope, area = (v, p) => { const e = h('textarea.hn-input', { spellcheck: 'false', placeholder: p }); e.value = lines(v); return e; };
    const rpo = choice(g.rpo_min || 0, [[0, '정하지 않음'], [15, '15분 치'], [60, '1시간 치'], [240, '4시간 치'], [1440, '하루 치'], [1500, '하루 치와 여유 1시간'], [2880, '이틀 치'], [10080, '일주일 치']]), rto = choice(g.rto_min || 0, [[0, '정하지 않음'], [15, '15분 안'], [60, '1시간 안'], [240, '4시간 안'], [480, '8시간 안'], [1440, '하루 안'], [4320, '사흘 안']]);
    const full = choice(it.schedule.full, [['daily@02:00', '날마다 새벽 2시'], ['daily@03:00', '날마다 새벽 3시'], ['daily@13:00', '날마다 낮 1시'], ['daily@22:00', '날마다 밤 10시'], ['every@360', '6시간마다'], ['every@60', '1시간마다'], ['every@15', '15분마다'], ['manual', '내가 누를 때만']]);
    const db = it.kind !== 'folder', ex = area(sc.exclude, '한 줄에 하나. 예: 임시파일'), vo = area(sc.volatile, '한 줄에 하나. 예: ' + (db ? 'shop.public.sessions' : 'logs/*.log')), mu = area(sc.must, '한 줄에 하나. 예: ' + (db ? 'shop.public.orders' : '계약서')), sug = state.suggest[it.id];
    const save = () => post('/api/item', { id: it.id, name: nm.value, scope: { exclude: unlines(ex), volatile: unlines(vo), must: unlines(mu) }, goal: { rpo_min: +rpo.value, rto_min: +rto.value }, schedule: { ...it.schedule, full: full.value } }).then(refresh).then(() => { show(at); good('고치기', '저장했습니다. 범위는 다음 백업부터 쓰입니다'); });
    return panel(label(it), h('p.drc-path', plain(db ? `${PRODUCT[it.kind]} ${it.db.version || ''} · ${it.db.host} · 포트 ${it.db.port}` : sc.path)), db ? h('p.drc-note', '변경 기록은 5분마다 담습니다. 아래는 전체 사본을 뜨는 때입니다.') : null, h('div.drc-cols', field('이름', nm), field('언제 백업할까요', full), field('자료를 얼마 치까지 잃어도 되나요', rpo, '사고가 나면 마지막 사본 뒤의 자료는 잃습니다'), field('얼마 안에 다시 열어야 하나요', rto, '되살려 본 시간과 견줍니다')),
      sug ? h('p', '백업할 때마다 바뀌는 파일이 있습니다: ', h('span.drc-path', sug.map(plain).join(', ')), ' ', button('늘 바뀌는 파일 칸에 옮겨 적기', () => { vo.value = [...unlines(vo), ...sug].join('\n'); vo.closest('details').open = true; vo.focus(); })) : null,
      h('details', h('summary', db ? '자세히: 꼭 있어야 하는 표, 늘 바뀌는 표' : '자세히: 꼭 있어야 하는 것, 늘 바뀌는 파일, 뺄 것'), h('div.drc-cols', field(db ? '꼭 있어야 하는 표' : '꼭 있어야 하는 것', mu, '하나라도 없거나 비면 빨강이 됩니다'), field(db ? '늘 바뀌는 표' : '늘 바뀌는 파일', vo, '백업은 하고 비교하지 않습니다. 결과에 늘 보입니다'), db ? null : field('백업에서 뺄 것', ex, '사본에 들어가지 않습니다')), db ? h('p.drc-note', it.kind === 'postgres' ? '표는 DB이름.스키마.표이름으로 적습니다.' : '표는 DB이름.표이름으로 적습니다.') : null, db ? dbChange(it) : null, h('p.drc-note', '정한 것은 다음 백업부터 쓰입니다. 이미 끝난 시험의 결과는 바뀌지 않습니다.')),
      h('div.drc-row', button('저장', save, '.primary'), ask('scope'), button('더 지키지 않기', async () => { if (confirm('더는 백업하지 않습니다. 이미 만든 사본은 지우지 않습니다. 계속할까요?')) { await post('/api/item/remove', { id: it.id }); await refresh(); show(at); } }, '.ghost')));
  }), dbPanel(), panel('폴더 더하기', add.el, field('이름', name), h('div.drc-row', button('더하기', () => post('/api/folder', { path: add.value, name: name.value }).then(refresh).then(() => { show(at); good('폴더 더하기', '지킬 것에 넣었습니다'); }))))));
}

function dbChange(it) {
  const user = input(it.db.user), pw = input('', { type: 'password', autocomplete: 'new-password' }), bin = input(it.db.bin_dir || '', { class: 'drc-path' }), tool = input(it.db.tool_dir || '', { class: 'drc-path' }), P = PRODUCT[it.kind];
  return h('div.drc-stack', h('p.drc-note', 'DB의 비밀번호를 바꿨거나 DB의 판을 올렸을 때 고칩니다. 붙어 보고 되면 바꿉니다. 사본은 그대로 이어집니다.'), h('div.drc-cols', field('백업용 계정', user), field('새 비밀번호', pw), field(P + ' 프로그램 폴더', bin), it.kind === 'mysql' ? field('XtraBackup 폴더', tool) : null),
    h('div.drc-row', button('붙어 보고 바꾸기', () => post('/api/db/change', { item: it.id, user: user.value.trim(), password: pw.value, bin: bin.value.trim(), tool: tool.value.trim() }).then(refresh).then(() => { show(at); good('DB 연결', '바꿨습니다'); }))));
}

const PRODUCT = { postgres: 'PostgreSQL', mariadb: 'MariaDB', mysql: 'MySQL' };
const DBHOST = { postgres: ['/var/run/postgresql', '5432'], mariadb: ['/run/mysqld/mysqld.sock', '3306'], mysql: ['/var/run/mysqld/mysqld.sock', '3306'] };
// DB 더하기. 먼저 붙어 보고, 모자란 것은 고칠 명령과 함께 보인다
function dbPanel() {
  const kind = h('select.hn-input', Object.entries(PRODUCT).map(([k, v]) => h('option', { value: k }, v)));
  const host = input(DBHOST.postgres[0], { class: 'drc-path' }), port = input('5432', { inputmode: 'numeric' }), user = input('drc_backup'), name = input('', { placeholder: '안 적으면 DB의 종류' }), bin = input('', { class: 'drc-path', placeholder: '안 적으면 찾습니다' }), tool = input('', { class: 'drc-path', placeholder: '안 적으면 찾습니다' });
  const pw = input('', { type: 'password', autocomplete: 'new-password' }), found = h('div.drc-stack', { 'aria-live': 'polite' }), sql = h('pre.drc-cmd'), how = h('p.drc-note'), xtra = field('XtraBackup 폴더', tool, 'MySQL은 Percona XtraBackup 8.4로 뜹니다');
  const pick = async () => {
    const k = kind.value; [host.value, port.value] = DBHOST[k]; found.replaceChildren(); xtra.hidden = k !== 'mysql';
    how.textContent = k === 'postgres' ? 'DB 관리자가 psql에서 한 번 칩니다. 표를 고치는 권한은 주지 않습니다. 마지막 두 줄은 노아가 멈춰 있을 때 DB 디스크가 차지 않게 합니다.' : '이 컴퓨터에서 도는 DB만 지킵니다. DB 관리자가 한 번 칩니다. 표를 고치는 권한은 주지 않습니다. 노아를 켠 계정이 DB의 자료 폴더를 읽을 수 있어야 하므로, 안 되면 연결 확인이 칠 명령을 보여 줍니다.';
    const r = await get('/api/db/account?kind=' + k); if (kind.value === k) sql.textContent = r.sql;
  };
  kind.addEventListener('change', () => pick().catch(() => {})); pick().catch(() => {});
  const body = () => ({ kind: kind.value, host: host.value.trim(), port: +port.value || 0, user: user.value.trim(), password: pw.value, bin: bin.value.trim(), tool: tool.value.trim(), name: name.value });
  const show1 = c => found.replaceChildren(h('p', c.ok ? badge('green', '백업할 수 있습니다') : badge('yellow', '먼저 고칠 것이 있습니다'), ` ${PRODUCT[kind.value]} ${plain(c.version)}, DB ${num((c.databases || []).length)}개, ${size(c.bytes || 0)}`),
    c.findings.map(f => h('div', h('p', (f.stop ? '고쳐야 함: ' : '알아 둘 것: ') + plain(f.text)), f.fix ? h('pre.drc-cmd', plain(f.fix)) : null)));
  return panel('DB 더하기', h('p.drc-note', '읽기만 하는 백업용 계정으로 붙습니다. 모자란 것이 있으면 DB 관리자가 칠 명령을 보여 줍니다.'), field('DB의 종류', kind),
    h('details', h('summary', '처음이면: 백업용 계정 만들기'), how, sql), h('div.drc-cols', field('주소 또는 소켓', host), field('포트', port), field('백업용 계정', user), field('비밀번호', pw, '이 컴퓨터에만 저장합니다. 비밀번호 없이 붙는 계정이면 비워 두세요')),
    h('details', h('summary', '자세히: 이름, 프로그램 폴더'), h('div.drc-cols', field('이름', name), field('DB 프로그램 폴더', bin, '서버와 백업 도구가 들어 있는 폴더. DB와 버전이 같아야 합니다'), xtra)), found,
    h('div.drc-row', button('연결 확인', async () => { found.replaceChildren(h('p.drc-note', '붙어 봅니다')); try { show1(await post('/api/db/check', body())); } catch (e) { found.replaceChildren(); throw e; } }),
      button('더하기', async () => { const c = await post('/api/db/check', body()); if (!c.ok) { show1(c); throw new Error('먼저 고칠 것이 있습니다. 아래의 명령을 DB 관리자에게 부탁하세요'); } await post('/api/db', body()); await refresh(); show(at); good('DB 더하기', '지킬 것에 넣었습니다. 변경 기록을 받기 시작했습니다'); }, '.primary')));
}

// ── 보관하는 곳
function stores(box) {
  const l = state.target.stores, add = folderInput('', '예: /media/me/외장디스크/노아'), to = folderInput('', '예: /media/me/새디스크/노아');
  box.append(h('div.drc', head('보관하는 곳', '사본이 어디에 있고, 믿을 수 있는지.', ask('place')), out, progressBox(), l.map(s => { if (s.place === 'far') return farPanel(s); const last = [...state.checks].reverse().filter(c => c.what === 'read_part' && c.store === s.id && !c.value.reason), bad = last.find((c, i) => c.value.bad > 0 && last.findIndex(d => (d.value.part || 0) === (c.value.part || 0)) === i);
    return panel(s.place === 'far' ? '다른 장소' : '가까운 곳', h('p.drc-path', plain(s.path || `${s.endpoint}/${s.bucket}/${s.prefix || ''}`)),
      h('dl.drc-axes', s.kind === 'folder' ? [h('dt', '남은 자리'), h('dd', state.free[s.id] != null ? size(state.free[s.id]) : '알 수 없음(뽑혀 있나요?)')] : null, state.verdict.locks[s.id] ? [h('dt', '잠금'), h('dd', plain(state.verdict.locks[s.id].text))] : null,
        s.place === 'office' ? [h('dt', '자료 읽어 보기'), h('dd', last.length ? `${when(last[0].at)}에 ${(last[0].value.part || 0) + 1}번째 묶음(모두 ${last[0].value.of}묶음)을 읽음. ${bad ? '깨진 것이 있습니다' : '깨진 것 없음'}` : '아직 하지 않았습니다. 날마다 1/30씩 읽습니다')] : null),
      state.same_disk[s.id] ? h('p', badge('yellow', '같은 디스크'), ' 원본과 같은 디스크에 있습니다. 디스크가 고장 나면 함께 사라집니다. 다른 디스크를 쓰세요.') : null,
      s.place === 'office' ? h('div.drc-row', button('지금 한 묶음 읽어 보기', () => post('/api/read', { store: s.id }).then(j => follow(j, '자료 읽어 보기', r => told(r.result.Bad ? 'mismatch' : 'ok', '자료 읽어 보기', r.result.Bad ? `자료 조각 ${num(r.result.Checked)}개 가운데 ${num(r.result.Bad)}개가 깨졌습니다` : `자료 조각 ${num(r.result.Checked)}개를 끝까지 읽었습니다`))))) : null,
      s.place === 'office' ? h('details', h('summary', '보관할 곳 바꾸기'), h('div.drc-stack', h('p.drc-note', '디스크가 고장 났거나 새 디스크로 옮길 때 씁니다. 옛 폴더는 지우지 않고 그대로 둡니다. 새 곳에 처음부터 다시 백업하고, 복구 종이도 다시 만들어야 합니다. DB는 바꾼 때부터 새 곳의 첫 백업이 끝날 때까지의 시각으로는 되돌릴 수 없습니다.'), to.el, h('div.drc-row', button('새 곳으로 바꾸기', () => { if (!to.value) { to.focus(); throw new Error('새 폴더를 골라 주세요'); } return post('/api/office/move', { path: to.value }).then((r) => refresh().then(() => { show(at); told(r.note ? 'partial' : 'ok', '보관할 곳', '바꿨습니다. 백업하고 복구 종이를 다시 만드세요. ' + plain(r.note || '')); })); })))) : null); }),
    !office() ? panel('가까운 곳 정하기', add.el, h('div.drc-row', button('여기에 보관', () => post('/api/office', { path: add.value }).then(refresh).then(() => { show(at); good('보관할 곳', '만들었습니다'); }), '.primary'))) : null,
    l.some(s => s.place === 'far') || !office() ? null : panel('다른 장소', h('p', '아직 다른 장소에 보관한 사본이 없습니다. 불이 나거나 컴퓨터를 통째로 잃으면 가까운 사본도 함께 사라집니다.'), farForm())));
}

const CLOUD = { aws: ['AWS S3 (서울)', 's3.ap-northeast-2.amazonaws.com', 'ap-northeast-2'], naver: ['네이버 클라우드', 'kr.object.ncloudstorage.com', 'kr-standard'], other: ['직접 넣기', '', ''] };
const ROLE = { up: ['올리는 열쇠', '새 사본을 올리기만 합니다. 지우지 못합니다'], read: ['읽기 열쇠', '되살릴 때 씁니다. 복구 종이에 적힙니다'], lock: ['잠금 지기 열쇠', '잠금을 늘리기만 합니다. 내용은 읽지 못합니다'], clean: ['정리 열쇠', '지울 수 있는 열쇠입니다. 검사할 때 한 번만 쓰고 저장하지 않습니다'] };
/** 다른 장소를 정하거나 바꾸는 칸 */
function farForm(old) {
  const cloud = choice(old ? 'other' : 'aws', Object.entries(CLOUD).map(([k, v]) => [k, v[0]])), end = input(old ? old.endpoint : CLOUD.aws[1]), region = input(old ? old.region || '' : CLOUD.aws[2]), bucket = input(old?.bucket || '', { placeholder: '예: our-company-backup' }), prefix = input(old?.prefix || '', { placeholder: `비우면 noah/${state.target.id}` }), slow = input(old?.upload_kbps || '', { inputmode: 'numeric', placeholder: '비우면 끝없이' });
  cloud.addEventListener('change', () => { const v = CLOUD[cloud.value]; end.value = v[1]; region.value = v[2]; });
  const keys = Object.fromEntries(Object.keys(ROLE).map(r => [r, [input('', { type: 'password', 'aria-label': ROLE[r][0] + ' 이름' }), input('', { type: 'password', 'aria-label': ROLE[r][0] + ' 비밀값' })]])), docs = h('div.drc-stack'), sum = h('div.drc-stack'), mbps = input('100', { inputmode: 'decimal' }), price = input('0.025', { inputmode: 'decimal' });
  const pair = r => h('div.drc-stack', h('strong', ROLE[r][0]), h('p.drc-note', ROLE[r][1]), h('div.drc-row', h('div.grow', field('이름', keys[r][0])), h('div.grow', field('비밀값', keys[r][1]))));
  return h('div.drc-stack', h('p.drc-note', '노아는 이 컴퓨터 안의 시험용 저장소에서만 확인했습니다. 실제 AWS와 네이버 클라우드에서는 아직 확인하지 않았습니다.'),
    h('div.drc-cols', field('저장소 회사', cloud), field('버킷 이름', bucket)),
    h('details', h('summary', '버킷과 열쇠를 만드는 법'), h('div.drc-stack', h('ol.drc-note', h('li', '저장소 회사의 화면에서 새 버킷을 만듭니다. 만들 때 버전 관리와 객체 잠금(Object Lock)을 켭니다. 나중에는 못 켜는 회사가 있습니다.'), h('li', '기본 보존을 규정 준수(COMPLIANCE) 모드 30일로 정합니다. 거버넌스 모드는 관리자가 풀 수 있어 쓰지 않습니다.'), h('li', '열쇠 넷을 저마다 다른 사용자로 만들고, 아래의 권한 문서를 하나씩 붙입니다.'), h('li', '정리 열쇠는 종이에 적어 봉투에 넣어 둡니다. 이 컴퓨터에는 저장하지 않습니다.')),
      h('div.drc-row', button('권한 문서 보기', async () => { if (!bucket.value.trim()) { bucket.focus(); throw new Error('버킷 이름을 먼저 넣어 주세요'); } const d = await get('/api/far/policy?' + q({ bucket: bucket.value.trim(), prefix: prefix.value.trim() })); docs.replaceChildren(...Object.keys(ROLE).map(r => h('details', h('summary', ROLE[r][0]), h('pre.drc-cmd', d[r])))); })), docs)),
    ['up', 'read', 'lock'].map(pair),
    h('details', h('summary', '자세히: 주소, 자리, 속도, 더 확실한 검사'), h('div.drc-stack', h('div.drc-cols', field('저장소 주소', end), field('지역', region), field('앞에 붙는 이름', prefix), field('올리기 속도 한도 (KB/초)', slow)), pair('clean'), h('p.drc-note', '정리 열쇠를 넣으면 "지울 수 있는 열쇠로도 잠긴 것은 못 지운다"를 직접 해 봅니다. 넣지 않으면 잠금 상태를 읽기만 하고 "간접 확인"이라고 적습니다.'))),
    h('details', h('summary', '얼마나 걸리고 얼마나 드나 (어림)'), h('div.drc-stack', h('div.drc-cols', field('올리기 회선 (Mbps)', mbps), field('1GB의 한 달 요금', price, '회사의 요금표를 보고 넣으세요. 0.025는 보기입니다')), h('div.drc-row', button('어림해 보기', async () => { const e = await get('/api/far/estimate?' + q({ mbps: mbps.value.trim(), price: price.value.trim() })), won = n => n.toLocaleString('ko', { maximumFractionDigits: 2 }); sum.replaceChildren(h('p', `처음 보낼 크기 ${size(e.bytes)}, 쉬지 않고 올리면 약 ${span(e.hours * 3600)}. 한 달 보관료 약 ${won(e.fee)}.`), h('p.drc-note', e.days ? `지난 ${e.days}일 동안 하루 평균 ${size(e.per_day || 0)}씩 늘었습니다. 이대로면 1년 뒤 ${size(e.year)}, 한 달 약 ${won(e.fee_year || 0)}입니다.` : '날마다 얼마나 느는지는 사흘 넘게 복사한 뒤에 알 수 있습니다.'), h('p.drc-note', '지금 버전은 다른 장소의 옛 사본을 지우지 않습니다. 그래서 요금은 계속 늘어납니다. 요청과 내려받기 요금은 넣지 않았습니다.')); })), sum)),
    h('p.drc-note', '검사하면서 1KB가 안 되는 시험 파일 몇 개를 올립니다. 잠금이 끝날 때까지 남습니다.'),
    h('div.drc-row', button(old ? '검사하고 바꾸기' : '검사하고 시작', async () => {
      const k = r => ({ access: keys[r][0].value.trim(), secret: keys[r][1].value.trim() });
      const v = await post('/api/far', { endpoint: end.value.trim(), region: region.value.trim(), bucket: bucket.value.trim(), prefix: prefix.value.trim(), kbps: Number(slow.value) || 0, up: k('up'), read: k('read'), lock: k('lock'), clean: k('clean') })
        .finally(() => Object.values(keys).flat().forEach(e => { e.value = ''; }));
      await refresh(); show(at);
      const bad = v.check.fit.filter(f => f.result === 'bad').length;
      told(v.check.lock === 'none' ? 'mismatch' : bad ? 'partial' : 'ok', '다른 장소', v.check.lock === 'none' ? '정했지만 잠기지 않는 저장소입니다. 열쇠를 빼앗기면 사본도 지워집니다' : bad ? `정했지만 고칠 것이 ${bad}개 있습니다. 아래 검사 결과를 보세요` : '정했습니다. 첫 복사를 시작했습니다. 복구 종이를 새로 만드세요');
    }, '.primary')));
}
const FIT = { ok: ['green', '맞음'], bad: ['red', '고칠 것'], unknown: ['gray', '모름'] };
function farPanel(s) {
  const fit = [...state.checks].reverse().find(c => c.what === 'store_fit' && c.store === s.id), runs = state.runs.filter(r => r.job === 'copy' && r.store === s.id), good1 = [...runs].reverse().find(r => r.result === 'ok'), past = h('input.hn-input', { type: 'datetime-local' }), lock = state.verdict.locks[s.id];
  const what = choice(state.target.items[0]?.id, state.target.items.map(i => [i.id, label(i)])), run = (path, title, say) => post(path).then(j => follow(j, title, r => good(title, say(r.result))));
  return panel('다른 장소', h('p.drc-path', plain(`${s.endpoint}/${s.bucket}/${s.prefix}`)),
    h('dl.drc-axes', h('dt', '잠금'), h('dd', lock ? [badge(AXIS[lock.state] || 'gray', { ok: '잠김', bad: '위험', none: '안 잠김' }[lock.state] || '모름'), ' ' + plain(lock.text)] : '-'), h('dt', '마지막 복사'), h('dd', good1 ? `${when(good1.end)}에 다 올렸음` : '아직 다 올린 적이 없습니다')),
    h('div.drc-row', button('지금 복사', () => run('/api/far/copy', '다른 장소로 보내기', r => `새 조각 ${num(r.files)}개, ${size(r.bytes || 0)}를 올렸습니다. 되살려 보기 전에는 "모름"입니다`)), button('잠금 늘리기', () => run('/api/far/locks', '잠금 늘리기', r => `조각 ${num(r.objects)}개를 봤습니다. 가장 먼저 풀리는 날은 ${when(r.floor)}입니다`)), button('다시 검사', () => run('/api/far/check', '다른 장소 검사', () => '끝났습니다. 아래 표를 보세요').then(() => show(at)))),
    fit ? h('details', { open: fit.value.lock === 'none' }, h('summary', `검사 결과 (${when(fit.at)})`), h('div.hn-table-wrap', h('table.hn-table', h('tbody', (fit.value.fit || []).map(f => h('tr', h('td', plain(f.name)), h('td', badge(...(FIT[f.result] || FIT.unknown))), h('td', plain(f.note || '')))))))) : null,
    h('details', h('summary', '누가 저장소를 건드렸을 때'), h('div.drc-stack', h('p.drc-note', '열쇠를 훔친 사람이 사본을 덮거나 숨기거나 지워도, 잠근 저장소라면 지난 모습이 남아 있습니다. 그 전 시각으로 열어 되살아나는지 봅니다. 그다음 저장소 회사에서 열쇠를 모두 바꾸고, 앞에 붙는 이름을 새로 정해 다시 복사하세요. 새 곳의 첫 복사를 되살려 볼 때까지 옛 종이를 버리지 마세요.'), h('div.drc-cols', field('무엇을', what), field('어느 때의 모습으로 (한국 시각)', past)), h('div.drc-row', button('그때 모습으로 되살려 보기', () => { if (!past.value) { past.focus(); throw new Error('시각을 골라 주세요'); } return drillNow(itemOf(what.value), s.id, '', new Date(past.value + ':00+09:00').toISOString()); })))),
    h('details', h('summary', '열쇠나 자리 바꾸기, 그만두기'), h('div.drc-stack', farForm(s), h('p.drc-note', '그만두면 이 컴퓨터에 저장한 저장소 열쇠를 지웁니다. 이미 올린 사본은 그대로 남고, 요금도 그대로 나옵니다.'), h('div.drc-row', button('다른 장소 그만두기', () => confirm('다른 장소로 보내기를 그만둘까요? 올린 사본은 지우지 않습니다.') ? post('/api/far/remove').then(refresh).then(() => { show(at); good('다른 장소', '그만뒀습니다. 복구 종이를 새로 만드세요'); }) : null)))));
}

// ── 복구 종이
function paper(box) {
  const now = h('div.drc-row'), tellNow = () => { const p = state.verdict.paper; now.replaceChildren(h('p.grow', plain(p.text)), badge(AXIS[p.state] || 'gray', { ok: '확인함', late: '다시 볼 때', none: '없음' }[p.state] || '확인 전')); };
  const made = !!state.target.paper_id, sheet = h('div.drc-stack'), test = h('div.drc-stack');
  const make = button(made ? '새 종이 만들기' : '복구 종이 만들기', async () => {
    if (made && !confirm('새 종이를 만들면 전의 종이를 확인한 기록은 효력이 없어집니다. 계속할까요?')) return;
    const r = await post('/api/paper'), f = h('iframe.drc-paper', { title: '복구 종이', hidden: true, sandbox: 'allow-same-origin allow-modals', srcdoc: r.html });
    sheet.replaceChildren(h('div.drc-row', button('인쇄', async () => { f.contentWindow.focus(); f.contentWindow.print(); }, '.primary'), h('span.drc-note', '인쇄 미리보기와 출력물에는 암호가 있습니다. 혼자 볼 수 있는 곳에서 인쇄하세요.')), f); await refresh(false); tellNow();
    confirmBox();
  }, made ? '' : '.primary');
  async function confirmBox() {
    const x = await post('/api/paper/ask'), a = input('', { type: 'password', maxlength: '4' }), b = input('', { type: 'password', maxlength: '4' }), id = input('', { maxlength: '4' }), nth = n => `자료 암호 ${n < 4 ? 1 : 2}줄의 ${n % 4 + 1}번째 묶음`;
    const pid = input('', { maxlength: '4' }), pw = [input('', { type: 'password' }), input('', { type: 'password' })], far = state.target.stores.some(s => s.place === 'far'), acc = input('', { type: 'password' }), sec = input('', { type: 'password' });
    test.replaceChildren(h('div.drc-cols', panel('1. 인쇄가 제대로 됐나요', h('p.drc-note', '종이를 보고 네 글자씩 쳐 주세요. 종이 번호는 제목 아래에 있습니다.'), field('종이 번호의 끝 네 글자', id), field(nth(x[0]), a), field(nth(x[1]), b), h('div.drc-row', button('확인', () => post('/api/paper/confirm', { first: a.value, second: b.value, id: id.value }).then(refresh).then(() => good('종이 확인', '글자가 맞습니다. 이제 종이로 열어 보세요'), e => confirmBox().then(() => { throw e; }))))),
      panel('2. 종이만 보고 정말 열리나요', h('p.drc-note', '이 컴퓨터에 저장된 암호를 쓰지 않고, 지금 친 글자만으로 열어 봅니다.'), field('종이 번호의 끝 네 글자', pid), field('자료 암호 1줄 (확인 글자까지)', pw[0]), field('자료 암호 2줄 (확인 글자까지)', pw[1]), far ? [field('열쇠 이름', acc), field('열쇠 비밀값', sec)] : null, h('div.drc-row', button('종이로 열어 보기', () => post('/api/paper/open', { id: pid.value, password: pw.map(e => e.value).join(' '), access: acc.value, secret: sec.value }).finally(() => [...pw, acc, sec].forEach(e => { e.value = ''; })).then(async r => { await refresh(); show(at); good('종이로 열어 보기', `열렸습니다. 사본 ${num(r.copies)}개가 보입니다`); }), '.primary')))));
  }
  tellNow();
  box.append(h('div.drc', head('복구 종이', '컴퓨터가 사라져도 이 종이와 사본만 있으면 되살립니다.', ask('paper')), out,
    panel('', now, h('p', '이 종이의 암호를 잃으면 노아를 만든 사람도 자료를 살리지 못합니다.'), h('div.drc-row', make)), sheet, test));
  if (made) confirmBox().catch(e => fail('복구 종이', e));
}

// ── 재해 훈련. 훈련과 진짜 재해가 같은 순서표를 쓴다
const timeInput = (o = {}) => { const e = h('input.hn-input', { type: 'datetime-local', step: '1', ...o }); return e; };
const fromInput = e => e.value ? new Date(e.value + (e.value.length < 17 ? ':00' : '') + '+09:00').toISOString() : undefined;
const toInput = t => { const d = kst(t); return `${when(t).replace(' ', 'T')}:${two(d.getUTCSeconds())}`; };
const exact = t => `${when(t)}:${two(kst(t).getUTCSeconds())}`;
const STEP = { waiting: ['gray', '기다림'], doing: ['yellow', '지금 할 일'], done: ['green', '끝남'], failed: ['red', '실패'], skipped: ['gray', '건너뜀'] };
function exercise(box) {
  const e = state.exercise, body = h('div.drc-stack');
  box.append(h('div.drc', head('재해 훈련', '서버와 사무실이 사라졌다고 치고, 복구 종이만으로 되살려 봅니다. 진짜 재해 때도 이 화면을 씁니다.', ask('exercise')), out, progressBox(), body));
  if (e) return running(body, e);
  const kind = choice('', [['', '훈련 (시험 칸에서 되살려 견주고 지웁니다)'], ['real', '진짜 재해 (새 폴더에 되살려 남깁니다)']]), since = timeInput();
  body.append(panel('시작하기', field('훈련인가요, 진짜인가요', kind), field('재해가 난 때 (한국 시각)', since, '비우면 지금입니다. 잃은 시간과 걸린 시간을 이때부터 셉니다.'), h('p.drc-note', '복구 종이를 손에 들고 시작하세요. 이 컴퓨터에 저장된 암호는 쓰지 않습니다.'),
    h('div.drc-row', button('시작', async () => { if (kind.value && !confirm('진짜 재해로 시작할까요? 기록에 진짜 재해로 남습니다.')) return; await post('/api/exercise/start', { real: !!kind.value, ...(since.value ? { since: fromInput(since) } : {}) }); await again(); }, '.primary'))));
  const plan = h('div'), past = h('div'); body.append(plan, past);
  drawPlan(plan).catch(x => fail('순서표', x)); drawPast(past).catch(x => fail('지난 훈련', x));
}
const again = async () => { await refresh(false); show(at); };
function running(body, e) {
  const steps = e.plan.steps, now = new Date(state.now), i = steps.findIndex((s, n) => e.steps[n].state === 'doing' && s.who === 'person'), cur = i >= 0 ? steps[i] : null;
  const act = (step, o, note) => post('/api/exercise/step', { step, do: o, note }).then(again);
  if (cur?.action === 'open' || (e.store && !state.opened)) body.append(openForm(e));
  if (cur?.action === 'choose') body.append(chooseForm(e));
  if (cur?.action === 'person') { const note = input('', { placeholder: '한 일이나 막힌 까닭' });
    body.append(panel(plain(cur.title), field('적을 말', note, '건너뛰거나 막혔으면 까닭을 꼭 적습니다. 보고서에 남습니다.'), h('div.drc-row', button('끝냈음', () => act(cur.id, 'done', note.value), '.primary'), button('막힘', () => act(cur.id, 'stuck', note.value)), button('건너뛰기', () => act(cur.id, 'skip', note.value))))); }
  body.append(panel(`${e.real ? '진짜 재해' : '훈련'} · ${span((now - new Date(e.start)) / 1000)} 지남`, h('p.drc-note', `재해가 난 때 ${exact(e.since)}${e.approved ? ` · ${plain(e.approved.by)}이(가) ${exact(e.approved.at)}에 승인` : ''}`),
    h('ol.drc-steps', steps.map((s, n) => { const l = e.steps[n], sec = l.end ? (new Date(l.end) - new Date(l.start)) / 1000 : l.start ? (now - new Date(l.start)) / 1000 : null, over = s.goal_min && sec > s.goal_min * 60;
      return h('li', { 'aria-current': l.state === 'doing' ? 'step' : null }, h('div.drc-row', h('strong.grow', plain(s.title)), badge(...(l.state === 'doing' && s.who === 'drc' ? ['gray', '하는 중'] : STEP[l.state]))), h('p.drc-note', `${s.who === 'drc' ? '노아' : '사람'}${sec == null || l.state === 'skipped' ? '' : ` · ${span(sec)}${l.end ? '' : '째'}`}${s.goal_min ? ` · 목표 ${s.goal_min}분${over ? ' 넘김' : ''}` : ''}`), l.note ? h('p', plain(l.note)) : null, (l.stuck || []).map(k => h('p.drc-tone-yellow', `막힘 ${exact(k.at)}: ${plain(k.why)}`)),
        s.action === 'restore' && l.state === 'failed' ? h('div.drc-row', button('다시 하기', () => act(s.id, 'retry'))) : null); }))));
  const why = input('', { placeholder: '예: 회의가 생김' });
  body.append(h('details', h('summary', '도중에 그만두기'), h('div.drc-row', h('div.grow', why), button('그만두기', () => post('/api/exercise/stop', { note: why.value }).then(again)))));
}
function openForm(e) {
  const id = input('', { maxlength: '4' }), pw = [input('', { type: 'password' }), input('', { type: 'password' })], far = state.target.stores.some(s => s.place === 'far'), acc = input(''), sec = input('', { type: 'password' });
  return panel(e.store ? '노아가 다시 켜졌습니다. 종이의 값을 다시 넣으세요' : '복구 종이로 저장소를 엽니다', h('p.drc-note', '종이를 보고 칩니다. 이 값은 적어 두지 않습니다. 저장소를 여는 동안만 쓰고 지웁니다.'), field('종이 번호의 끝 네 글자', id), field('자료 암호 1줄 (확인 글자까지)', pw[0]), field('자료 암호 2줄 (확인 글자까지)', pw[1]), far ? [field('열쇠 이름', acc), field('열쇠 비밀값', sec)] : h('p.drc-note', '다른 장소가 없어 가까운 사본으로 합니다. 사무실이 사라진 경우의 훈련은 아닙니다.'),
    h('div.drc-row', button('열기', () => post('/api/exercise/open', { id: id.value, password: pw.map(x => x.value).join(' '), access: acc.value, secret: sec.value }).then(again), '.primary')));
}
function chooseForm(e) {
  const at = timeInput(), dbAt = timeInput(), into = input(e.choice.into || state.home, { class: 'drc-path' }), far = e.place === 'far', ok = h('div'); // 화면은 분까지만 보이므로, 권한 때를 그대로 두었으면 초까지 그대로 보낸다
  const exactAt = v => [e.choice.at, e.best, ...(e.hints || []).map(x => x.at)].find(x => x && toInput(x) === v) || fromInput(at);
  if (e.choice.at) at.value = toInput(e.choice.at);
  if (e.choice.db_at) dbAt.value = toInput(e.choice.db_at);
  for (const x of [at, dbAt, into]) x.addEventListener('input', () => ok.replaceChildren()); // 보인 것과 다른 것을 승인하지 못하게 한다
  const look = button('이대로 하면 어떻게 되나 보기', async () => {
    const c = { ...(at.value ? { at: exactAt(at.value) } : {}), ...(e.real ? { into: into.value.trim(), ...(dbAt.value ? { dbat: fromInput(dbAt) } : {}) } : {}) };
    const r = await post('/api/exercise/choose', c); await refresh(false); const n = state.exercise;
    ok.replaceChildren(h('div.drc-stack', h('h3', '승인할 내용'), h('ul', h('li', `${plain(n.where)}: ${n.choice.at ? exact(n.choice.at) + '의 모습으로' : '지금 모습으로'} 엽니다`), n.choice.auto && n.real ? h('li', '되살릴 때 저장소의 가장 새 자료부터 다시 찾고, 되살아나지 않으면 앞선 모습도 찾아봅니다. 정말로 연 때는 보고서에 적습니다') : n.choice.auto && (n.found || []).some(s => s.at !== n.best) ? h('li', '항목마다 가장 새 자료가 보이는 때가 달라, 저마다 그때의 모습으로 엽니다') : null, n.choice.db_at ? h('li', `DB는 ${exact(n.choice.db_at)}까지 되돌립니다`) : null, h('li', n.real ? `${plain(n.choice.into)} 안의 새 폴더에 되살려 남깁니다. 있던 것은 덮지 않습니다` : '시험 칸에 되살려 견준 다음 지웁니다'), n.plan.steps.filter(s => s.action === 'restore').map(s => h('li', plain(s.title))), (n.items || []).filter(i => !n.plan.steps.some(s => s.item === i.item)).map(i => h('li.drc-tone-yellow', `${plain(i.name)}: 순서표에 없어서 되살리지 않습니다`))),
      h('p.drc-note', `승인은 이 내용에만 통합니다. 하나라도 바뀌면 다시 승인해야 합니다. (${r.hash.slice(0, 12)})`), h('div.drc-row', button('승인하고 되살리기', () => post('/api/exercise/approve', { hash: r.hash }).then(again), '.primary'))));
  });
  return panel('어느 때의 모습으로 되살릴까요?', (e.hints || []).map(x => h('div.drc-row', h('p.grow', `${x.at ? exact(x.at) : '지금'}: ${plain(x.why)}`), far ? button('이때로', () => { at.value = x.at ? toInput(x.at) : ''; ok.replaceChildren(); }) : null)),
    far ? field('저장소를 여는 때 (한국 시각)', at, '비우면 지금 모습입니다. 누가 저장소를 건드렸으면 그 앞의 때를 노아가 넣어 둡니다.') : null, e.real ? [field('되살릴 곳 (이 안에 새 폴더를 만듭니다)', into), field('DB를 되돌릴 때 (한국 시각)', dbAt, '비우면 받아 둔 끝까지입니다.')] : null, h('div.drc-row', look), ok);
}
async function drawPlan(el) {
  const r = await get('/api/plan'), steps = r.plan.steps.map(s => ({ ...s })); let edit = false;
  const save = async l => { await post('/api/plan', { steps: l }); await drawPlan(el); good('순서표', '저장했습니다. 다음 훈련부터 씁니다'); };
  const draw = () => {
    const rows = steps.map((s, n) => { const t = input(s.title), g = input(s.goal_min || '', { type: 'number', min: '0', class: 'drc-short' }); t.addEventListener('input', () => { s.title = t.value; }); g.addEventListener('input', () => { s.goal_min = Number(g.value) || 0; });
      return h('tr', h('td', { 'data-label': '단계' }, edit ? t : plain(s.title)), h('td', { 'data-label': '누가' }, s.who === 'drc' ? '노아' : '사람'), h('td', { 'data-label': '목표(분)' }, edit ? g : s.goal_min || '-'), edit ? h('td', s.action === 'person' ? h('div.drc-row', button('위로', () => { if (steps[n - 1].action === 'choose') return; [steps[n - 1], steps[n]] = [steps[n], steps[n - 1]]; chain(); }), button('빼기', () => { steps.splice(n, 1); chain(); })) : null) : null); });
    el.replaceChildren(panel('순서표', (r.lacks || []).length ? h('p.drc-tone-yellow', `순서표에 없는 항목이 ${r.lacks.length}개 있습니다: ${r.lacks.map(i => label(itemOf(i))).join(', ')}. 기본으로 되돌리면 들어갑니다.`) : null,
      h('div.hn-table-wrap', h('table.hn-table.stack', h('thead', h('tr', ['단계', '누가', '목표(분)', ...(edit ? [''] : [])].map(t => h('th', t)))), h('tbody', rows))),
      h('div.drc-row', edit ? [button('사람이 하는 단계 더하기', () => { steps.splice(steps.length - 1, 0, { id: 'p' + Date.now().toString(36), title: '새 단계', who: 'person', action: 'person', goal_min: 10 }); chain(); }), button('저장', () => save(steps), '.primary'), button('그만두기', () => drawPlan(el))] : [button('고치기', () => { edit = true; draw(); }), button('기본으로 되돌리기', () => save([]))])));
  };
  const chain = () => { steps.forEach((s, n) => { s.after = n ? [steps[n - 1].id] : undefined; }); draw(); };
  draw();
}
async function drawPast(el) {
  const l = await get('/api/exercises'), view = h('div.drc-stack'), res = { ok: ['green', '모두 같음'], partial: ['yellow', '일부만'], failed: ['red', '되살리지 못함'], interrupted: ['gray', '그만둠'] };
  const openReport = async (x, csv) => { const r = await get('/api/exercise/report?' + q({ id: x.id }));
    if (csv) { const u = URL.createObjectURL(new Blob([r.csv], { type: 'text/csv;charset=utf-8' })), a = h('a', { href: u, download: `노아-훈련-${when(x.start).slice(0, 10)}.csv` }); document.body.append(a); a.click(); a.remove(); return void setTimeout(() => URL.revokeObjectURL(u), 10000); }
    const f = h('iframe.drc-paper', { title: '보고서', sandbox: 'allow-same-origin allow-modals', srcdoc: r.html }); view.replaceChildren(h('div.drc-row', button('인쇄', async () => { f.contentWindow.focus(); f.contentWindow.print(); }, '.primary')), f); view.scrollIntoView({ block: 'start' }); };
  el.replaceChildren(panel('지난 훈련', l.length ? l.map(x => h('div.drc-cell', h('div.drc-row', h('strong.grow', `${x.start.startsWith('0001') ? '언제인지 모름' : when(x.start)} · ${x.real ? '진짜 재해' : '훈련'}`), badge(...(res[x.result] || ['gray', x.result]))), h('p', plain(x.headline)), x.sealed || x.end.startsWith('0001') ? null : h('p.drc-tone-red', '끝난 뒤에 바뀐 기록입니다. 믿지 마세요.'), h('div.drc-row', button('보고서 보기', () => openReport(x)), button('표로 받기(.csv)', () => openReport(x, true))))) : h('p.drc-note', '아직 없습니다. 분기에 한 번은 해 보세요.')), view);
}

// ── 기록
function history(box) {
  const jobs = { backup: '백업', log: '변경 기록 저장', copy: '다른 장소로 복사', extend_locks: '잠금 늘리기', prune: '정리' }, res = { ok: ['green', '됨'], partial: ['yellow', '일부만'], failed: ['red', '실패'], corrupt: ['red', '깨짐'], mismatch: ['red', '다름'], interrupted: ['gray', '멈춤'], not_run: ['gray', '못 함'] };
  const whats = { read_part: '저장한 자료 읽어 보기', store_fit: '보관하는 곳 검사', lock_floor: '잠금 확인', paper: '복구 종이', clock: '시계', ack: '사람이 확인함', mark: '기준점', present: '사본이 그대로 있는지 봄', ledger: '빠진 기록', exercise: '재해 훈련' };
  const rows = [...state.runs.map(r => [r.start, jobs[r.job] || r.job, label(itemOf(r.item)), res[r.result], [r.job === 'copy' ? (r.files ? `새 조각 ${num(r.files)}개, ${size(r.bytes || 0)}` : '새로 보낼 것이 없음') : r.files ? `파일 ${num(r.files)}개, 바뀐 것 ${num(r.changed)}개` : '', ...(r.problems || []).map(p => `${p.code}${p.count ? ' ' + p.count + '개' : ''}${p.sample ? ': ' + p.sample.slice(0, 3).map(plain).join(', ') : ''}`)].filter(Boolean).join(' · ')]),
    ...state.drills.map(d => [d.start, '되살려 보기', label(itemOf(d.item)), res[d.result], `${PLACE[d.from.place]}, ${span(d.seconds.total)}`]), ...state.checks.map(c => [c.at, whats[c.what] || c.what, '', c.value.bad > 0 ? res.corrupt : c.what === 'store_fit' && c.value.lock === 'none' ? ['red', '안 잠김'] : c.what === 'lock_floor' && !c.value.ok ? res.failed : c.what === 'lock_floor' && (c.value.hidden || c.value.second) ? ['yellow', '누가 건드림'] : c.what !== 'ack' && c.value.reason ? res.failed : (c.value.gone || []).length ? ['yellow', '없어짐'] : res.ok, c.what === 'ack' ? plain(c.value.reason) : c.what === 'present' ? [(c.value.gone || []).length ? `없는 사본 ${num(c.value.gone.length)}개(정리한 것도 셈)` : '', (c.value.back || []).length ? `다시 보이는 사본 ${num(c.value.back.length)}개` : ''].filter(Boolean).join(', ') : c.what === 'ledger' ? '기록이 빠진 적이 있어 다시 되살려 봐야 합니다' : c.what === 'read_part' && c.value.reason ? '저장소를 읽지 못함: ' + plain(c.value.reason) : c.what === 'paper' ? (c.value.opened ? '종이로 열어 봄' : '글자를 확인함') : ''])].sort((a, b) => new Date(b[0]) - new Date(a[0])).slice(0, 200);
  box.append(h('div.drc', head('기록', '언제 무엇을 했나. 실패한 것도 지우지 않습니다.'), out, progressBox(), rows.length ? h('section.hn-panel', h('div.hn-table-wrap', h('table.hn-table.stack', h('thead', h('tr', ['때', '한 일', '무엇을', '결과', '자세히'].map(t => h('th', t)))), h('tbody', rows.map(([t, w, i, [c, r], d]) => h('tr', h('td', { 'data-label': '때' }, when(t)), h('td', { 'data-label': '한 일' }, w), h('td', { 'data-label': '무엇을' }, i === '없앤 항목' ? '' : i), h('td', { 'data-label': '결과' }, badge(c, r)), h('td', { 'data-label': '자세히' }, d))))))) : HN.block('empty', { title: '아직 기록이 없습니다' })));
}
function learn(box) {
  const id = location.hash.split('/')[2];
  box.append(h('div.drc.drc-learn', head('배우기', '짧게 읽고 바로 써먹는 설명입니다.'), LEARN.map(x => h('article.hn-panel', { id: 'learn-' + x.id }, h('h2', x.title), x.text.map(t => h('p', t))))));
  if (id) document.getElementById('learn-' + id)?.scrollIntoView();
}

// ── 틀
function progressBox() { return h('div.drc-progress-box', progress() || ''); }
const pages = { home, restore, drills, exercise, items, stores, paper, history, learn };
const nav = [{ id: 'now', label: '지금', icon: 'home', items: [{ id: 'home', label: '첫 화면', icon: 'home', href: '#/home' }, { id: 'items', label: '지킬 것', icon: 'box', href: '#/items' }, { id: 'stores', label: '보관하는 곳', icon: 'data', href: '#/stores' }] },
  { id: 'back', label: '되살리기', icon: 'refresh', items: [{ id: 'restore', label: '되살리기', icon: 'refresh', href: '#/restore' }, { id: 'drills', label: '되살려 보기', icon: 'check', href: '#/drills' }, { id: 'exercise', label: '재해 훈련', icon: 'list', href: '#/exercise' }, { id: 'paper', label: '복구 종이', icon: 'ticket', href: '#/paper' }] },
  { id: 'more', label: '기록과 설명', icon: 'list', items: [{ id: 'history', label: '기록', icon: 'list', href: '#/history' }, { id: 'learn', label: '배우기', icon: 'info', href: '#/learn' }] }];
function show(item) {
  at = item; page = item ? item.id : (location.hash.match(/^#\/(\w+)/) || [])[1] || 'home';
  document.title = `${item ? item.label : '노아'} · 노아`; tell();
  view.show(box => (pages[page] || home)(box));
}
let seen = '', seenEx = '';
async function refresh(draw = true) {
  if (dead) return;
  const next = await get('/api/state');
  const targetChanged = state.target.name !== next.target.name;
  // 진행량만 달라지면 첫 화면과 그 안의 입력·버튼은 그대로 둔다.
  const showProgress = (state.jobs.length || next.jobs.length) &&
    (state.load?.until !== next.load?.until || JSON.stringify(state.jobs) !== JSON.stringify(next.jobs));
  state = next;
  if (showProgress) {
    for (const b of shell.main.querySelectorAll('.drc-progress-box')) b.replaceChildren(progress() || '');
  }
  const v = state.verdict, sum = JSON.stringify([v.answer, v.cells.map(c => [c.state, c.word, c.untested]), v.paper, v.alarms, state.broken, state.load, state.runs.at(-1)?.id, state.drills.at(-1)?.id, state.done.at(-1)?.id, state.now?.slice(0, 16)]);
  if (draw && sum !== seen && page === 'home' && !document.activeElement?.closest?.('.drc input, .drc textarea, .drc-hello')) { const keep = [...out.childNodes], y = scrollY; view.show(box => home(box)); out.replaceChildren(...keep); scrollTo(0, y); }
  const ex = JSON.stringify([state.exercise, state.opened]);
  if (draw && page === 'exercise' && ex !== seenEx && !document.activeElement?.closest?.('.drc input, .drc select')) { const y = scrollY; view.show(box => exercise(box)); scrollTo(0, y); }
  seenEx = ex;
  seen = sum;
  if (targetChanged) shell?.setTarget({ name: plain(state.target.name) || '이 컴퓨터', icon: 'server' });
}
function locked(text) {
  dead = true; sessionStorage.removeItem(KEY);
  document.getElementById('app').replaceChildren(h('main.hn-page.drc', HN.block('denied', { title: '화면을 열 열쇠가 없습니다', detail: text || '터미널에서 drc ui를 치고, 나온 주소로 여세요.' })));
}
async function start() {
  const t = location.hash.match(/^#enter=([0-9a-f]{64})$/);
  if (t) {
    window.history.replaceState(null, '', '/#/home');
    const r = await fetch('/api/enter', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ ticket: t[1] }) }), v = await r.json();
    if (!r.ok) return locked(v.error);
    sessionStorage.setItem(KEY, v.key);
  }
  key = sessionStorage.getItem(KEY) || '';
  if (!key) return locked();
  state = await get('/api/state');
  if (!/^#\/\w/.test(location.hash)) window.history.replaceState(null, '', '#/home');
  shell = HN.createShell(document.getElementById('app'), { brand: { family: 'HackNyang', name: '노아', href: '#/home', mascot: { src: '/img/noah.webp', alt: '' } }, nav, routing: 'hash', storagePrefix: 'drc', lookPicker: { system: true }, target: { name: plain(state.target.name) || '이 컴퓨터', icon: 'server' }, onRoute: show, status: [h('span', `노아 ${plain(state.version)}`), h('span', '이 화면은 이 컴퓨터 안에서만 열립니다')] });
  view = HN.outlet(shell.main);
  show(nav.flatMap(n => n.items).find(i => location.hash.startsWith(i.href)) || null);
  let slow = 0;
  HN.every(1500, async () => { if (dead || (!state.jobs.length && ++slow % 6)) return; try { await refresh(); } catch (e) { if (!dead) fail('다시 읽기', e); } });
}
window.addEventListener('hashchange', () => { if (page === 'learn' && at?.id === 'learn') { const id = location.hash.split('/')[2]; if (id) document.getElementById('learn-' + id)?.scrollIntoView(); } });
start().catch(e => { if (!dead) locked(e.message); });
})();
