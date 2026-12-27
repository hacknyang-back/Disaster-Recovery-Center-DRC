#!/usr/bin/env python3
"""그 버전이 만든 작은 사본 하나를 contracts/samples/<버전>/ 에 남긴다. 뒤 버전이 옛 사본을 여는지 볼 때 쓴다.
쓰는 법: python3 -I tools/sample/make.py <drc가 있는 폴더> <버전> [PostgreSQL 폴더 [MariaDB 폴더 [MySQL 폴더 XtraBackup 폴더]]] (모두 bin)
주면 작은 DB 하나씩의 사본도 <버전>/db/, mariadb/, mysql/ 에 남긴다.
자료는 지어낸 것이고, 함께 두는 암호는 이 표본만 여는 시험용이다.
표본은 공개된다. DB의 사본과 기록에는 컴퓨터의 이름과 프로그램 폴더의 경로가 들어가므로, 이름을 바꾼 자리에서 만든다:
bwrap --dev-bind / / --tmpfs /opt --ro-bind <drc 폴더> /opt/noah --ro-bind <DB 폴더> /opt/… --unshare-user --unshare-uts --hostname sample env -i PATH=/usr/bin:/bin HOME=/tmp LANG=C.UTF-8 python3 -I tools/sample/make.py /opt/noah/bin …"""
import hashlib, html, re, shutil, subprocess, sys, tempfile, time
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
    def keep(paper, repo, out):
        words = html.unescape(re.sub(r'<[^>]*>', ' ', paper.read_text()))
        pw = re.findall(r'[12]줄\s+((?:[2-9a-z]{4}\s+){4}[2-9a-z])\s', words); assert len(pw) == 2
        shutil.copytree(repo, out / 'repo')
        (out / 'paper.txt').write_text(''.join(' '.join(x.split()) + '\n' for x in pw))
    keep(t / 'p.html', t / 'repo', out)
    (out / 'want.txt').write_text(''.join(sorted(f'{hashlib.sha256(p.read_bytes()).hexdigest()}  {p.relative_to(src)}\n' for p in src.rglob('*') if p.is_file())))
if len(sys.argv) > 3:
    pg = Path(sys.argv[3]).resolve()
    with tempfile.TemporaryDirectory() as t:
        t = Path(t); s = t / 's'; s.mkdir(); (t / 'pw').write_text('sample-root')
        sh = lambda *a, i=None: subprocess.run([str(x) for x in a], input=i, env={'HOME': str(t), 'PATH': f'{pg}:/usr/bin:/bin', 'PGPASSWORD': 'sample-root', 'LC_ALL': 'C'}, check=True, stdout=subprocess.PIPE, text=True).stdout
        sh(pg / 'initdb', '-D', t / 'pg', '-U', 'postgres', '-A', 'scram-sha-256', f'--pwfile={t / "pw"}', '--locale=C.UTF-8', '-E', 'UTF8')
        with open(t / 'pg' / 'postgresql.conf', 'a') as f: f.write(f"listen_addresses=''\nunix_socket_directories='{s}'\nmax_slot_wal_keep_size='1GB'\n")
        sh(pg / 'pg_ctl', '-D', t / 'pg', '-l', t / 'log', '-w', 'start')
        try:
            q = lambda db, x: sh(pg / 'psql', '-XAtq', '-v', 'ON_ERROR_STOP=1', '-h', s, '-U', 'postgres', '-d', db, i=x).strip()
            q('postgres', 'create database shop')
            q('postgres', "create role drc_backup login replication bypassrls password 'sample-pw'; grant pg_read_all_data, pg_monitor to drc_backup; grant execute on function pg_create_restore_point(text) to drc_backup")
            q('shop', 'create table "주문"(id int primary key, "손님" text, "금액" numeric(12,2)); insert into "주문" select i, \'손님\'||i%7, i*10.5 from generate_series(1,500) i; create table dup(a text); insert into dup values(\'A\'),(\'A\'),(\'B\')')
            drc = lambda *a, i=None: sh(prog / 'drc', *a, i=i)
            drc('add-db', s, 5432, 'drc_backup', '--pg', pg, i='sample-pw\n'); drc('keep', t / 'repo'); drc('backup'); drc('drill'); drc('paper', '--out', t / 'p.html')
            want = q('shop', 'select count(*), sum("금액"), md5(string_agg(o::text, \',\' order by id)) from "주문" o; select count(*) from dup')
        finally:
            sh(pg / 'pg_ctl', '-D', t / 'pg', '-m', 'fast', '-w', 'stop')
        (out / 'db').mkdir(); keep(t / 'p.html', t / 'repo', out / 'db'); (out / 'db' / 'want.txt').write_text(want + '\n')
