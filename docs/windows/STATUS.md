# Windows 자리의 현황

리눅스 자리가 만든 첫 모양이다. **`v0.1.0` 태그를 받은 다음부터 Windows 자리가 이 글을 새로 쓴다.**

- 갱신: 2026-12-26 (리눅스 자리)
- 하는 일: 0.3 Windows 간편. 아직 시작하지 않았다
- 가지: `windows/0.3` 처럼 짓는다. `go run ./tools/check_paths`가 남의 폴더를 고쳤는지 본다

## 읽는 순서

1. `ROADMAP.md`의 0.3, `DESIGN.md`의 16장(두 자리의 약속)과 0.6절(만들면서 바꾼 것)
2. `contracts/README.md`, 그다음 `internal/platform/platform.go`와 빈 틀 `internal/platform/windows/windows.go`
3. 본보기로 `internal/platform/linux/`

## 해야 하는 일

1. `internal/platform/windows/windows.go`의 `ErrNotYet`을 하나씩 채운다. 못 하는 것을 된 척하지 않는다. 떼어 놓지 못하면 `ErrNoIsolation`이고 화면에는 "모름"이 나온다
2. **첫 일:** 노아가 만든 VSS 사본의 경로를 Kopia가 읽는지 본다(`Freeze`가 준 경로가 `BackupSpec.ReadFrom`으로 간다). `Frozen.Exact`가 참이면 백업 도중에 바뀐 파일이 없어야 한다
3. `SandboxSpec`의 `Bind`는 바깥의 자리와 칸 안에서 부를 이름을 따로 준다. 이름을 바꿔 붙일 수 없는 방법을 쓰면 `Host`와 `In`이 같을 때만 되고, 다르면 `ErrNoIsolation`을 돌려준다. 그때 필요한 것을 `REQUESTS.md`에 적는다
4. 떼어 놓은 칸의 프로그램은 일을 시작하기 전에 `Probe.Try()`로 막혀야 할 일을 정말 해 보고 `Proof`를 함께 돌려준다. 리눅스는 칸을 만드는 쪽이 이것을 한다
5. 폴더 비교에 네트워크 끊기를 못 하면 기록에 `not_needed`라고 적는다(DESIGN 8.2). 원본에 쓸 수 없는지는 꼭 확인한다
6. PC는 늘 켜져 있지 않다. 일정의 `always_on: false`는 약속에만 있고 **계산은 아직 없다.** "예정한 백업이 제때 돌았나"를 켜져 있던 시간으로 세는 일은 공통이라 `docs/windows/REQUESTS.md`에 부탁하면 리눅스 자리가 만든다
7. 리눅스에만 있는 안전장치의 Windows 짝을 만든다. 지금은 빈 틀이라 **막아 주지 않는다**
   - `internal/proc/fence_other.go`: 되살리는 엔진이 새 폴더 밖에 쓰지 못하게 하는 울타리. 없으면 `ErrNoFence`이고 사본 속 이름 확인만 남는다
   - `internal/manifest/ctime_other.go`: 파일의 상태가 바뀐 시각(NTFS의 ChangeTime). 없으면 크기와 수정 시각을 그대로 두고 내용만 바꾼 파일을 놓친다
   - `Platform.Forget`: 방금 쓴 저장소의 파일을 메모리에서 내보낸다. 빈 틀은 아무것도 하지 않는다. 그러면 시험이 디스크가 아니라 메모리를 읽을 수 있다
   - 같은 파일의 `openPlain`: 보통 파일만, 링크를 따라가지 않고 연다
   - 사본 속 이름의 확인(`internal/engine/kopia`의 `safeNames`)은 `/`만 본다. Windows의 `\`, `C:`, `CON`, 끝의 점과 빈칸도 봐야 한다
8. `contracts/tests/expect_windows.json`을 실제에 맞게 고친다. 시험을 건너뛰지 않고 기대값을 적는다

## 리눅스에서 데어 본 것

- Kopia는 원본에 있는 `.kopiaignore`와 `CACHEDIR.TAG`를 말없이 따라 파일을 뺀다. 어댑터가 끄고, 껐는지 다시 읽는다. Windows에서도 C1로 본다
- 유닉스 소켓의 경로는 108바이트까지다. 이름이 긴 폴더에서 켜지지 않았다. named pipe에도 이름 길이의 끝이 있다
- 화면의 열쇠는 쿠키에 두지 않는다. 같은 컴퓨터의 다른 포트에도 간다
- 종료 코드 0을 믿지 않는다. 백업 뒤 사본 목록을 다시 읽는다

## 시험 자료

- `contracts/examples/`: 읽혀야 하는 예와 거절해야 하는 예
- `contracts/samples/0.1.0/`: 리눅스에서 만든 작은 사본. Windows에서도 열려야 한다(파일 이름은 한글이고 Windows에서 쓸 수 있는 글자뿐이다)
- 엔진의 경로를 `DRC_TEST_KOPIA`에 적고 `go test ./...`
