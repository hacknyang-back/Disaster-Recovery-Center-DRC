#!/usr/bin/env python3
"""사람이 하는 대로 화면을 눌러 본다: 처음 시작 → 첫 백업 → 되살려 보기 → 복구 종이 확인 → 파일 하나 되살리기.
쓰는 법: python3 tools/shots/flow.py '<drc ui가 준 주소>' 지킬폴더 보관할곳 되살릴윗폴더 [사진폴더]"""
import os, re, sys
from pathlib import Path
from playwright.sync_api import sync_playwright, expect

url, src, dst, back = sys.argv[1:5]; shots = Path(sys.argv[5]) if len(sys.argv) > 5 else None; bad = []
def snap(g, n):
    if shots: shots.mkdir(parents=True, exist_ok=True); g.screenshot(path=shots / f'flow-{n}.png', full_page=True, mask=[g.locator('iframe.drc-paper, input[type=password]')])
with sync_playwright() as p:
    b = p.chromium.launch(executable_path=os.environ.get('DRC_CHROMIUM')); g = b.new_context(viewport={'width': 1280, 'height': 860}).new_page()
    g.on('pageerror', lambda e: bad.append(str(e))); g.on('console', lambda m: m.type == 'error' and bad.append(m.text)); g.on('dialog', lambda d: d.accept())
    g.goto(url); expect(g.get_by_text('안녕하세요, 노아입니다')).to_be_visible(timeout=15000)
    assert 'enter' not in g.url, '한 번 쓰는 표가 주소에 남았다'
    boxes = g.locator('.drc-hello input'); boxes.nth(0).fill(src); boxes.nth(1).fill(dst); snap(g, '1')
    g.get_by_role('button', name='시작', exact=True).click()
    expect(g.locator('.hn-badge', has_text='되살려 봤음').first).to_be_visible(timeout=120000); snap(g, '2')
    assert '다른 장소에 보관한 사본이 없습니다' in g.locator('.drc-answer').inner_text()
    g.goto(url.split('/#')[0] + '/#/paper'); g.get_by_role('button', name=re.compile('복구 종이 만들기')).click()
    # 인쇄용 프레임은 화면과 사진에 드러나면 안 된다. 두 줄을 모두 읽고 실제 열기까지 확인한다.
    g.locator('iframe.drc-paper[hidden]').wait_for(state='attached', timeout=15000)
    if g.locator('iframe.drc-paper').is_visible(): raise RuntimeError('인쇄 전용 영역이 보입니다')
    expect(g.get_by_role('button', name='인쇄', exact=True)).to_be_visible()
    f = g.frame_locator('iframe.drc-paper')
    f.locator('.pw').nth(1).wait_for(state='attached', timeout=15000)
    if f.locator('.pw').count() != 2: raise RuntimeError('인쇄 정보 형식 오류')
    lines = [re.sub(r'^\s*\d줄\s*', '', t).split() for t in f.locator('.pw').all_inner_texts()]; snap(g, '3')
    groups = [x for l in lines for x in l[:4]]; tail = re.search(r'종이 번호\s+(\S+)', f.locator('body').inner_text())[1][-4:]
    test = g.locator('section.hn-panel', has_text='1. 인쇄가 제대로 됐나요')
    for l in test.locator('label').all():
        if '종이 번호' in l.inner_text(): l.locator('input').fill(tail); continue
        m = re.search(r'암호 (\d)줄의 (\d)번째', l.inner_text()); l.locator('input').fill(groups[(int(m[1]) - 1) * 4 + int(m[2]) - 1])
    test.get_by_role('button', name='확인').click(); expect(g.get_by_text('글자가 맞습니다')).to_be_visible(timeout=15000)
    two = g.locator('section.hn-panel', has_text='2. 종이만 보고 정말 열리나요').locator('input')
    two.nth(0).fill(tail)
    for n in (0, 1): two.nth(n + 1).fill(' '.join(lines[n]))
    g.get_by_role('button', name='종이로 열어 보기').click(); expect(g.get_by_text('열렸습니다. 사본')).to_be_visible(timeout=30000); snap(g, '4')
    g.goto(url.split('/#')[0] + '/#/restore'); g.get_by_role('button', name='펼치기').first.click()
    g.get_by_label('되살릴 곳', exact=False).fill(back); g.get_by_role('button', name='전부 되살리기').click()
    expect(g.get_by_text(re.compile('내용이 백업할 때와 모두 같습니다'))).to_be_visible(timeout=60000); snap(g, '5')
    # 파일 하나를 읽지 못하면 백업도 되살려 보기도 초록으로 알리지 않는다
    if not Path(src).is_dir(): print('NOT RUN: 읽지 못하는 파일 (노아가 다른 이름의 칸에서 돌아 지킬 폴더에 닿지 못함)')
    else:
        lost = next(x for x in sorted(Path(src).rglob('*')) if x.is_file()); mode = lost.stat().st_mode; lost.chmod(0)
        try:
            g.goto(url.split('/#')[0] + '/#/home'); g.get_by_role('button', name=re.compile('지금 백업')).first.click()
            expect(g.locator('.hn-result[data-status=unverified]', has_text='백업')).to_be_visible(timeout=60000)
            g.goto(url.split('/#')[0] + '/#/drills'); g.get_by_role('button', name=re.compile('되살려 보기')).first.click()
            expect(g.locator('.hn-result[data-status=unverified]', has_text='되살려 보기')).to_be_visible(timeout=60000); snap(g, '6')
        finally: lost.chmod(mode)
    g2 = b.new_context().new_page(); g2.goto(url); expect(g2.get_by_text('화면을 열 열쇠가 없습니다')).to_be_visible(timeout=10000)  # 표는 한 번만
    b.close()
bad = [x for x in bad if '401' not in x]
print('\n'.join(bad) or '화면 흐름: 됨'); sys.exit(bool(bad))
