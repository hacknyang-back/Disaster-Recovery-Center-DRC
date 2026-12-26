package kopia_test

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	win "golang.org/x/sys/windows"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine/kopia"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform/windows"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/proc"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/packaging/windows/answer"
)

// needAdmin 은 관리자 권한이 있어야 하는 시험이다. 일회용 Windows(DRC_TEST_ADMIN=1)에서는 건너뛰지 않고 실패한다.
func needAdmin(t *testing.T) {
	if os.Getenv("DRC_TEST_ADMIN") == "1" {
		if !win.GetCurrentProcessToken().IsElevated() {
			t.Fatal("관리자 권한으로 돌려야 한다")
		}
		return
	}
	t.Skip("NOT RUN: 일회용 Windows에서만 한다(DRC_TEST_ADMIN=1)")
}

// 첫 일: 노아가 만든 VSS 사본을 Kopia가 읽는가. 다른 프로그램이 열어 둔 파일도 담기는가.
func TestEngineReadsOurShadow(t *testing.T) {
	needAdmin(t)
	bin := os.Getenv("DRC_TEST_KOPIA")
	d := t.TempDir()
	src := filepath.Join(d, "사무실 문서")
	k := answer.Make(100)
	if err := k.Save(filepath.Join(d, "정답.json")); err != nil {
		t.Fatal(err)
	}
	if err := k.Plant(src); err != nil {
		t.Fatal(err)
	}
	busy := filepath.Join(src, "장부", "열어 둔 장부.xlsx")
	h, err := answer.Lock(busy)
	if err != nil {
		t.Fatal(err)
	}
	defer win.CloseHandle(h)
	if _, err := os.ReadFile(busy); err == nil {
		t.Fatal("잠근 파일이 읽힌다. 시험이 아무것도 보지 못한다")
	}
	ctx := t.Context()
	f, err := windows.Windows{}.Freeze(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	if !f.Exact {
		t.Fatal("한 순간이 아니다")
	}
	t.Log("붙잡은 자리:", f.Path)
	// 붙잡은 뒤에 원본을 바꾼다. 사본에는 바뀌기 앞의 것이 들어야 한다
	if err := os.WriteFile(filepath.Join(src, "거래처", "계약서.txt"), []byte("붙잡은 뒤에 바뀐 내용"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "뒤늦게 생김.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e := kopia.Engine{Path: bin, TempDir: filepath.Join(d, "tmp")}
	r, sec := engine.Repo{Path: filepath.Join(d, "보관")}, engine.Secrets{Password: engine.NewSecret("vss-test-only")}
	if err := e.Create(ctx, r, sec); err != nil {
		t.Fatal(err)
	}
	x, err := e.Open(ctx, r, sec, engine.OpenOpts{})
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	var out []string // 담지 못한다고 정답지에 적은 것은 노아가 백업에서 뺀다. 여기서는 엔진만 본다
	for _, it := range k.Items {
		if it.Want == answer.Gone {
			out = append(out, it.Path)
		}
	}
	s, err := x.Backup(ctx, engine.BackupSpec{ReadFrom: f.Path, RecordAs: "/i-1", Exclude: out, Tags: map[string]string{"kind": "folder"}}, nil)
	if err != nil || s.Failed != 0 {
		t.Fatalf("엔진이 사본을 끝까지 읽지 못했다: %+v %v", s, err)
	}
	if err := f.Release(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(f.Path); err == nil {
		t.Error("놓아준 사본이 남아 있다")
	}
	into, err := engine.NewEmptyDir(filepath.Join(d, "되살림"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := x.Restore(ctx, s.ID, "", into, nil); err != nil {
		t.Fatal(err)
	}
	g := k.Mark(into.Path())
	t.Log(g)
	if !g.Perfect() {
		t.Fatal("정답지와 다르다")
	}
}

// 서비스가 강제로 죽어도 사본이 곧 사라진다. 이 시험은 자기를 한 번 더 켜서, 붙잡은 채로 그것을 죽인다.
func TestShadowGoesWhenServiceIsKilled(t *testing.T) {
	if d := os.Getenv("DRC_FREEZE_AND_WAIT"); d != "" {
		if _, err := proc.Run(t.Context(), proc.Cmd{Path: filepath.Join(os.Getenv("SystemRoot"), "System32", "hostname.exe")}); err != nil { // 서비스처럼 작업 묶음에 든다
			t.Fatal(err)
		}
		f, err := windows.Windows{}.Freeze(t.Context(), d)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = os.Stdout.WriteString("AT " + f.Path + "\n")
		select {}
	}
	needAdmin(t)
	me, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	x := exec.Command(me, "-test.run=^TestShadowGoesWhenServiceIsKilled$")
	x.Env = append(os.Environ(), "DRC_FREEZE_AND_WAIT="+t.TempDir())
	out, _ := x.StdoutPipe()
	if err := x.Start(); err != nil {
		t.Fatal(err)
	}
	at := firstAt(t, out)
	_ = x.Process.Kill()
	_, _ = x.Process.Wait()
	goneWithin(t, at, time.Minute)
}

// 붙들고 있던 자식까지 강제로 죽었을 때 Windows가 언제 치우는지 잰다. 오래 걸려 따로 켠다.
func TestShadowGoesWhenHolderIsKilled(t *testing.T) {
	if os.Getenv("DRC_TEST_SLOW") != "1" {
		t.Skip("NOT RUN: 오래 걸려 따로 돌린다(DRC_TEST_SLOW=1)")
	}
	needAdmin(t)
	vol, err := exec.Command("mountvol", filepath.VolumeName(t.TempDir())+`\`, "/L").Output()
	if err != nil {
		t.Fatal(err)
	}
	me, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	x := exec.Command(me, "noah-vss-hold", strings.TrimSpace(string(vol)))
	in, _ := x.StdinPipe()
	defer in.Close()
	out, _ := x.StdoutPipe()
	if err := x.Start(); err != nil {
		t.Fatal(err)
	}
	line, _ := bufio.NewReader(out).ReadString('\n')
	at := strings.TrimSpace(line) + `\`
	if _, err := os.Lstat(at); err != nil {
		t.Fatalf("붙잡지 못했다: %q %v", line, err)
	}
	_ = x.Process.Kill()
	_ = x.Wait()
	goneWithin(t, at, 20*time.Minute)
}

func firstAt(t *testing.T, r io.Reader) string {
	s := bufio.NewScanner(r)
	for s.Scan() {
		if at, ok := strings.CutPrefix(s.Text(), "AT "); ok {
			if _, err := os.Lstat(at); err != nil {
				t.Fatal("붙잡은 사본이 보이지 않는다: ", err)
			}
			return at
		}
		t.Log(s.Text())
	}
	t.Fatal("붙잡지 못했다")
	return ""
}

func goneWithin(t *testing.T, at string, d time.Duration) {
	t.Helper()
	for t0 := time.Now(); time.Since(t0) < d; time.Sleep(time.Second) {
		if _, err := os.Lstat(at); err != nil {
			t.Logf("%v 뒤에 사라졌다", time.Since(t0).Round(time.Second))
			return
		}
	}
	t.Fatalf("%v가 지나도 남아 있다: %s", d, at)
}
