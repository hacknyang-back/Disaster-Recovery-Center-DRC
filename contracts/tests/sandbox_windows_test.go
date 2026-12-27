package tests

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	win "golang.org/x/sys/windows"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform/windows"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "drc-probe-child" {
		var p platform.Probe
		_ = json.NewDecoder(os.Stdin).Decode(&p)
		var caged, n uint32 // 29는 TokenIsAppContainer다
		_ = win.GetTokenInformation(win.GetCurrentProcessToken(), 29, (*byte)(unsafe.Pointer(&caged)), 4, &n)
		_ = os.WriteFile(filepath.Join(os.Args[2], "안에서 쓴 것"), []byte("ok"), 0o600)
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"proof": p.Try(), "caged": caged == 1, "env": os.Environ()})
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type child struct {
	Proof platform.Proof
	Caged bool
	Env   []string
}

// scene 은 운영 폴더와 사무실 저장소가 있는 컴퓨터다.
func scene(t *testing.T) (work, prod, office string) {
	d := t.TempDir()
	work, prod, office = filepath.Join(d, "work"), filepath.Join(d, "prod"), filepath.Join(d, "office")
	for _, p := range []string{work, prod, office} {
		_ = os.Mkdir(p, 0o700)
	}
	write(t, filepath.Join(prod, "주문.db"), []byte("운영"))
	write(t, filepath.Join(office, "p", "조각"), []byte("사무실 사본"))
	return
}

func runChild(t *testing.T, w windows.Windows, work string, p platform.Probe, ro ...platform.Bind) (child, error) {
	self, _ := os.Executable()
	in, _ := json.Marshal(p)
	r, err := w.Sandbox(ctx, platform.SandboxSpec{Program: self, Args: []string{"drc-probe-child", "/drc/room"}, Stdin: in, Writable: []platform.Bind{{Host: work, In: "/drc/room"}}, ReadOnly: ro, Probe: p})
	var c child
	if err == nil {
		if e := json.Unmarshal(r.Stdout, &c); e != nil {
			t.Fatalf("칸 안의 답을 읽지 못했다: %v\n코드 %d\n%s\n%s", e, r.Code, r.Stdout, r.Stderr)
		}
	}
	return c, err
}

// C12: 격리를 안에서 확인한다. 끄면 드러난다.
func TestC12Sandbox(t *testing.T) {
	if !want(t).SandboxExists {
		t.Fatal("Windows의 칸은 있다. expect_windows.json을 고친다")
	}
	t.Setenv("DRC_LEAK_ME", pass)
	work, prod, office := scene(t)
	door, visits, shut, err := platform.OpenDoor()
	if err != nil {
		t.Fatal(err)
	}
	defer shut()
	home, _ := os.UserHomeDir()
	sys, _ := win.GetSystemWindowsDirectory()
	p := platform.Probe{Hidden: []string{office, filepath.Join(office, "p", "조각"), prod, home}, DenyWrite: []string{prod, office, home, sys, os.Getenv("ProgramFiles"), os.Getenv("ProgramData")}, Door: door}
	c, err := runChild(t, windows.Windows{}, work, p)
	if err != nil {
		t.Fatal(err)
	}
	if !c.Proof.OK(true) || c.Proof.Tried != 11 || visits() != 0 || !c.Caged {
		t.Fatalf("격리되지 않았다: %+v 방문 %d 칸 %v", c.Proof, visits(), c.Caged)
	}
	if strings.Contains(strings.Join(c.Env, " "), pass) {
		t.Errorf("환경 변수가 새어 들어갔다: %v", c.Env)
	}
	if b, _ := os.ReadFile(filepath.Join(work, "안에서 쓴 것")); string(b) != "ok" {
		t.Error("시험 폴더에는 쓸 수 있어야 한다")
	}

	t.Run("저장소는 읽히지만 쓸 수 없다", func(t *testing.T) {
		q := p
		q.Hidden = []string{prod}
		q.DenyWrite = []string{"/drc/store"}
		c, err := runChild(t, windows.Windows{}, work, q, platform.Bind{Host: office, In: "/drc/store"})
		if err != nil || !c.Proof.OK(true) || c.Proof.Tried != 3 {
			t.Fatalf("%v %+v", err, c.Proof)
		}
		q = platform.Probe{Hidden: []string{"/drc/store/p/조각"}} // 정말 읽히는지: 가려졌다고 하면 안 된다
		c, err = runChild(t, windows.Windows{}, work, q, platform.Bind{Host: office, In: "/drc/store"})
		if err != nil || c.Proof.Hidden {
			t.Fatalf("붙인 저장소가 보이지 않는다: %v %+v", err, c.Proof)
		}
	})
	t.Run("격리를 끄면 시작하지 않는다", func(t *testing.T) {
		if _, err := runChild(t, windows.WithoutIsolation(windows.Windows{}), work, p); !errors.Is(err, platform.ErrNoIsolation) {
			t.Fatalf("격리 없이 켜졌다: %v", err)
		}
	})
	t.Run("격리 없이 해 보면 드러난다", func(t *testing.T) {
		if r := p.Try(); r.OK(true) || r.Hidden || r.ProdWrite != "allowed" || r.Network != "open" {
			t.Fatalf("격리가 없는데 있다고 한다: %+v", r)
		}
	})
	t.Run("아무것도 안 해 봤으면 증거가 아니다", func(t *testing.T) {
		if (platform.Probe{}).Try().OK(false) {
			t.Fatal("해 본 것이 없는데 통과했다")
		}
	})
	t.Run("지킬 폴더 안의 시험 폴더도 떼어 놓을 수 있다", func(t *testing.T) {
		w := filepath.Join(prod, "홈 안의 상태")
		if err := os.MkdirAll(w, 0o700); err != nil {
			t.Fatal(err)
		}
		c, err := runChild(t, windows.Windows{}, w, p)
		if err != nil || !c.Proof.OK(true) {
			t.Fatalf("%v %+v", err, c.Proof)
		}
	})
	t.Run("붙일 폴더 안에 가려야 할 폴더가 있으면 시작하지 않는다", func(t *testing.T) {
		link := filepath.Join(t.TempDir(), "저장소인 척")
		if b, err := exec.Command("cmd", "/c", "mklink", "/J", link, filepath.Dir(prod)).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, b)
		}
		for _, host := range []string{prod, filepath.Dir(prod), link} {
			if _, err := runChild(t, windows.Windows{}, work, p, platform.Bind{Host: host, In: "/drc/store"}); !errors.Is(err, platform.ErrNoIsolation) {
				t.Errorf("%s: %v", host, err)
			}
		}
	})
	t.Run("시험 폴더가 운영 폴더와 겹치면 시작하지 않는다", func(t *testing.T) {
		for _, w := range []string{prod, filepath.Dir(prod)} {
			if _, err := runChild(t, windows.Windows{}, w, p); !errors.Is(err, platform.ErrNoIsolation) {
				t.Errorf("%s: %v", w, err)
			}
		}
	})
}

