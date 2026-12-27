# Windows 자리의 현황

- 갱신: 2026-12-27 (Windows 자리)
- 가지: `windows/0.3`. `go run ./tools/check_paths`가 남의 폴더를 고쳤는지 본다
- 버전: **v0.3.0** Windows 간편. 폴더와 외장 디스크를 고르면 백업하고, 날짜를 골라 되살리고, 되살려서 견준 것만 초록이다
- 발행한 뒤 확인: 공개된 설치 파일을 GitHub의 Windows가 새로 받아 설치부터 되살리기, 다른 PC에서 열기까지 돌렸다. 넣은 154개 가운데 147개가 똑같이 돌아왔고, 담지 못한다고 미리 적은 7개는 그렇게 말했다. 확인 184개 모두 맞음

## 어디에 무엇이 있나

| 자리 | 무엇 |
|---|---|
| `internal/platform/windows/` | VSS(`vss.go`), 시험 칸(`room.go`), 권한(`acl.go`), 부탁한 사람(`caller.go`), 더한 사람이 읽을 수 있는지(`reader.go`), 폴더 쥐기(`hold.go`), 통로, DPAPI, 공유 폴더 |
| `internal/app/*_windows.go` | 백업의 순서(`backup_windows.go`), 화면의 부탁을 먼저 확인하는 곳(`serve_windows.go`), 담지 않을 것 고르기(`people_windows.go`) |
| `internal/proc/*_windows.go` | 엔진의 쓰기 울타리, 엔진의 오류 말 옮기기 |
| `cmd/drc/*_windows.go` | 명령 |
| `packaging/windows/` | 설치 파일(`setup`), 서비스(`service`), 만들기(`build`), 끝까지 시험(`e2e`), 화면 시험(`screen`), 결과 세기(`report`) |
| `.github/workflows/windows.yml` | 리눅스 시험, Windows 시험, VSS 치우기, 설치부터 되살리기, 다른 PC, 화면. 손으로 켤 때 `tag`를 주면 공개된 파일로 돈다 |

## 이어서 하는 사람에게

1. 시험: `DRC_TEST_KOPIA`에 엔진의 경로를 적고 `go test ./...`. 관리자가 필요한 것은 GitHub에서만 돈다
2. 만들기: `go run ./packaging/windows/build`
3. 공통에서 베낀 곳이 있다(`backup_windows.go`, `internal/engine/kopia/long_windows.go`). 원문이 바뀌면 `TestCopiedFromCommon`이 떨어진다. 바뀐 것을 옮기고 지문을 고친다
4. 공통에 부탁한 것은 [REQUESTS.md](REQUESTS.md), 해 보지 못한 것은 [TO_VERIFY.md](TO_VERIFY.md), 배운 것은 [LEARNED.md](LEARNED.md)

## 다음 할 것

1. 0.4(다른 장소)의 약속 시험을 Windows에서도 통과한다
2. 진짜 외장 디스크와 Windows 10에서 해 본다
3. 부탁한 것이 공통에 들어오면 Windows에만 있는 베낀 코드를 지운다
