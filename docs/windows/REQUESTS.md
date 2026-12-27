# Windows 자리가 공통에 부탁하는 것

## 1. 직접 고친 공통 파일 (허락받은 넷)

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
30. `internal/app/app.go`의 `inside`: `filepath.Rel`은 `\\서버\이름`과 `\\서버\이름\`를 견주면 끝나지 않는다(Go 1.27.5). Windows에서는 글자를 직접 견주는 것이 안전하다. 리눅스에는 영향이 없다
31. `internal/core/words.go`에 "지킬 폴더에 닿지 않음"이라는 말이 없다. 지킬 공유 폴더가 꺼져 있으면 그 자리에서는 바르게 말하지만, 기록에는 지킬 폴더가 없을 때와 같은 "꼭 있어야 하는데 없거나 빈 것"으로 남는다
32. 좁은 폭(휴대폰)에서 되살리기 표가 옆으로 넘친다

## 3. 뜻이 부딪힌 것

없음.