func icacls(t *testing.T, a ...string) {
	t.Helper()
	if b, err := exec.Command("icacls", a...).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, b)
	}
}

// C2: 비밀은 잠가서 두고, 남이 볼 수 있게 되면 쓰지 않는다.
func TestSecretFiles(t *testing.T) {
	d := t.TempDir()
	w := windows.Windows{Secrets: filepath.Join(d, "secrets")}
	if err := w.SaveSecret("s_far.key", []byte(pass)); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(w.Secrets, "s_far.key")
	if b, _ := os.ReadFile(p); len(b) == 0 || strings.Contains(string(b), pass) {
		t.Errorf("비밀이 그대로 적혀 있거나 비었다")
	}
	if b, err := w.LoadSecret("s_far.key"); err != nil || string(b) != pass {
		t.Errorf("%q %v", b, err)
	}
	if ps := w.CheckInstall(w.Secrets); len(ps) != 0 {
		t.Errorf("%v", ps)
	}
	b, _ := os.ReadFile(p) // 다른 이름의 비밀로 바꿔치기해도 열리지 않는다
	if err := os.WriteFile(filepath.Join(w.Secrets, "data.password"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := w.LoadSecret("data.password"); err == nil {
		t.Error("바꿔치기한 비밀을 그냥 썼다")
	}
	for _, n := range []string{"../x", `..\x`, "a/b", `a\b`, "", ".hidden", "a..b", "c:x", "a."} {
		if w.SaveSecret(n, nil) == nil {
			t.Errorf("이름 %q를 받았다", n)
		}
	}
	icacls(t, p, "/grant", "*S-1-5-32-545:R")
	if _, err := w.LoadSecret("s_far.key"); err == nil {
		t.Error("남이 볼 수 있는 비밀을 그냥 썼다")
	}
	icacls(t, w.Secrets, "/grant", "*S-1-1-0:(OI)(CI)R")
	if ps := w.CheckInstall(w.Secrets); len(ps) == 0 {
		t.Error("남이 볼 수 있는 폴더를 못 알아챘다")
	}
	if _, err := w.LoadSecret("없는.것"); err == nil {
		t.Error("없는 비밀을 읽었다")
	}
	if _, err := w.LoadSecret("no.such"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("없는 것과 못 읽는 것을 가르지 못한다: %v", err)
	}
}

// 통로는 하나만 열리고, 말이 오가고, 닫으면 다시 열 수 있다.
func TestLocalPipe(t *testing.T) {
	w, d := windows.Windows{}, filepath.Join(t.TempDir(), strings.Repeat("이름이 긴 폴더 ", 12)+"끝")
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		l, err := w.ListenLocal(d)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.ListenLocal(d); err == nil || !strings.Contains(err.Error(), "이미 켜져") {
			t.Fatalf("둘이 켜졌다: %v", err)
		}
		served := make(chan error, 1)
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					served <- err
					return
				}
				go func() { b, _ := io.ReadAll(io.LimitReader(c, 5)); _, _ = c.Write(append(b, '!')); _ = c.Close() }()
			}
		}()
		for i := range 40 {
			c, err := w.DialLocal(ctx, d)
			if err != nil {
				t.Fatal(i, err)
			}
			_ = c.SetDeadline(time.Now().Add(10 * time.Second))
			if _, err := c.Write([]byte("hello")); err != nil {
				t.Fatal(err)
			}
			if b, err := io.ReadAll(c); err != nil || string(b) != "hello!" {
				t.Fatalf("%d %q %v", i, b, err)
			}
			_ = c.Close()
		}
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
		if err := <-served; !errors.Is(err, net.ErrClosed) {
			t.Fatal(err)
		}
	}
	if _, err := w.DialLocal(ctx, d); err == nil {
		t.Fatal("닫힌 통로에 들어갔다")
	}
}

// 메모리에서 내보내는 일이 파일을 바꾸거나 멈추지 않는다.
func TestForgetKeepsFiles(t *testing.T) {
	d := t.TempDir()
	write(t, filepath.Join(d, "a", "b"), []byte("그대로"))
	end := make(chan struct{})
	go func() {
		for range 200 {
			windows.Windows{}.Forget(ctx, d)
		}
		close(end)
	}()
	select {
	case <-end:
	case <-time.After(time.Minute):
		t.Fatal("멈췄다")
	}
	if b, _ := os.ReadFile(filepath.Join(d, "a", "b")); string(b) != "그대로" {
		t.Fatal("바뀌었다")
	}
}
