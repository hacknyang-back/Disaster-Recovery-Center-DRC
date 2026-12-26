#!/usr/bin/env python3
"""그 버전이 만든 작은 사본 하나를 contracts/samples/<버전>/ 에 남긴다. 뒤 버전이 옛 사본을 여는지 볼 때 쓴다.
쓰는 법: python3 -I tools/sample/make.py <drc가 있는 폴더> <버전>
자료는 지어낸 것이고, 함께 두는 암호는 이 표본만 여는 시험용이다."""
import hashlib, html, re, shutil, subprocess, sys, tempfile
from pathlib import Path

prog, v = Path(sys.argv[1]).resolve(), sys.argv[2]
out = Path(__file__).resolve().parents[2] / 'contracts' / 'samples' / v; out.mkdir(parents=True)
with tempfile.TemporaryDirectory() as t:
    t = Path(t); src = t / '표본 자료'
    for n, b in {'주문/2026-12.csv': '번호,물건,금액\n1,사과,3000\n2,배,5000\n2,배,5000\n', '한글 이름.txt': '노아의 표본\n' * 50, '빈 파일': '', '깊은/안쪽/폴더/끝.txt': '끝'}.items():
        p = src / n; p.parent.mkdir(parents=True, exist_ok=True); p.write_text(b)
    (src / '무작위.bin').write_bytes(b''.join(hashlib.sha256(bytes([i])).digest() for i in range(200)))
    run = lambda *a: subprocess.run([prog / 'drc', *map(str, a)], env={'HOME': str(t), 'PATH': '/usr/bin:/bin'}, check=True, capture_output=True, text=True).stdout
    got = run('version').strip()
    if got != v: sys.exit(f'실행 파일의 버전은 {got}')
    run('add', src); run('keep', t / 'repo'); run('backup'); run('drill'); run('paper', '--out', t / 'p.html')
    words = html.unescape(re.sub(r'<[^>]*>', ' ', (t / 'p.html').read_text()))
    pw = re.findall(r'[12]줄\s+((?:[2-9a-z]{4}\s+){4}[2-9a-z])\s', words); assert len(pw) == 2
    shutil.copytree(t / 'repo', out / 'repo')
    (out / 'paper.txt').write_text(''.join(' '.join(x.split()) + '\n' for x in pw))
    (out / 'want.txt').write_text(''.join(sorted(f'{hashlib.sha256(p.read_bytes()).hexdigest()}  {p.relative_to(src)}\n' for p in src.rglob('*') if p.is_file())))
subprocess.run(['chmod', '-R', 'u+rwX', out]); print(out, sum(p.stat().st_size for p in out.rglob('*') if p.is_file()), 'B')
