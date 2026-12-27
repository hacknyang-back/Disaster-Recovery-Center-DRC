package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	win "golang.org/x/sys/windows"
)

// 공통의 시험은 실행 파일의 이름에 .exe가 없고, "/"로 시작하는 경로와 bash를 쓴다. 같은 약속을 Windows에서 묻는다.

type winKit struct {
	t         *testing.T
	bin, home string
}

func buildWin(t *testing.T) winKit {
	t.Helper()
	b, err := os.ReadFile(os.Getenv("DRC_TEST_KOPIA"))
	if err != nil {
		t.Skip("NOT RUN: DRC_TEST_KOPIA에 엔진의 경로를 적어야 한다")
	}
	k := winKit{t, filepath.Join(t.TempDir(), "bin"), t.TempDir()}
	for _, p := range []string{"drc", "drc-fetch", "drc-drill"} {
		if out, err := exec.Command("go", "build", "-o", filepath.Join(k.bin, p+".exe"), "../"+p).CombinedOutput(); err != nil {
			t.Fatal(string(out))
		}
	}
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Mkdir(filepath.Join(k.bin, "engine"), 0o755))
	must(os.WriteFile(filepath.Join(k.bin, "engine", "kopia.exe"), b, 0o755))
	return k
}

func (k winKit) try(stdin string, args ...string) (string, error) {
	x := exec.Command(filepath.Join(k.bin, "drc.exe"), args...)
	x.Env, x.Stdin = append(os.Environ(), "DRC_HOME="+filepath.Join(k.home, "Noah")), strings.NewReader(stdin)
	out, err := x.CombinedOutput()
	return string(out), err
}

func (k winKit) run(args ...string) string {
	k.t.Helper()
	out, err := k.try("", args...)
	if err != nil {
		k.t.Fatalf("drc %v: %v\n%s", args, err, out)
	}
	return out
}

