# Windows에서 확인한 것과 못 한 것

"NOT RUN"은 해 보지 않았다는 말입니다. 안 된다는 뜻도, 된다는 뜻도 아닙니다.

## Windows 0.4.1

기존 v0.3.0 발행 시험과 별개입니다. 같은 PC의 MinIO에서 원격 복원, C8과 C9는 통과했습니다. 0.4.1 통합 코드에서는 Windows → Linux C7을 같은 MinIO에서 실행했습니다. Linux → Windows도 별도 빈 저장소를 통해 검산했습니다. 다른 컴퓨터의 versitygw, 실제 클라우드는 **NOT RUN**입니다. 로컬 비관리자 시험과 GitHub 일회용 관리자 시험을 [따로 기록](STATUS.md)합니다.

### Windows 0.4.1 검증 경계

[최종 일회용 실행](https://github.com/hacknyang-back/Disaster-Recovery-Center-DRC/actions/runs/53161276838)에서 관리자 VSS, 공유 폴더, 가상 디스크, 업그레이드, 설치와 별도 PC 복구를 실행했습니다. 결과는 [현황](STATUS.md)에 있습니다. `windows.yml`에 태그를 주지 않으면 후보를 빌드합니다. `upgrade`는 같은 실행의 설치 파일과 SHA-256으로 고정한 공개 v0.3.0 설치 파일을 사용합니다. 복구 정보 전달은 설치와 별도 PC 시험을 같은 실행에서 함께 시작해야 합니다. 실패한 작업만 재실행하면 새 일회용 인증서와 암호문이 맞지 않을 수 있습니다.

[공개 설치 파일 시험](https://github.com/hacknyang-back/Disaster-Recovery-Center-DRC/actions/runs/53183616147)은 같은 워크플로의 tag에 v0.4.1을 지정한 실행입니다. 공개판과 후보의 시험을 섞어 세지 않습니다. 실제 하드웨어와 사용자가 필요한 항목은 아래에 따로 적었습니다.

### 2027-01-02 재현 조건

두 C7 환경 변수 DRC_TEST_C7_RUNNER와 DRC_TEST_C7_SOURCE를 각각 검증한 일회용 장치의 절대 경로로 설정한다. MinIO와 MC, Kopia를 준비한 뒤 저장소 루트에서 packaging/windows/verify.ps1을 실행한다. 명령과 장치 구성은 아래에 적었다. noahmeasure 시험은 별도로 실행한다. DRC_TEST_BROWSER_DIR에 최종 ZIP의 프로그램, 시험용 Chromium과 playwright-core를 둔다. TestWindowsBinarySmoke는 실제 화면에서 진행량 100회와 같은 값 100회를 반복하고 종료 상태까지 검사한다. TestWindowsBinaryEndurance는 제어기와 브라우저를 따로 잰다. [최종 측정](STATUS.md)에서 유휴와 작업 중 수치, 재시작 구간을 구분한다. 8시간 누수 여부와 브라우저 내부 메모리 증가의 정확한 원인은 추가 확인 대상이다.

### 후속 검증 범위

- 실험실에서 복구 종이의 값만으로 복원하는 명령 시험은 통과했습니다. 실제 초보자의 첫 화면 30초 이해도와 안내서 단독 복구는 참여자가 없어 NOT RUN입니다.
- 60분 시험의 Go 시험 프로세스와 실행 파일 장기 시험의 drc.exe는 측정 대상이 다릅니다. 이전 핸들 증가의 정확한 소유자와 8시간 안정성은 아직 확인하지 못했습니다. [장기 시험과 재측정](STATUS.md)에서 시간 초과가 있었던 구간을 구분합니다.
- 5만 파일에서 접근·크기·속성 확인의 편차가 컸습니다. 장치와 동시 부하를 고정한 추가 비교가 필요합니다. 세 번의 저부하 비교로 모든 환경의 화면 응답이나 메모리 감소를 보장하지 않습니다.

### 대량 파일과 장기 시험을 다시 하려면

전용 시험 폴더에 고정한 도구와 브라우저를 준비하는 방법은 [현황](STATUS.md)에 있습니다. 시험용 TEMP·TMP·DRC_HOME과 루프백 MinIO만 사용합니다. Windows PowerShell의 기본 파일 인코딩을 피하려면 Go 프로세스의 표준 출력을 파일로 직접 받아 UTF-8 JSON을 보존합니다. 브라우저와 계측 시험을 전체 회귀에 섞지 않습니다.

```powershell
go vet ./...
go vet -tags noahmeasure ./internal/app
$skip = go run ./packaging/windows/report -skip
$go = (Get-Command go.exe).Source
$argsList = @('test','-count=1','-timeout','75m','-skip',('"' + $skip + '"'),'-json','./...')
$run = Start-Process -FilePath $go -ArgumentList $argsList -WindowStyle Hidden -Wait -PassThru -RedirectStandardOutput "$PWD\build\windows-suite.json" -RedirectStandardError "$PWD\build\windows-suite.err"
go run ./packaging/windows/report build/windows-suite.json
if ($run.ExitCode -ne 0 -or $LASTEXITCODE -ne 0) { throw '전체 시험 또는 집계 실패' }
```

별도 실행은 `go test -tags noahmeasure -count=1 -timeout 240m -v -run '정규식' ./internal/app`에서 아래 식으로 각각 바꿉니다. 2시간 시험을 시작하기 전에 실행 파일을 빌드하고 해시를 기록합니다. 서로 다른 시험을 겹치면 지연과 측정 간격이 크게 달라집니다.

- `^TestWindowsFileMatrix$/^50000$`의 수를 1000, 10000, 50000, 100000으로 바꿔 한 규모씩 실행합니다. 초기 항목당 512 B입니다. `^TestWindowsSmallScale$/^50000$`은 기존판과 같은 최초·무변경 두 조건만 실행합니다.
- `^(TestWindowsModes|TestWindowsUploadLimits|TestWindowsMetadataWorkers)$`로 응답 지연, 전송 상한, 동시 작업 수를 비교합니다.
- `^TestWindowsBinarySmoke$`는 짧은 준비 검사입니다. `^TestWindowsBinaryEndurance$`는 실제 drc.exe로 2분 간격 61회 시행합니다. 취소 요청을 보낸 뒤 같은 시점의 사본을 다시 복사하고 새 복원 파일의 해시를 비교합니다. 작업이 길어져 유휴 시간이 없으면 바로 다음 작업을 시작합니다. 연속한 작업 완료 간격이 255초를 넘으면 실패로 남깁니다.
- 일반 시험 `go test -count=1 -v -run '^TestWindowsEmptyRecovery$' ./internal/app`는 인쇄한 명령의 원격 복구 단계도 포함합니다. 사람이 선택하고 입력하는 부분과 인터넷에서 새 엔진을 받는 부분은 자동 확인 범위 밖입니다.

## 어디서 했나

| 자리 | 무엇 |
|---|---|
| GitHub의 일회용 Windows Server 2025 | VSS, 서비스, 권한(ACL), 가상 디스크 붙이고 떼기, 설치 파일, 다시 설치, 지우기, 화면 |
| GitHub의 다른 Windows Server 2025 (다른 작업) | 사본과 복구 종이의 값만 받아 되살리기. 노아로 한 번, 종이의 명령만으로 한 번 |
| Windows 11 한 대 | 빌드, 관리자 권한이 필요 없는 단위 시험 |

공통 시험 둘(`TestEmptyIsMissing`, `TestDBFoldersAreNotCopied`)은 심볼릭 링크를 만듭니다. 보통 권한의 Windows에서는 "개발자 모드"를 켜야 통과합니다. 만든 Windows 11에서도 켜고 돌렸습니다.

외장 디스크는 가상 디스크(VHDX)로, 공유 폴더는 같은 컴퓨터의 공유 폴더(`\\127.0.0.1`)로 대신했습니다.

## NOT RUN

| 무엇 | 왜 못 했나 | 다를 수 있는 것 |
|---|---|---|
| 진짜 외장 디스크와 USB | 만든 PC의 진짜 디스크는 건드리지 않기로 했다 | 뽑는 순간 디스크 안의 쓰기 캐시, 느린 디스크, 절전 |
| 진짜 공유 폴더(NAS) | 가진 것이 없다 | 네트워크가 끊겼다 이어질 때, 옛 SMB, 파일 이름 규칙 |
| Windows 10 | GitHub에 없다 | 시험 칸과 울타리의 동작. 안 되면 "모름"이 나와야 한다 |
| 설치 파일을 Windows 11에서 | 만든 PC에는 설치하지 않기로 했다 | 서버와 PC의 차이(설정 앱의 지우기, 시작 메뉴) |
| 백신이 켜진 PC | GitHub의 Windows는 실시간 검사가 꺼져 있을 수 있다 | 설치 파일을 막음, 백업이 느려짐, 파일을 붙들어 되살리기가 멈춤 |
| SmartScreen 경고 창 | 받은 표시가 있는 파일을 사람이 눌러야 나온다 | 창의 글 |
| 진짜 휴대폰 | 휴대폰 폭(390)은 브라우저로 봤다. 화면은 이 PC에서만 열리므로 휴대폰에서 볼 일은 0.7부터다 | 손가락으로 누르기 |
| 처음 보는 사람 | 밤에 혼자 만들었다 | 설치부터 첫 백업까지 5분에 되는지 |
| 데이터가 큰 PC (수백 GB, 파일 백만 개) | 시험은 작은 자료로 했다 | 걸리는 시간. 파일마다 두 번 열어 본다 |
| BitLocker, OneDrive "온라인에만 있는 파일" | 가진 것이 없다 | 온라인 파일은 읽을 때 내려받으려 할 수 있다 |
| ARM Windows | 만든 것이 64비트 인텔/AMD용이다 | 돌지 않을 수 있다 |

## 리눅스에만 있던 안전장치의 짝

| 리눅스 | Windows의 짝 | 없는 곳 |
|---|---|---|
| 쓰기 울타리(Landlock) | 쓰기 제한 토큰 + 낮은 무결성 | 되살리는 곳이 exFAT. 사본 속 이름 확인만 남는다. 저장소가 공유 폴더면 울타리 안에서 읽을 수 없어 이 PC로 받아 온 다음 되살린다 |
| 파일 상태가 바뀐 시각(ctime) | NTFS의 ChangeTime | exFAT, 공유 폴더. 지키는 폴더가 거기 있으면, 크기와 고친 시각을 그대로 두고 내용만 바꾼 파일을 늦게 알아챌 수 있다(바뀌지 않아 보이는 파일은 30번에 한 번 다시 읽는다) |
| 메모리에서 내보내기 | 버퍼 없이 열기 | 다른 프로그램이 열고 있는 파일, 디스크 자체의 캐시 |
| 링크를 따라가지 않고 열기 | reparse point를 그대로 열기 | 없음 |
| 사본 속 위험한 이름 | `\`, `C:`, `CON`, 끝의 점과 빈칸, 크기만 다른 같은 이름 | 없음 |
| 떼어 놓은 시험 칸 | 앱 칸(AppContainer) | exFAT. **화면에 "모름"이 나온다** |

"켜져 있던 시간으로 세는 일정"(`always_on: false`)은 공통에 계산이 없어 만들지 않았습니다. PC를 밤에 꺼 두면 "늦음"이 자주 나옵니다.

## C7을 다른 운영체제에서 확인하는 순서

Windows → Linux는 **경로·내용 통과**입니다. 별도 커널에서 Windows가 만든 S3 사본을 열었습니다. Windows에서만 실행한 결과는 이 칸에 세지 않습니다.

1. 먼저 승인된 격리 Linux 호스트와 시험 전용 통로가 준비되어 있어야 합니다. 아래 전용 일회용 Linux 또는 승인된 격리 수신기를 씁니다. 기존 VM이나 공유 폴더, 호스트 네트워크를 바꾸지 않습니다. 통로가 없으면 `DRC_TEST_C7_RUNNER`를 비워 둡니다.
2. 같은 커밋에서 Linux용 수신기를 `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o noah-c7 ./packaging/windows/c7`로 만듭니다. 받는 쪽에는 고정된 Linux Kopia의 절대 경로를 `DRC_TEST_KOPIA`로 지정하고 격리된 빈 임시 영역을 사용합니다. 원본 폴더, Windows 설정, 로컬 저장소는 주지 않습니다.
3. Windows 시험 프로세스의 `DRC_TEST_C7_RUNNER`에는 승인된 시험 장치의 실행 파일 절대 경로를 지정합니다. 인수 하나는 이번 MinIO의 Windows 루프백 포트입니다. 장치는 **같은 시험 버킷**이 Linux의 127.0.0.1에서 보이는 환경에서 수신기를 실행합니다. 이미 마련된 통로의 Linux 포트가 다르면 수신기에만 `DRC_TEST_C7_PORT`를 지정합니다. 복구 종이는 표준 입력으로 한 번만 전달합니다. 장치는 입력을 파일이나 로그에 남기지 않고 수신기의 표준 출력과 종료 상태를 그대로 돌려줍니다.
4. [Windows 시험 환경](STATUS.md)을 준비하고 `go test -count=1 -timeout 10m -v -run '^TestWindowsRemote$/^C7_other_OS$' ./internal/app`을 실행합니다. 시험이 합성 파일을 만들고 실제 백업·복사·잠금 점검 후 원래 사무실을 닫았다가 다시 엽니다. Linux 수신기가 `rescue.Run`으로 종이만 사용해 안에서 비교한 뒤 파일을 다시 읽습니다. Windows는 Linux가 돌려준 운영체제와 1 MiB 장부의 SHA-256 외에 폴더 6개와 파일 5개의 상대 경로, 종류, 크기와 내용 해시를 독립적으로 대조합니다. 한글과 영문, 기호, 긴 경로, 빈 폴더와 0·17·8191·131073바이트 파일이 포함됩니다. 수정 시각과 읽기 전용 차이도 따로 셉니다. Windows와 Linux의 접근 권한이 같다는 뜻은 아닙니다. 수신기 빌드, SKIP 또는 Windows 결과만으로 통과 처리하지 않습니다.

수신기 자체의 오류는 `go test -count=1 -timeout 10m -v -run '^TestWindowsRemote$/^C7_receiver_Windows$' ./internal/app`으로 분리해 확인할 수 있습니다. 여기서는 Windows 수신기를 임시 폴더에서 빌드하고 표준 입력으로 시험용 복구 정보를 받습니다. 같은 운영체제 안에서만 도는 점검입니다.

Windows와 Ubuntu용 기존 GitHub Actions 작업은 각자 다른 실행기에서 시작합니다. 현재 두 작업은 같은 잠금 설정과 같은 객체를 가진 시험 저장소를 공유하지 않습니다. 별도 버킷에 다시 백업하거나 교차 빌드만으로 C7을 판정하지 않습니다. 이번 교차 복원은 아래 전용 장치에서 했습니다.

### 전용 Linux 시험 장치로 재현하기

Windows 일반 계정에서 호스트 설정 변경 없이 [QEMU](https://www.qemu.org/download/)와 [Alpine netboot](https://dl-cdn.alpinelinux.org/alpine/v3.22/releases/x86_64/)의 virt 커널을 전용 작업 폴더에 풉니다. 이번 시험은 QEMU Windows 20261218, Alpine 3.22.8 x86_64, Kopia 0.23.1을 썼습니다. 받은 설치 파일의 SHA-512는 `ce9e978ccf715a9cb987c7097ce7e99eb60567af771672eb215895943e89e3e0fa86dafa21394cd4dcfcb9b3f796515c43daa3dd1bef8983917bcc0466a6d2c8`, netboot 아카이브의 SHA-256은 `04fb106812cebcc2afa5241d535654f4ac03a5e9d78a7c6586845f40ec4acd7a`입니다. 새 판은 배포처 해시를 따로 확인하세요. Linux Kopia는 `third_party/engine.json`의 아카이브와 실행 파일 해시를 둘 다 확인합니다.

저장소 루트 기준 전용 폴더 `build\private\c7lab05`에 `qemu\qemu-system-x86_64.exe`와 그 라이브러리·펌웨어(`qemu\share`), `boot\vmlinuz-virt`, Linux용 `kopia`를 준비합니다. Windows용 Kopia와 MinIO·mc는 [현황](STATUS.md)의 환경 변수로 별도 지정합니다. 새 시험 전용 PowerShell에서 실행합니다.

```powershell
$ErrorActionPreference = 'Stop'
$lab = "$PWD\build\private\c7lab05"
go build -tags c7lab -o "$lab\c7.exe" ./packaging/windows/c7/lab
if ($LASTEXITCODE) { throw 'host' }
$env:GOOS='linux'
$env:CGO_ENABLED='0'
go build -tags c7lab -o "$lab\init" ./packaging/windows/c7/lab
if ($LASTEXITCODE) { throw 'guest' }
go build -o "$lab\receiver" ./packaging/windows/c7
if ($LASTEXITCODE) { throw 'receiver' }
$env:GOOS='windows'
$script = "$PWD\packaging\windows\c7\lab\image.cjs"
Push-Location $lab
try { node $script
      if ($LASTEXITCODE) { throw 'cpio' }
} finally { Pop-Location }
$env:DRC_TEST_C7_RUNNER="$lab\c7.exe"
go test -count=1 -timeout 18m -v -run '^TestWindowsRemote$/^C7_other_OS$' ./internal/app
if ($LASTEXITCODE) { throw 'C7' }
```

출력에 하위 시험 **C7_other_OS의 PASS**와 11개 항목 비교가 있는지 확인합니다. 시험 도구가 없으면 Go의 종료 코드가 0이어도 건너뛸 수 있습니다. 전체 회귀는 같은 환경에서 `packaging\windows\verify.ps1`로 실행합니다. 기존 제외 목록과 짝 시험, 두 가지 vet, UTF-8 JSON과 집계를 사용합니다.

실행기가 자체 QEMU의 PID를 확인한 다음에만 일회용 입력을 전송합니다. 가상 디스크·네트워크 카드·공유 폴더가 없습니다. Linux 내부 루프백 요청을 직렬 통로로 받아 Windows 시험의 같은 MinIO 버킷에 GET·HEAD만 전달합니다. 인터넷과 기존 VM은 쓰지 않습니다. 복구 정보, 인증서 개인 키와 저장소를 이미지에 넣지 않습니다. 기본 모드는 작은 합성 자료의 읽기 시험 전용입니다.

역방향은 별도 전용 시험에서만 `$env:DRC_TEST_C7_SOURCE=$env:DRC_TEST_C7_RUNNER`를 지정하고 `go test -count=1 -timeout 10m -v -run '^TestC7LinuxSource$' ./internal/app`을 실행합니다. 이 변수는 전체 회귀 실행 전에도 설정합니다. 별도의 빈 MinIO와 합성 업로드 열쇠를 사용합니다. 송신 모드만 지정한 접두사에 5 MiB 이내 PUT을 허용합니다. Linux가 RAM에서 폴더·설정과 저장소를 직접 만들고 백업한 뒤 공통 엔진으로 전송합니다. 프로세스 간 파이프로만 복구 정보를 건넵니다. Linux가 종료된 뒤 Windows는 읽기 열쇠로 새 폴더에 복원합니다. 일반 백업이나 업무용 열쇠를 넣지 마세요. `go test -tags c7lab ./packaging/windows/c7/lab`으로 전송 제한도 확인합니다.



Windows 수신기에서는 예약 이름, 제어 문자, 잘못된 루트, 정션, 심볼릭 링크를 별도로 시험했습니다. 일반 파일은 상대 경로와 바이트 수, SHA-256을 대조합니다. 모드 비트와 수정 시각은 차이를 세며, Linux에서 NTFS 추가 스트림을 확인할 수 없으면 미확인으로 둡니다. 출처가 다른 계정의 권한을 옮기지 않습니다.

수신기는 대소문자만 다른 이름, 예약 장치 이름, 끝의 점·공백, 별도 스트림 표기와 범위 밖 경로를 거부합니다. 이 규칙은 합성 시험용이며 두 운영체제의 모든 문자 정규화 차이를 다루지 않습니다. 실제 사람의 안내서 단독 복구, EFS 원본 재현, 컴퓨터 간 SID 이식, 8시간 안정성은 이번에도 **NOT RUN**입니다.

역방향은 두 운영체제가 공통으로 지원하는 폴더 자료에서 경로와 내용을 검산했습니다. Windows의 예약 이름, 끝의 점·공백, 대소문자 충돌, 링크와 Linux 권한은 별도로 확인해야 합니다. Windows에서 DB를 되살리는 시험은 대상이 아닙니다.
