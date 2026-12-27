#!/usr/bin/env python3
"""공통의 화면 시험(tools/shots)을 Windows에서 돌린다. 다른 것은 둘뿐이다.
 - chmod(0)으로는 Windows에서 읽기를 막지 못하므로, 그때만 폴더 권한(icacls)으로 막는다
 - 브라우저는 Windows에 든 Edge를 쓴다
쓰는 법: python screen.py drc.exe 찍을폴더"""
import os, pathlib, re, runpy, subprocess, sys

drc, out = sys.argv[1], pathlib.Path(sys.argv[2])
root = pathlib.Path(r'C:\noah-screen'); docs, disk, back = root / '사무실 문서', root / '외장 디스크', root / '꺼낸 것'
for d in (docs / '거래처' / '2026년', disk, back): d.mkdir(parents=True, exist_ok=True)
for n, t in {'계약서.txt': '계약', '거래처/주소록.csv': '가,나\n' * 50, '거래처/2026년/😀 영수증.txt': '1'}.items(): (docs / n).write_text(t, encoding='utf-8')
os.environ['DRC_CHROMIUM'] = next(p for p in (os.path.join(os.environ[v], r'Microsoft\Edge\Application\msedge.exe') for v in ('ProgramFiles(x86)', 'ProgramFiles')) if os.path.exists(p))

plain = pathlib.Path.chmod
def chmod(self, mode, **k):
    if mode: subprocess.run(['icacls', str(self), '/remove:d', '*S-1-1-0'], check=True, stdout=subprocess.DEVNULL)
    else: subprocess.run(['icacls', str(self), '/deny', '*S-1-1-0:(RD)'], check=True, stdout=subprocess.DEVNULL)
pathlib.Path.chmod = chmod

def address():
    said = subprocess.run([drc, 'ui'], capture_output=True, encoding='utf-8', check=True).stdout
    return re.search(r'http://127\.0\.0\.1:\d+/#enter=\S+', said)[0]

def go(script, *args):
    sys.argv = [script, address(), *map(str, args)]
    try: runpy.run_path(str(pathlib.Path(__file__).parents[3] / 'tools' / 'shots' / script), run_name='__main__')
    except SystemExit as e: return int(e.code or 0)
    return 0

bad = go('shots.py', out / 'hello', 'home', '--hello')
bad += go('flow.py', docs, disk / '노아', back, out / 'flow')
bad += go('shots.py', out / 'pages')
pathlib.Path.chmod = plain
sys.exit(bad)