// 사본과 종이만으로 되살린다. 설정, 기록, 암호 파일, 원본은 모두 없앤다. 틀린 글자는 어느 줄인지 말한다.
func TestWinPaperAloneIsEnough(t *testing.T) {
	k := buildWin(t)
	d := t.TempDir()
	src, disk := filepath.Join(d, "가게 자료"), filepath.Join(d, "외장'디스크")
	for n, v := range map[string]string{"주문/12월.csv": "1,사과\n2,배\n", "사진/a.jpg": strings.Repeat("jpg", 9999), "빈 파일": "", "-이상한 이름": "x"} {
		p := filepath.Join(src, filepath.FromSlash(n))
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(v), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(disk, 0o755); err != nil {
		t.Fatal(err)
	}
	want := tree(t, src)
	k.run("add", src)
	k.run("keep", filepath.Join(disk, "노아"))
	if out := k.run("backup"); !strings.Contains(out, "아직 되살려 보지 않았습니다") {
		t.Errorf("백업만 했는데 그 말이 없다:\n%s", out)
	}
	if out := k.run("drill"); !strings.Contains(out, "되살려 봤음") {
		t.Errorf("%s", out)
	}
	sheet := filepath.Join(d, "종이.html")
	k.run("paper", "--out", sheet)
	page, err := os.ReadFile(sheet)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{src, k.home} {
		if err := os.RemoveAll(p); err != nil {
			t.Fatal(err)
		}
	}
	k.home = t.TempDir()
	words := text(string(page))
	var pw []string
	for _, m := range regexp.MustCompile(`[12]줄[\s\x{a0}]+((?:[2-9a-z]{4}\s+){4}[2-9a-z])\s`).FindAllStringSubmatch(words, -1) {
		pw = append(pw, m[1])
	}
	at := regexp.MustCompile(`폴더\s+([A-Z]:\\[^\n]*?노아)\s`).FindStringSubmatch(words)
	if len(pw) != 2 || at == nil {
		t.Fatalf("종이에서 값을 읽지 못했다: 암호 %d줄, 폴더 %v", len(pw), at)
	}
	into := filepath.Join(t.TempDir(), "새 폴더")
	out, err := k.try(at[1]+"\n"+pw[0]+"\n"+pw[1]+"\n", "rescue", "--into", into)
	if err != nil || !strings.Contains(out, "모두 같습니다") {
		t.Fatalf("%v\n%s", err, out)
	}
	got, _ := filepath.Glob(filepath.Join(into, "가게 자료*"))
	if len(got) != 1 {
		t.Fatalf("%v", got)
	}
	sameTree(t, want, tree(t, got[0]))
	u, err := win.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{into, got[0], filepath.Join(got[0], "주문", "12월.csv")} { // 되살린 자료는 나와 시스템과 관리자만 본다
		sd, err := win.GetNamedSecurityInfo(p, win.SE_FILE_OBJECT, win.DACL_SECURITY_INFORMATION|win.LABEL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range regexp.MustCompile(`\(A;[^)]*;([^;)]+)\)`).FindAllStringSubmatch(sd.String(), -1) {
			if a[1] != "SY" && a[1] != "BA" && a[1] != "LA" && a[1] != u.User.Sid.String() {
				t.Errorf("되살린 것을 남(%s)이 볼 수 있다: %s", a[1], p)
			}
		}
		if strings.Contains(sd.String(), ";LW)") {
			t.Errorf("울타리의 표시가 남았다: %s", p)
		}
	}
	if out, err := k.try(at[1]+"\n"+pw[0]+"\n"+pw[1]+"\n", "rescue", "--into", into); err == nil {
		t.Errorf("차 있는 폴더에 되살렸다:\n%s", out)
	}
	b := []byte(pw[1])
	if b[0] = 'x'; pw[1][0] == 'x' {
		b[0] = 'y'
	}
	if out, err := k.try(at[1]+"\n"+pw[0]+"\n"+string(b)+"\n", "rescue", "--into", filepath.Join(t.TempDir(), "n")); err == nil || !strings.Contains(out, "2번째 줄") {
		t.Errorf("%v\n%s", err, out)
	}
}

// 리눅스에서 만든 옛 사본을 Windows에서 연다.
func TestWinOldSamples(t *testing.T) {
	all, _ := filepath.Glob("../../contracts/samples/*/paper.txt")
	if len(all) == 0 {
		t.Fatal("표본이 없다")
	}
	k := buildWin(t)
	for _, p := range all {
		d := filepath.Dir(p)
		t.Run(filepath.Base(d), func(t *testing.T) {
			repo, into := filepath.Join(t.TempDir(), "repo"), filepath.Join(t.TempDir(), "out")
			if err := os.CopyFS(repo, os.DirFS(filepath.Join(d, "repo"))); err != nil {
				t.Fatal(err)
			}
			pw, _ := os.ReadFile(p)
			out, err := k.try(repo+"\n"+string(pw), "rescue", "--into", into)
			if err != nil || !strings.Contains(out, "모두 같습니다") {
				t.Fatalf("%v\n%s", err, out)
			}
			at, _ := filepath.Glob(filepath.Join(into, "표본 자료*"))
			if len(at) != 1 {
				t.Fatalf("%v", at)
			}
			want, _ := os.ReadFile(filepath.Join(d, "want.txt"))
			got := map[string]string{}
			for n, h := range tree(t, at[0]) {
				if st, err := os.Stat(filepath.Join(at[0], n)); err == nil && !st.IsDir() {
					got[filepath.ToSlash(n)] = h
				}
			}
			lines := strings.Split(strings.TrimSpace(string(want)), "\n")
			for _, l := range lines {
				h, name, _ := strings.Cut(l, "  ")
				if got[name] != h {
					t.Errorf("다르다: %s", name)
				}
			}
			if len(got) != len(lines) || len(lines) < 5 {
				t.Errorf("파일 수가 다르다: %d, %d", len(got), len(lines))
			}
		})
	}
}

// 리눅스에서 만든 DB 사본은 Windows에서 아직 되살리지 못한다. 됐다고 하지 않고, 무엇이 없어서인지 말해야 한다.
func TestWinDatabaseSampleIsHonest(t *testing.T) {
	all, _ := filepath.Glob("../../contracts/samples/*/db/paper.txt")
	if len(all) == 0 {
		t.Fatal("표본이 없다")
	}
	k := buildWin(t)
	for _, p := range all {
		repo, into := filepath.Join(t.TempDir(), "repo"), filepath.Join(t.TempDir(), "out")
		if err := os.CopyFS(repo, os.DirFS(filepath.Join(filepath.Dir(p), "repo"))); err != nil {
			t.Fatal(err)
		}
		pw, _ := os.ReadFile(p)
		out, err := k.try(repo+"\n"+string(pw), "rescue", "--into", into)
		t.Log(out)
		if err == nil || strings.Contains(out, "모두 같") || !strings.Contains(out, "PostgreSQL") {
			t.Errorf("정직하지 않다: %v\n%s", err, out)
		}
	}
}
