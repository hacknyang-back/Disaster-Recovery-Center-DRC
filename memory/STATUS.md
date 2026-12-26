# 지금 상태

- 갱신: 2026-12-27
- 가지: `common/0.1`. main은 그대로. **아직 아무 버전도 발행하지 않았다**
- 하는 일: 0.1 공통 뼈대. 기능은 다 만들었고 발행 전 점검에서 멈췄다(사용 한도)

## 된 것
- 판정, 기록장, Kopia 어댑터, 시험 칸, 백업, 되살려 보기, 되살리기, 복구 종이, `drc rescue`, 화면(디자인 넷), 설치 스크립트, 배포 묶음
- 시험: 부분마다 통과. 화면 흐름, 화면의 문, 비밀 유출, 강제 종료, 새 HOME 설치, 사용자 서비스 설치까지. **발행 직전의 전체 시험은 아직**
- 잰 것: 파일 10만 개(811MB), 2GB 파일 하나. 값은 README
- 문서: README, CHANGELOG, DESIGN 0.6, `docs/windows/STATUS.md`, 자리마다 TO_VERIFY

## 다음
1. 보안 점검에서 나온 16개를 고친다. 내용은 `memory/private/review-0.1.md`(이 컴퓨터에만 있다). 다섯은 발행을 막는다
2. "거짓 초록 찾기" 점검은 보고 전에 멈췄다. 다섯 가지를 재현했다고 한다. `memory/private/`의 기록을 읽고 하나씩 다시 확인한다. 발행을 막는다
3. 고친 곳의 시험을 더하고, README의 "덮는 길이 없다"가 맞는지 다시 본다
4. 표본 `contracts/samples/0.1.0`(`tools/sample/make.py`), 화면 다시 찍기, 전체 시험
5. DEVLOG, LOG 세 줄, ROADMAP의 "하는 중", CHANGELOG 날짜 → main에 합치고 v0.1.0 발행 → 공개 파일을 받아 확인
6. 그다음 0.2 PostgreSQL → 0.4 → 0.5

- 도구: `. ~/.local/share/drc-dev/env.sh`
- 막힌 곳: 없음
