# 함께 쓰는 것

노아의 코드는 `LICENSE`를 따릅니다. 아래는 남이 만든 것이고, 저마다의 라이선스를 따릅니다.

| 이름 | 하는 일 | 라이선스 | 어떻게 들어오나 |
|---|---|---|---|
| [Kopia](https://github.com/kopia/kopia) 0.23.1 | 백업 엔진. 암호로 잠그고 나눠 저장한다 | Apache-2.0 | 설치할 때 공식 배포처에서 받아 SHA-256을 확인한다. 배포 묶음에는 들어 있지 않다 |
| [HackNyang Shared Foundation](https://github.com/hacknyang-back/Shared-Foundation-HSF) 1.3.0 | 화면의 틀 | `web/static/hn/LICENSE`, `NOTICE` | 실행 파일 안 |
| Pretendard, JetBrains Mono | 글꼴 | SIL OFL 1.1 (`web/static/hn/fonts/`) | 실행 파일 안 |
| [jsonschema](https://github.com/santhosh-tekuri/jsonschema) v6 | 자료 약속 검사 | Apache-2.0 | 시험과 도구 |
| golang.org/x/sys, x/term, x/text | 운영체제 부르기, 암호를 안 보이게 치기 | BSD-3-Clause | 실행 파일 안 |
| [rsc.io/qr](https://pkg.go.dev/rsc.io/qr) | 복구 종이의 QR | BSD-3-Clause | 실행 파일 안 |
| [pgx](https://github.com/jackc/pgx) 5.14.0 (접속하는 부분만), pgpassfile, pgservicefile | PostgreSQL에 말 걸기 | MIT | 실행 파일 안 |
| PostgreSQL의 `pg_basebackup`, `pg_receivewal`, `pg_verifybackup`, `pg_waldump`, `pg_amcheck`와 서버 | DB를 뜨고 되살린다 | PostgreSQL License | **넣지 않는다.** 이 컴퓨터에 깔린 것을 쓴다. 서버와 주 버전이 같아야 한다 |
| [go-sql-driver/mysql](https://github.com/go-sql-driver/mysql) 1.11.0 | MariaDB와 MySQL에 말 걸기 | MPL-2.0. 고치지 않고 쓴다. 소스는 왼쪽 주소에 있다 | 실행 파일 안 |
| filippo.io/edwards25519 1.2.0 | 위의 것이 쓰는 암호 셈 | BSD-3-Clause | 실행 파일 안 |
| MariaDB의 서버와 `mariadb-backup`, `mariadb-binlog`, `mariadb` | DB를 뜨고 되살린다 | GPL-2.0 | **넣지 않는다.** 이 컴퓨터에 깔린 것을 쓴다 |
| MySQL 8.4의 서버와 `mysqlbinlog`, `mysql`, [Percona XtraBackup](https://github.com/percona/percona-xtrabackup) 8.4 | DB를 뜨고 되살린다 | GPL-2.0 | **넣지 않는다.** 이 컴퓨터에 깔린 것을 쓴다 |
| Go 1.27.5 | 언어와 기본 라이브러리 | BSD-3-Clause | 실행 파일 안 |