for kind, n in (('mariadb', 4), ('mysql', 5)):
    if len(sys.argv) <= n: continue
    b = Path(sys.argv[n]).resolve(); tool = Path(sys.argv[6]).resolve() if kind == 'mysql' else b
    with tempfile.TemporaryDirectory() as t:
        t = Path(t); sock = t / 's'
        sh = lambda *a, i=None: subprocess.run([str(x) for x in a], input=i, env={'HOME': str(t), 'PATH': '/usr/bin:/bin'}, check=True, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True).stdout
        if kind == 'mariadb': sh(b.parent / 'scripts/mariadb-install-db', '--no-defaults', f'--basedir={b.parent}', f'--datadir={t / "d"}', '--auth-root-authentication-method=normal', '--skip-test-db')
        else: sh(b / 'mysqld', '--no-defaults', '--initialize-insecure', f'--basedir={b.parent}', f'--datadir={t / "d"}')
        more = ['--innodb-log-file-size=8M'] if kind == 'mariadb' else ['--innodb-redo-log-capacity=8M', '--mysqlx=OFF']
        srv = subprocess.Popen([str(b / ('mariadbd' if kind == 'mariadb' else 'mysqld')), '--no-defaults', f'--basedir={b.parent}', f'--datadir={t / "d"}', f'--socket={sock}', '--skip-networking', '--log-bin=binlog', '--binlog-format=ROW', '--server-id=1', f'--log-error={t / "log"}', *more])
        try:
            q = lambda x: sh(b / kind, '--no-defaults', '-uroot', f'--socket={sock}', '--default-character-set=utf8mb4', '-BN', i=x).strip()
            for _ in range(300):
                try: q('select 1'); break
                except subprocess.CalledProcessError: time.sleep(.2)
            drc = lambda *a, i=None: sh(prog / 'drc', *a, i=i)
            q(drc('db-account', kind).replace('여기에-긴-비밀번호', 'sample-pw'))
            q("create database shop character set utf8mb4; use shop; create table `주문`(id int primary key, `손님` varchar(40), `금액` decimal(12,2)) engine=InnoDB; insert into `주문` with recursive n(i) as (select 1 union all select i+1 from n where i<500) select i, concat('손님 🙂 ',i%7), i*10.5 from n; create table dup(a varchar(5)) engine=InnoDB; insert into dup values('A'),('A'),('B')")
            drc('add-db', sock, 3306, 'drc_backup', '--kind', kind, '--bin', b, '--xtrabackup', tool, i='sample-pw\n'); drc('keep', t / 'repo'); drc('backup'); drc('drill'); drc('paper', '--out', t / 'p.html')
            want = q('set group_concat_max_len=1000000; select count(*), sum(`금액`), md5(group_concat(concat_ws(0x2c,id,`손님`,`금액`) order by id)) from shop.`주문`; select count(*) from shop.dup')
        finally:
            srv.terminate(); srv.wait()
        (out / kind).mkdir(); keep(t / 'p.html', t / 'repo', out / kind); (out / kind / 'want.txt').write_text(want + '\n')
subprocess.run(['chmod', '-R', 'u+rwX', out]); print(out, sum(p.stat().st_size for p in out.rglob('*') if p.is_file()), 'B')
