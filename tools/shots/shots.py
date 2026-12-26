#!/usr/bin/env python3
"""화면을 디자인 넷 × 밝기 둘 × 폭 둘로 찍고, 넘치는 곳과 콘솔 오류를 찾는다.
쓰는 법: python3 tools/shots/shots.py '<drc ui가 준 주소>' 찍을폴더 [화면,화면…] [--hello]"""
import json, os, sys
from pathlib import Path
from playwright.sync_api import sync_playwright

url, out = sys.argv[1], Path(sys.argv[2]); out.mkdir(parents=True, exist_ok=True)
pages = (sys.argv[3] if len(sys.argv) > 3 and not sys.argv[3].startswith('--') else 'home,items,stores,restore,drills,paper,history,learn').split(',')
base = url.split('/#')[0]; bad = []
with sync_playwright() as p:
    b = p.chromium.launch(executable_path=os.environ.get('DRC_CHROMIUM')); c = b.new_context(viewport={'width': 1280, 'height': 860}, device_scale_factor=1); g = c.new_page()
    g.on('console', lambda m: m.type == 'error' and bad.append('콘솔: ' + m.text)); g.on('pageerror', lambda e: bad.append('오류: ' + str(e)))
    g.goto(url); g.wait_for_selector('.hn-page-head, .drc-hello, .drc-answer', timeout=15000)
    for design in ('ember', 'classic', 'arena', 'dense'):
        for theme in ('light', 'dark'):
            assert g.evaluate('async ([d, t]) => { HN.setTheme(t); return await HN.setDesign(d) !== false; }', [design, theme]), design
            for width in (1280, 390):
                g.set_viewport_size({'width': width, 'height': 860 if width > 600 else 844})
                for name in pages:
                    g.goto(f'{base}/#/{name}'); g.wait_for_timeout(300 if name != 'restore' else 1800)
                    over = g.evaluate("""() => { const w = document.documentElement.clientWidth, l = []; if (document.documentElement.scrollWidth > w + 1) l.push('가로로 넘침 ' + document.documentElement.scrollWidth);
                      for (const e of document.querySelectorAll('.drc *, .drc-hello *')) { const r = e.getBoundingClientRect(); if (r.width && r.right > w + 1 && !e.closest('.hn-table-wrap')) { l.push(e.tagName + '.' + e.className + ' ' + (e.textContent || '').slice(0, 30)); if (l.length > 3) break; } } return l; }""")
                    if over: bad.append(f'{design}/{theme}/{width}/{name}: {over}')
                    g.screenshot(path=out / f'{name}-{design}-{theme}-{width}.png', full_page=True)
    b.close()
print(json.dumps(bad, ensure_ascii=False, indent=1) if bad else '넘친 곳과 콘솔 오류 없음'); sys.exit(bool(bad))
