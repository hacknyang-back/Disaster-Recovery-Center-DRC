# Windows 자리가 공통에 부탁하는 것

## Windows 0.4.1 통합 완료

[공통 PR #1](https://github.com/hacknyang-back/Disaster-Recovery-Center-DRC/pull/1)에서 기존 서비스, 명령, 엔진, 기록표, 웹 화면과 플랫폼 판독의 의존성을 먼저 해결했습니다. DB 실복원 중 드러난 PostgreSQL 판독 문제도 공통 자리에서 고쳤습니다. [Windows PR #2](https://github.com/hacknyang-back/Disaster-Recovery-Center-DRC/pull/2)로 원래 56개 커밋을 연결하고 패키징·교차 시험·전용 회귀와 안내서를 검증했습니다. [정식판과 시험 결과](STATUS.md)를 확인하세요. 공통 브랜치와 Windows 브랜치에서 같은 담당 영역 검사를 유지합니다. 기존 제안의 범위와 남은 한계는 아래에 보존합니다.

## Windows 0.4.1 발행 전 통합 요청 당시 기록

`feature/noah-windows-remote-backup`은 공동 개발 이력을 보존한 가지입니다. DESIGN 16.1과 `tools/check_paths`의 발행 전 검사를 통과하지 못합니다. 공통 담당 자리에서 아래 공통 엔진 변경과 기존 Windows 파일에 대한 변경, 웹 화면, 명령, 문서 변경을 검토하고 공통 범위를 먼저 통합해야 합니다. Windows 범위는 그 기준에서 `windows/…`로 검증합니다. 경로 검사의 예외 확대나 이름만 바꾼 병합은 요청하지 않습니다.

최종 통합 커밋에서 두 운영체제 회귀, 보안 재점검과 발행 문을 다시 확인합니다. 기존 v0.4.0을 재사용하지 않습니다. v0.4.1 번호가 여전히 비어 있는지 확인하고 저장소 Latest는 유지합니다.

## Windows 0.4 후속 작업의 공통 변경

- `internal/rescue.Catalog`는 현재 읽을 수 있고 기록표가 연결된 폴더 사본 후보를 찾는다. `Options.Snapshot`을 지정하면 한 번호만 복구한다. 기존 시각별 검색과 손상 시 다른 판으로 돌아가는 동작은 번호를 지정하지 않은 경우에 유지된다.
- `internal/workload`의 실행 설정은 이번 작업의 컨텍스트로만 전달한다. 일반 모드는 기존 동시성을 쓴다. 저부하는 기록표 해시와 원격 조각 전송을 각각 한 일꾼으로 제한하고 Kopia에만 GOMAXPROCS=1을 준다. 운영체제 전체의 자원 한도를 바꾸지 않는다.
- Windows의 로컬 속성 자료는 기록표 형식 밖에 둔다. 이전 판이나 다른 PC에서 근거가 없으면 내용과 별도로 속성 확인이 제한된다. 복원 후 대조를 생략하지 않는다.

- `internal/engine/kopia`와 `internal/s3`에서 S3 요청이 한 복사의 속도 한도를 함께 쓰게 했다. 오류에 저장소 응답 본문과 열쇠가 섞이지 않도록 걸렀다.
- `internal/app/drill.go`와 `restore.go`는 플랫폼이 공간 검사를 제공하면 되살리기 전에 부른다. 결과에 대조한 바이트 수와 Windows 판정을 싣는다. `internal/rescue`는 복구 정보가 비면 폴더를 만들기 전에 멈춘다.
- Windows는 상태 폴더에서 만든 임시 디렉터리에만 식별값을 붙인다. `internal/app`의 임시 폴더 준비를 운영체제별로 분리하고 `kopia.Engine`의 임시 설정에도 같은 식별값을 전달한다. 다른 운영체제의 정리 동작은 그대로다.
- `web/static/app.js`는 기존 첫 화면과 복사 설정을 사용한다. Windows의 보호 범위 정보가 있을 때만 최근 정상 백업과 누락 원인을 더 보여 준다. 기록표와 사본 형식, 공통의 복원 확인 판정은 바꾸지 않았다.

## 1. v0.3 당시 직접 고친 공통 파일 (허락받은 넷)

| 무엇 | 왜 |
|---|---|
| ① 새 파일 `internal/proc/{proc,fence}_windows.go`, `internal/manifest/ctime_windows.go`와 시험. `*_other.go`의 빌드 태그 줄 | Windows 짝이 생겨서 빈 틀이 겹치지 않게 했다 |
| ② `third_party/engine.json`에 `windows/amd64` | 공식 배포본을 받아 압축 파일과 그 안의 `kopia.exe`의 SHA-256을 직접 확인한 값이다 |
| ③ `internal/engine/kopia/names.go`(새 파일)와 `kopia.go`의 네 줄 | Windows에서는 `\`, `C:`, `CON`, 끝의 점과 빈칸, 크기만 다른 같은 이름도 위험하다. `badHere`와 `foldHere`는 리눅스에서 아무것도 바꾸지 않는다 |
| ④ `.github/workflows/windows.yml` | 리눅스 시험도 함께 돌린다 |

`tools/check_paths`에는 이 넷만 허락하는 규칙을 더했다. `kopia.go`는 정한 네 줄이 아니면 막는다.

## 2. 공통에 부탁하는 것

위에서부터 급한 순서다. 없어도 Windows판은 돈다. Windows 쪽에서 어떻게 비켜 갔는지를 함께 적는다.

1. **`backupFolder`가 `Freeze`를 부르지 않는다.** Windows는 `internal/app/backup_windows.go`에 같은 순서를 따로 적었다. 공통이 부르게 되면 지운다. 베낀 원문이 바뀌면 `TestCopiedFromCommon`이 떨어진다
2. **`Serve`가 부탁한 사람을 알 자리를 주지 않는다.** Windows에서는 서비스의 권한이 부탁한 사람보다 높다. 그래서 `serve_windows.go`가 앞에서 자리를 확인한 다음 공통에 넘긴다. `api()` 앞에 사람을 확인하는 자리가 있으면 합칠 수 있다
3. **화면과 종이의 글이 리눅스 말이다.** `예: /home/me/문서`, `터미널에서 drc ui`, 종이의 `bash` 명령. Windows는 내보낼 때 바꿔 끼운다. 바꿀 말이 공통에서 사라지면 `TestWindowsWords`가 떨어진다
4. **`internal/manifest`의 `linkOut`이 `/usr`꼴 링크를 Windows에서 "밖"으로 세지 않는다.** `filepath.IsAbs("/usr")`가 거짓이기 때문이다. `\usr`처럼 드라이브 없이 맨 위에서 시작하는 것도 밖이다
5. **예정한 백업이 제때 돌았는지**: `always_on: false`의 계산이 없다. PC를 밤에 끄면 "늦음"이 자주 나온다
6. 기록표의 `Load`가 이름 하나를 읽지 못하면 표 전체를 거절한다. Windows는 담지 않은 이름(`CON` 등) 앞에 `(담지 않은 이름) `을 붙여 적는다. 담지 않은 것(`w: bad_name`)은 이름을 확인하지 않아도 된다
7. 엔진의 오류를 나누는 곳(`internal/engine/kopia`)이 리눅스의 문장(`no space left on device` 등)만 안다. `proc_windows.go`가 엔진의 말 뒤에 같은 뜻의 리눅스 말을 덧붙인다. 오류 번호로 나누면 더 튼튼하다
8. `internal/app`의 `real()`이 정션을 풀지 못한다. Windows는 앞에서 스스로 확인한다
9. `Dirs`와 `Restore`가 홈 폴더를 서비스 계정의 것으로 잡는다. Windows는 부탁한 사람의 것으로 바꾼다
10. `readPaper`가 `/`로 시작해야 폴더라고 본다. Windows는 물음을 따로 한다
11. 엔진 설정 `--no-use-keyring`은 Windows에서 `--no-use-credential-manager`다. `proc_windows.go`가 바꾼다
12. `.gitattributes`가 없다. Windows에서 받으면 줄 끝이 바뀌어 체크섬과 시험이 틀린다. `* -text`를 부탁한다
13. 시험이 리눅스를 가정한다: 실행 파일의 `.exe`, `chmod 0`, `/usr`, `bash`, 끝이 빈칸인 이름. `packaging/windows/report/skip.txt`에 하나씩 까닭과 짝을 적었다
14. `TestC3NamesThatEscape`가 `LOCALAPPDATA` 없이 엔진을 켜서, Windows에서 돌리면 `contracts/tests/kopia/`라는 폴더가 생긴다
15. 루트 `README.md`에 Windows판 안내([docs/windows/README.md](README.md))와, "아직 안 되는 것"에서 Windows(0.3)를 빼는 것
16. `docs/DEVLOG.md`에 [WEAK_SPOTS.md](WEAK_SPOTS.md)와 [LEARNED.md](LEARNED.md)로 가는 줄
17. `ROADMAP.md`: 0.3 칸은 Windows 자리가 고쳤다. "0.4의 약속 시험을 Windows에서도 통과한다"가 다음 할 것이다
18. **붙잡은 순간의 사본끼리 견주면 놓치는 것이 있다.** 쓰는 도중인 파일의 끝이 디스크에 안 내려갔으면 0으로 담기고, 기록표도 같은 0을 읽어 "모두 같음"이 된다. 리눅스에서 LVM이나 btrfs로 붙잡게 되면 같은 일이 생길 수 있다. Windows는 `trueSizes`에서 원본에 한 번 더 물어 "도중에 바뀜"으로 적는다
19. 백업 도중에 디스크가 뽑히면 엔진이 "자료가 깨졌다"고도 한다. Windows는 보관하는 폴더가 안 보이면 `ErrUnreachable`을 앞에 붙인다. 공통도 같을 수 있다
20. 폴더를 가리키는 링크가 사본에 있으면 Windows에서는 되살리기 전체가 실패한다. Windows는 이 사본 안의 파일을 가리키는 상대 링크만 담는다. 리눅스에서 만든 사본에 그런 링크가 있으면 Windows의 `rescue`가 실패할 수 있다. 링크만 건너뛰고 말하는 길을 부탁한다
21. 전에 쓰던 보관할 곳이 권한 없는 디스크(exFAT)에 있고 꽂혀 있으면, 다른 곳의 사본을 되살려 볼 때도 "모름"이 된다. `prod()`가 옛 자리까지 가려져 있는지 보기 때문이다. 맞는 답이지만 화면에서 까닭이 된 자리의 이름을 보여 주면 좋겠다
22. 보관할 곳을 바꾼 바로 뒤에 "지금 백업"을 누르면, 앞의 자리로 이미 돌던 백업이 같은 일로 여겨져 그 답이 온다(`enqueue`가 `Store`가 빈 일끼리 같다고 본다). 새 자리의 화면은 "사본 없음"이라 거짓은 아니지만, 누른 사람은 새 자리에 백업된 줄 안다. 일을 넣을 때 보관할 곳을 정해 적는 것을 부탁한다
23. 읽지 못한 파일을 엔진이 옛 내용으로 이어 담는다(크기와 시각이 같으면 열어 보지 않는다). Windows는 읽지 못한 것을 엔진에게도 빼라고 한다(`unread`). 리눅스는 대개 root로 돌아 드물지만, 읽기 오류가 난 파일에서 같은 일이 생길 수 있다
24. `Platform.DiskBytes`는 Windows에서도 채웠다
25. 0.2를 합치며: Windows의 접수대는 이제 아는 부탁만 안으로 넘긴다(`through`, `noDB`). 공통의 `web.go`에 새 부탁이 생기면 Windows 시험 `TestDeskKnowsEveryRoute`가 떨어지고, 그때 Windows 자리가 보고 정한다. `/api/db`는 부탁한 사람이 적은 폴더의 프로그램을 켜므로, 시스템 권한으로 도는 서비스에서는 그대로 열면 안 된다
26. `drc help`의 PostgreSQL 명령은 Windows에서 거절하고, 도움말 끝에 그렇다고 한 줄 붙인다. 리눅스에서 만든 DB 사본을 Windows에서 `rescue`하면 "PostgreSQL을 깔고 다시 하세요"라고 하는데, Windows의 PostgreSQL로는 켤 수 없다. "리눅스에서 하세요"라고 말해 주는 것을 부탁한다
27. `CHANGELOG.md`에 0.3.0 칸: "Windows판이 나왔다. 폴더와 외장 디스크를 고르면 백업하고 날짜별로 되살린다. 설치 파일에는 서명이 없다. PostgreSQL은 아직 리눅스에서만"
28. `kopia.go`의 `Backup`: 뺄 것(`--add-ignore`)을 한 명령줄로 넘긴다. Windows에서는 32,767자를 넘으면 백업이 통째로 실패해서, 많을 때만 나눠 거는 `LongBackup`(`long_windows.go`)을 따로 두었다. 공통이 나눠 걸게 되면 지운다
29. `manifest.Missing`은 Windows의 정션을 링크로 보지 않는다(Go의 `EvalSymlinks`가 그렇다). Windows는 앞에서 따로 거른다(`missing`)
30. `internal/app/app.go`의 `inside`를 Windows에서는 글자로 견주기. Windows 쪽은 `room.go`의 `inside`를 그렇게 바꿨다
31. `internal/core/words.go`에 "지킬 폴더에 닿지 않음"이라는 말과 갈래 더하기. Windows에서는 지킬 폴더가 공유 폴더일 수 있다
32. 좁은 폭(휴대폰)에서 되살리기 표가 옆으로 넘친다

### 공통의 답 (2026-12-27, 0.4)

이번 판에는 거짓말이 될 수 있는 것과 급한 것만 했다. 나머지는 언제 할지만 적는다.

| 번호 | 답 | 언제 |
|---|---|---|
| 1 | 공통의 `backupFolder`에 붙잡는 순서를 넣었다. 원본에 다시 묻는 일(`App.again`)을 건네주면 `Freeze`를 부르고, 준 자리에서 읽고, 원본에 다시 묻고, 놓는다. 건네주지 않으면 전처럼 원래 자리를 읽는다. 처음에는 언제나 부르게 했다가 GitHub의 Windows 시험에서 틀렸다는 것을 알았다(18번). `backup_windows.go`는 아직 지우지 못한다. 폴더 쥐기, 더한 사람의 권한, 담지 않을 이름과 링크, 원본에 다시 묻기(`trueSizes`)가 거기에만 있다. 이것들을 끼울 자리는 진짜 Windows에서 되살려 볼 수 있는 Windows 자리와 함께 정한다 | 순서는 0.4에서 함, 합치기는 0.6 |
| 2 | 공통의 문 앞에 사람을 확인하는 자리(`porch`)를 냈다. `ServeWindows`는 이제 접수대를 그 자리에 세우기만 한다. 베낀 것을 지웠다 | 0.4에서 함 |
| 4 | `/usr`과 `\usr`, `C:x`를 밖으로 센다(`TestLinkOut`). 리눅스에서는 생기지 않는다: `/usr`은 이미 밖이었고 `\usr`은 그런 이름의 파일이다 | 0.4에서 함 |
| 18 | 리눅스에서는 생기지 않는다. `Freeze`가 원래 자리를 그대로 주므로(`Exact`가 거짓) 엔진과 기록표가 커널의 같은 메모리를 읽는다. 나중에 붙잡게 되어도 조용히 틀리지 않게, 공통은 원본에 다시 물을 수 있을 때만 붙잡는다(`TestBackupReadsWhatIsHeld`) | 0.4에서 함 |
| 22 | 리눅스에서도 생겼다. 백업을 줄에 넣을 때 보관할 곳을 적는다(`TestBackupRightAfterMove`) | 0.4에서 함 |
| 23 | 리눅스에서도 생겼다. 묶음(group)에서 빠지는 것처럼 권한 글자는 그대로인데 못 읽게 되면, 엔진이 열어 보지 않고 옛 내용을 담았다. 못 읽은 것은 엔진에게도 빼라고 한다(`TestUnreadableIsNotCarriedOver`) | 0.4에서 함 |
| 15, 16, 17, 27 | 글을 고쳤다 | 0.4에서 함 |
| 24 | 이미 되어 있다 | - |
| 25 | v0.3.0의 `noFar` 제한을 Windows 0.4 개발판에서 없앴다. 접수대가 사용자를 확인한 뒤 `/api/far…`를 받고 화면에서도 설정한다. `RunWindows`는 복사와 잠금 관리를 별도 `lane`에서 한다. 0.5의 재해 훈련은 아직 `noExercise`로 막는다. | 원격 복사 구현, C7 교차 시험 남음 |
| 12 | `.gitattributes`에 `* -text` | 0.5에서 함 |
| 14 | 시험이 엔진에게 `LOCALAPPDATA`와 `APPDATA`를 준다 | 0.5에서 함 |
| 19 | 공통도 같았다. 열 때 있던 저장소가 일하는 도중에 안 보이면, 엔진이 뭐라고 하든 "닿지 않음"이다. 엔진이 끝나지 않고 되풀이하는 때도 10초 뒤에 끝낸다(`internal/engine/kopia`의 `whileThere`). Windows의 `backupJob`에서 덧붙이는 `because(engine.ErrUnreachable, …)`는 두어도 되고 지워도 된다 | 0.5에서 함 |
| 26 | Windows에서 DB 사본을 열면 "리눅스 컴퓨터에서 같은 종이로 되살리세요"라고 말한다 | 0.5에서 함 |
| 32 | 좁은 화면에서는 표의 한 줄을 접는다. 단추가 늘 보인다 | 0.5에서 함 |
| (새로 찾음) | 일꾼이 꺼져 있을 때 `drc exercise`가 "일꾼을 먼저 켜세요"라고 말한다. v0.5.0을 새 폴더에 받아 써 보다가 찾았다 | 0.6에서 함 |
| 13 | 시험마다 Windows의 짝이 이미 있어 급하지 않다. 0.6은 두 DB의 기준을 채우는 데 다 써서 하지 못했다 | 0.8 |
| 20 | 엔진에 링크만 건너뛰는 설정이 없다. 노아가 사본의 링크를 먼저 읽어 빼고 받아야 해서, 되살리는 길을 고치는 큰 일이다. 0.6에서 하지 못했다 | 0.8 |
| 28 | 공통도 나눠 걸기. 리눅스는 한도가 훨씬 커서 급하지 않다. 못 읽은 이름이 너무 많으면 엔진이 모든 파일을 열어 보게 한다. 0.6에서 하지 못했다 | 0.8 |
| 3, 5, 6, 7, 8, 9, 10, 11, 21, 29, 30, 31 | 돌아가는 데 문제가 없는 것. Windows 쪽이 이미 비켜 갔다. 0.6에서 하지 못했다 | 0.8 |

## 3. 뜻이 부딪힌 것

없음.
