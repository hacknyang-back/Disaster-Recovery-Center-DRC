//go:build linux

package tests

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform/linux"
)

func TestMain(m *testing.M) {
	linux.Init()
	if len(os.Args) > 1 && os.Args[1] == "drc-probe-child" {
		var p platform.Probe
		_ = json.NewDecoder(os.Stdin).Decode(&p)
		uid := fmt.Sprint(os.Getuid())
		status, _ := os.ReadFile("/proc/self/status")
		ents, _ := os.ReadDir("/")
		var root []string
		for _, e := range ents {
			root = append(root, e.Name())
		}
		_ = os.WriteFile(filepath.Join(os.Args[2], "안에서 쓴 것"), []byte("ok"), 0o600)
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"proof": p.Try(), "uid": uid, "status": string(status), "root": root, "env": os.Environ()})
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type child struct {
	Proof  platform.Proof
	UID    string
	Status string
	Root   []string
	Env    []string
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

// in1 은 칸 안에서 부르는 이름이다. "안쪽"이면 지킬 폴더 안에 있어도 다른 이름으로 불러서 돌 수 있어야 한다.
func in1(work string) string {
	if filepath.Base(work) == "홈 안의 상태" {
		return "/drc/room"
	}
	return work
}

func runChild(t *testing.T, l linux.Linux, work string, p platform.Probe, net bool) (child, error) {
	self, _ := os.Executable()
	in, _ := json.Marshal(p)
	r, err := l.Sandbox(ctx, platform.SandboxSpec{Program: self, Args: []string{"drc-probe-child", in1(work)}, Stdin: in, Writable: []platform.Bind{{Host: work, In: in1(work)}}, Network: net, Probe: p})
	var c child
	if err == nil {
		if e := json.Unmarshal(r.Stdout, &c); e != nil {
			t.Fatalf("칸 안의 답을 읽지 못했다: %v\n%s\n%s", e, r.Stdout, r.Stderr)
		}
	}
	return c, err
}

// C12: 격리를 안에서 확인한다. 끄면 드러난다.
func TestC12Sandbox(t *testing.T) {
	if !want(t).SandboxExists {
		t.Skip("NOT RUN")
	}
	t.Setenv("DRC_LEAK_ME", pass)
	work, prod, office := scene(t)
	door, visits, shut, err := platform.OpenDoor()
	if err != nil {
		t.Fatal(err)
	}
	defer shut()
	home, _ := os.UserHomeDir()
	p := platform.Probe{Hidden: []string{office, filepath.Join(office, "p", "조각"), prod, home}, DenyWrite: []string{prod, office, home, "/usr"}, Door: door}
	c, err := runChild(t, linux.Linux{}, work, p, false)
	if err != nil {
		t.Fatal(err)
	}
	if !c.Proof.OK(true) || c.Proof.Tried != 9 || visits() != 0 {
		t.Fatalf("격리되지 않았다: %+v 방문 %d", c.Proof, visits())
	}
	if c.UID != fmt.Sprint(os.Getuid()) || !strings.Contains(c.Status, "CapEff:\t0000000000000000") || !strings.Contains(c.Status, "NoNewPrivs:\t1") {
		t.Errorf("권한이 남았다: uid %s\n%s", c.UID, c.Status)
	}
	if strings.Contains(strings.Join(c.Env, " "), pass) {
		t.Errorf("환경 변수가 새어 들어갔다: %v", c.Env)
	}
	if b, _ := os.ReadFile(filepath.Join(work, "안에서 쓴 것")); string(b) != "ok" {
		t.Error("시험 폴더에는 쓸 수 있어야 한다")
	}

	t.Run("네트워크를 켠 칸은 켜졌다고 말한다", func(t *testing.T) {
		c, err := runChild(t, linux.Linux{}, work, p, true)
		if err != nil {
			t.Fatal(err)
		}
		if c.Proof.Network != "open" || c.Proof.OK(true) || visits() == 0 || !c.Proof.Hidden {
			t.Fatalf("%+v", c.Proof)
		}
	})
	t.Run("격리를 끄면 시작하지 않는다", func(t *testing.T) {
		if _, err := runChild(t, linux.WithoutIsolation(linux.Linux{}), work, p, false); !errors.Is(err, platform.ErrNoIsolation) {
			t.Fatalf("격리 없이 켜졌다: %v", err)
		}
	})
	t.Run("격리 없이 해 보면 드러난다", func(t *testing.T) { // 해 보는 코드가 정말 가려내는지의 확인
		if r := p.Try(); r.OK(true) || r.Hidden || r.ProdWrite != "allowed" || r.Network != "open" {
			t.Fatalf("격리가 없는데 있다고 한다: %+v", r)
		}
	})
	t.Run("아무것도 안 해 봤으면 증거가 아니다", func(t *testing.T) {
		if (platform.Probe{}).Try().OK(false) {
			t.Fatal("해 본 것이 없는데 통과했다")
		}
	})
	t.Run("지킬 폴더 안의 시험 폴더도 다른 이름으로 붙이면 떼어 놓을 수 있다", func(t *testing.T) { // 홈 폴더를 지키면 노아의 상태 폴더가 그 안에 있다
		w := filepath.Join(prod, "홈 안의 상태")
		if err := os.MkdirAll(w, 0o700); err != nil {
			t.Fatal(err)
		}
		c, err := runChild(t, linux.Linux{}, w, p, false)
		if err != nil || !c.Proof.OK(true) {
			t.Fatalf("%v %+v", err, c.Proof)
		}
	})
	t.Run("붙일 폴더 안에 가려야 할 폴더가 있으면 시작하지 않는다", func(t *testing.T) { // 다른 이름으로 붙이면 칸 안에서는 알아챌 수 없다
		self, _ := os.Executable()
		link := filepath.Join(t.TempDir(), "저장소인 척")
		if err := os.Symlink(filepath.Dir(prod), link); err != nil {
			t.Fatal(err)
		}
		for _, host := range []string{prod, filepath.Dir(prod), link} {
			_, err := (linux.Linux{}).Sandbox(ctx, platform.SandboxSpec{Program: self, Args: []string{"drc-probe-child", "/drc/room"}, Stdin: []byte("{}"),
				Writable: []platform.Bind{{Host: work, In: "/drc/room"}}, ReadOnly: []platform.Bind{{Host: host, In: "/drc/store"}}, Probe: p})
			if !errors.Is(err, platform.ErrNoIsolation) {
				t.Errorf("%s: %v", host, err)
			}
		}
	})
	t.Run("시험 폴더가 운영 폴더와 겹치면 시작하지 않는다", func(t *testing.T) {
		for _, w := range []string{prod, filepath.Join(prod, "안쪽"), filepath.Dir(prod)} {
			_ = os.MkdirAll(w, 0o700)
			if _, err := runChild(t, linux.Linux{}, w, p, false); !errors.Is(err, platform.ErrNoIsolation) {
				t.Errorf("%s: %v", w, err)
			}
		}
	})
}

func TestSecretFiles(t *testing.T) {
	l := linux.Linux{Secrets: filepath.Join(t.TempDir(), "secrets")}
	if err := l.SaveSecret("s_far.key", []byte(pass)); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(l.Secrets, "s_far.key")
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o600 {
		t.Errorf("권한이 %v", st.Mode())
	}
	if b, err := l.LoadSecret("s_far.key"); err != nil || string(b) != pass {
		t.Errorf("%q %v", b, err)
	}
	_ = os.Chmod(p, 0o644)
	if _, err := l.LoadSecret("s_far.key"); err == nil {
		t.Error("남이 볼 수 있는 비밀을 그냥 썼다")
	}
	for _, n := range []string{"../x", "a/b", "", ".hidden", "a..b"} {
		if l.SaveSecret(n, nil) == nil {
			t.Errorf("이름 %q를 받았다", n)
		}
	}
	if ps := l.CheckInstall(l.Secrets); len(ps) != 0 {
		t.Errorf("%v", ps)
	}
	_ = os.Chmod(l.Secrets, 0o755)
	if ps := l.CheckInstall(l.Secrets); len(ps) == 0 {
		t.Error("남이 볼 수 있는 폴더를 못 알아챘다")
	}
}

// 메모리에서 내보내는 일이 파이프에서 멈추면 그 뒤의 백업이 모두 멈춘다.
func TestForgetNeverHangs(t *testing.T) {
	d := t.TempDir()
	p, q := filepath.Join(d, "a"), filepath.Join(d, "b")
	stop, done := make(chan struct{}), make(chan struct{})
	go func() { // 누가 파일과 파이프를 쉬지 않고 바꿔 놓는다
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			_ = os.WriteFile(q, []byte("x"), 0o600)
			_ = os.Rename(q, p)
			_ = syscall.Mkfifo(q, 0o600)
			_ = os.Rename(q, p)
		}
	}()
	end := make(chan struct{})
	go func() {
		for range 3000 {
			linux.Linux{}.Forget(ctx, d)
		}
		close(end)
	}()
	select {
	case <-end:
	case <-time.After(2 * time.Minute):
		t.Error("멈췄다")
	}
	close(stop)
	<-done
}
