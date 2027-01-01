# 지금 상태

- 갱신: 2027-01-01
- 발행: **v0.1.0, v0.2.0, v0.4.0, v0.5.0, v0.6.0**(리눅스), **v0.3.0**(Windows, 다른 자리). 주소는 저장소의 Releases
- 하는 일: Windows 0.4.1 공통 의존성 통합. Linux 0.6.0 및 DB 복구를 함께 검사한다

## 된 것
- 0.1, 0.2: 폴더와 PostgreSQL 백업, 되살려 보기, 시각 골라 되돌리기, 복구 종이, 화면, 설치. 옛 사본 표본(`contracts/samples/`)
- 0.4: 다른 장소로 자체 복사, 잠금 검사와 늘리기, 공격 전으로 열기, "사무실이 불탔다" 시험, 요금
- 0.5: 재해 훈련, 순서표, 한 장 보고서, 5분 시연 프로그램(`tools/demo`)
- 0.6: MariaDB 11.8과 MySQL 8.4에서도 0.2와 0.5의 것이 된다. 진짜 서버로 하는 시험은 GitHub의 `db`가 돌린다
- Windows 자리의 부탁에 대한 답은 `docs/windows/REQUESTS.md`

## 다음
1. 0.7: 관리 서버
2. Windows 자리의 나머지 부탁은 `docs/windows/REQUESTS.md`의 "공통의 답"에 적은 때에
3. 로드맵 후보에서 먼저: 백업 대상에 없는 새 폴더 알려 주기

- 도구: `. ~/.local/share/drc-dev/env.sh`(PostgreSQL, MariaDB, MySQL, XtraBackup)
- 막힌 곳: 없음. 사람과 실제 클라우드의 확인은 `docs/common/TO_VERIFY.md`, 다른 서버와 배포판은 `docs/linux/TO_VERIFY.md`
