#!/usr/bin/env python3
"""큰 자료로 백업 → 되살려 보고 비교 → 되살리기를 재고, 자료를 지운다. 자료는 압축되지 않는 무작위 값이다.
쓰는 법: python3 -I tools/measure/measure.py <drc가 있는 폴더> <일할 빈 폴더> many|big [fresh]"""
import json, os, random, shutil, subprocess, sys, time
from pathlib import Path

prog, work, kind = Path(sys.argv[1]).resolve(), Path(sys.argv[2]).resolve(), sys.argv[3]
work.mkdir(parents=True); src = work / 'src'; src.mkdir()
env = {'HOME': str(work / 'home'), 'PATH': '/usr/bin:/bin'}; (work / 'home').mkdir()

def run(*a):
    """걸린 시간과, 이 명령과 자식들이 함께 쓴 메모리의 가장 큰 값(0.2초마다 잰 PSS의 합)"""
    t = time.monotonic(); p = subprocess.Popen([prog / 'drc', *map(str, a)], env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True); peak = 0
    while p.poll() is None:
        kids, todo = [], [p.pid]
        while todo:
            q = todo.pop(); kids.append(q)
            try: todo += [int(x) for t_ in Path(f'/proc/{q}/task').iterdir() for x in (t_ / 'children').read_text().split()]
            except OSError: pass
        s = 0
        for q in kids:
            try: s += int(next(l for l in Path(f'/proc/{q}/smaps_rollup').read_text().splitlines() if l.startswith('Pss:')).split()[1])
            except (OSError, StopIteration): pass
        peak = max(peak, s); time.sleep(0.2)
    out = p.stdout.read()
    if p.returncode: sys.exit(f'{a}: {out}')
    return round(time.monotonic() - t, 1), peak // 1024, out

try:
    r = random.Random(26)
    if kind == 'many':
        n = 100_000
        for i in range(n):
            d = src / f'{i // 1000:03}' / f'{i // 50 % 20:02}'
            if i % 50 == 0: d.mkdir(parents=True, exist_ok=True)
            (d / f'{i:06}.bin').write_bytes(r.randbytes(r.randint(200, 16000)))
    else:
        n = 1
        with open(src / 'one.bin', 'wb') as f:
            for _ in range(2048): f.write(os.urandom(1 << 20))
    size = sum(p.stat().st_size for p in src.rglob('*') if p.is_file()); os.sync()
    res = {'종류': kind, '파일': n, '크기_MB': round(size / 1e6), 'CPU': os.cpu_count(), '메모리_MB': os.sysconf('SC_PHYS_PAGES') * os.sysconf('SC_PAGE_SIZE') >> 20}
    run('add', src); run('keep', work / 'disk')
    if 'fresh' not in sys.argv: time.sleep(660)  # 노아는 지난 백업 앞 10분 안에 쓴 파일을 한 번 더 읽는다. 보통의 자료는 그보다 오래됐다. 갓 만든 자료로 재려면 끝에 fresh
    for name, cmd in (('첫 백업', 'backup'), ('두 번째 백업(바뀐 것 없음)', 'backup'), ('되살려 보고 비교', 'drill')):
        s, m, out = run(cmd); res[name] = {'초': s, '메모리_MB': m}
    if '되살려 봤음' not in out: sys.exit('초록이 아니다:\n' + out)
    led = [json.loads(l) for l in (work / 'home/.local/share/drc/ledger.jsonl').read_text().splitlines()]
    d = [e for e in led if 'drill' in json.dumps(e)[:400]][-1]
    dr = d.get('drill') or d.get('body', {}).get('drill') or d
    res['시험'] = {'files': dr.get('files'), 'seconds': dr.get('seconds'), 'result': dr.get('result')}
    res['저장소_MB'] = round(sum(p.stat().st_size for p in (work / 'disk').rglob('*') if p.is_file()) / 1e6)
    print(json.dumps(res, ensure_ascii=False, indent=1))
finally:
    subprocess.run(['chmod', '-R', 'u+w', work]); shutil.rmtree(work, ignore_errors=True)
