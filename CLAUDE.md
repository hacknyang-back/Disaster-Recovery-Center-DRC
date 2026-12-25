# 노아 (Noah) · 재해복구 센터 DRC

제품: DRC / 백업 복원 재해복구 데이터베이스 저장소 암호 / 웹, root 권한, Windows

## 시작할 때

1. `sh memory/gate.sh start`를 돌리고 나온 한 장을 읽는다. 앞서 만든 제품들이 덴 일이다. 없다고 나오면 그대로 일한다.
2. `memory/STATUS.md`를 읽고 `git log -3`과 맞춰 본다. 다르면 실제가 맞다. 적힌 할 일은 참고이고, 시킨 일만 한다.

## 끝날 때

1. `memory/STATUS.md`를 새로 쓴다. 30줄 안.
2. 발행한다면 `memory/LOG.md` 맨 위에 그 버전의 세 줄을 쓰고, 코드를 커밋한 다음 `sh memory/gate.sh test 시험명령`을 돌린다. 시험 줄은 이 명령만 적는다.
3. 커밋하고 태그를 `git push origin v0.1.0`으로 올린 뒤 Release를 만든다. 세 줄이나 시험이 없으면 push가 막힌다. `--no-verify`로 건너뛰거나 `gh release create`로 태그를 만들지 않는다.

## 적는 곳

- 이 저장소는 공개다. **안 고친 약점, 집과 VM의 주소, 계정**은 `memory/private/`에만 적는다. Git에 올라가지 않는다. 고친 약점은 숨기지 않고 LOG와 개발 기록에 적는다.
- 한 장에 나온 글을 공개 파일에 옮기지 않는다.
- 전에 정한 것은 `grep -n 낱말 memory/LOG.md`로 찾는다. 통째로 읽지 않는다.

## 이 제품

- 만드는 순서와 완료 기준은 `ROADMAP.md`, 왜 그렇게 하는지는 `DESIGN.md`. 하는 일에 해당하는 곳만 읽는다.
- 되살려서 원본과 비교하지 않은 것은 초록이 아니라 "모름"이다.
- `memory/`는 리눅스 자리가 고친다. Windows 자리는 현황을 `docs/windows/STATUS.md`에 쓰고, 자기가 발행하는 버전의 세 줄만 `memory/LOG.md`에 쓴다.
