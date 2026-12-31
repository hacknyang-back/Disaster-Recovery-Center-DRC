# Windows 자리의 현황

- 갱신: 2027-01-01 (Windows 자리)
- 작업 가지 `feature/noah-windows-remote-backup` · 기준 `4e06a53`
- 개발 중인 Windows 0.4는 가까운 백업과 S3 전송을 나란히 실행한다. 설정, 잠금 확인, 이어 보내기, 복원과 결과 확인은 공통 엔진과 화면을 쓴다.
- 배포판 **v0.3.0** Windows 간편. 폴더와 외장 디스크를 고르면 백업하고, 날짜를 골라 되살리고, 되살려서 견준 것만 초록이다
- 0.4 개발판에서 v0.3.0 태그로 만든 4 MiB 합성 백업을 열어 가까운 곳과 S3 양쪽에서 복원하고 바이트를 대조했다.
- 0.3 발행 뒤 확인: 공개된 설치 파일을 GitHub의 Windows가 새로 받아 설치부터 되살리기, 다른 PC에서 열기까지 돌렸다. 넣은 154개 가운데 147개가 똑같이 돌아왔고, 담지 못한다고 미리 적은 7개는 그렇게 말했다. 확인 184개 모두 맞음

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

1. 시험용 임시 폴더는 현재 계정만 쓸 수 있게 준비한다. `DRC_TEST_KOPIA`에 엔진 경로를 적고 Git의 `usr\bin`을 시험 프로세스 PATH에 더한다(옛 상태를 재현할 때 cp 사용). PowerShell에서 `$skip = go run ./packaging/windows/report -skip` 다음 `go test -count=1 -timeout 55m -skip $skip ./...`로 Windows 짝 시험을 돌린다.
   - 원격 시험은 `DRC_TEST_MINIO`, `DRC_TEST_MC`에 minio.exe와 mc.exe의 절대 경로가 필요하다. `go test -count=1 -run 'TestWindows(Remote|TransferRetry|SeparateLanes)' ./internal/app`이 임시 폴더와 127.0.0.1에서만 돈다.
2. 만들기: `go run ./packaging/windows/build`
3. 공통에서 베낀 곳이 있다(`backup_windows.go`, `internal/engine/kopia/long_windows.go`). 원문이 바뀌면 `TestCopiedFromCommon`이 떨어진다. 바뀐 것을 옮기고 지문을 고친다
4. 공통에 부탁한 것은 [REQUESTS.md](REQUESTS.md), 해 보지 못한 것은 [TO_VERIFY.md](TO_VERIFY.md), 배운 것은 [LEARNED.md](LEARNED.md)

## 0.4 시험

`8be92fa` 기준 회귀시험은 재시험을 합해 339건 통과, 11건 NOT RUN이다. [개발 기록](../DEVLOG.md)에 환경과 성능 측정 범위를 적었다.

Windows에서 로컬 MinIO에 올려 Windows에서 복원하고 격리 검증했다. C8은 삭제 거절과 손상 충돌, C9는 모든 객체를 숨긴 뒤 복구 종이로 이전 시점 복원을 확인했다. 전송 중 연결 끊김과 공간 부족 응답 뒤 이미 받은 자료 조각을 다시 올리지 않았다.

## 다음 할 것

1. C7의 다른 운영체제 복원, 실제 클라우드, 관리자 VSS와 공유 폴더 시험은 이번에 **NOT RUN**.
2. 진짜 외장 디스크와 Windows 10에서 해 본다
3. 부탁한 것이 공통에 들어오면 Windows에만 있는 베낀 코드를 지운다
