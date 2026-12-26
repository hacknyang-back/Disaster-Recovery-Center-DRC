//go:build linux

package linux

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/proc"
)

// 시험 칸은 리눅스의 이름공간으로 만든다. 새 파일 시스템의 뿌리는 비어 있고, 적어 준 경로만 붙인다.
// systemd의 설정을 쓰지 않는 까닭: 일반 사용자의 서비스에서 격리 설정이 조용히 무시되는 것을 봤다(DESIGN 8.1).
// 여기서는 하나라도 안 되면 켜지 않는다.

const (
	initName = "drc-sandbox-init"
	specEnv  = "DRC_SANDBOX_SPEC"
	failCode = 97 // 칸을 만들지 못했다
)

type initSpec struct {
	Root     string
	Program  string
	Args     []string
	ReadOnly []platform.Bind
	Writable []platform.Bind
}

// system 은 프로그램이 켜지는 데 필요한 것뿐이다. 홈 폴더, /srv, /var, /mnt, /media, /run은 보이지 않는다.
var system = []string{"/usr", "/bin", "/sbin", "/lib", "/lib32", "/lib64", "/libx32",
	"/etc/ld.so.cache", "/etc/ld.so.conf", "/etc/ld.so.conf.d", "/etc/alternatives", "/etc/passwd", "/etc/group", "/etc/nsswitch.conf",
	"/etc/hosts", "/etc/resolv.conf", "/etc/ssl", "/etc/ca-certificates", "/etc/localtime",
	"/dev/null", "/dev/zero", "/dev/full", "/dev/random", "/dev/urandom"}

// Init 은 모든 프로그램이 맨 처음에 부른다. 칸을 만드는 단계로 켜진 것이면 여기서 끝까지 하고 돌아오지 않는다.
func Init() {
	if len(os.Args) == 0 || os.Args[0] != initName {
		return
	}
	var s initSpec
	err := json.Unmarshal([]byte(os.Getenv(specEnv)), &s)
	if err == nil {
		err = enter(s)
	}
	fmt.Fprintln(os.Stderr, "시험 칸을 만들지 못했습니다:", err)
	os.Exit(failCode)
}

func enter(s initSpec) error {
	runtime.LockOSThread()
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("바깥과 떼어 놓기: %w", err)
	}
	if err := unix.Mount("tmpfs", s.Root, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV, "mode=0755,size=64m"); err != nil {
		return fmt.Errorf("빈 뿌리: %w", err)
	}
	for _, d := range []string{"/proc", "/tmp", "/dev", "/etc", "/.old"} {
		if err := os.MkdirAll(s.Root+d, 0o755); err != nil {
			return err
		}
	}
	for _, p := range []string{"/tmp", "/dev/shm"} { // 이 칸과 함께 사라지는 자리. 붙일 것보다 먼저 둔다
		if err := os.MkdirAll(s.Root+p, 0o755); err != nil {
			return err
		}
		if err := unix.Mount("tmpfs", s.Root+p, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV, "mode=1777"); err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
	}
	for _, p := range system {
		if err := attach(s.Root, platform.Bind{Host: p, In: p}, true, true); err != nil {
			return err
		}
	}
	for _, p := range s.ReadOnly {
		if err := attach(s.Root, p, true, false); err != nil {
			return err
		}
	}
	for _, p := range s.Writable {
		if err := attach(s.Root, p, false, false); err != nil {
			return err
		}
	}
	if err := unix.Mount("proc", s.Root+"/proc", "proc", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, ""); err != nil {
		return fmt.Errorf("/proc: %w", err)
	}
	if err := unix.PivotRoot(s.Root, s.Root+"/.old"); err != nil {
		return fmt.Errorf("뿌리 바꾸기: %w", err)
	}
	if err := unix.Chdir("/"); err != nil {
		return err
	}
	if err := unix.Unmount("/.old", unix.MNT_DETACH); err != nil {
		return fmt.Errorf("옛 뿌리 떼기: %w", err)
	}
	_ = os.Remove("/.old")
	if err := unix.MountSetattr(unix.AT_FDCWD, "/", 0, &unix.MountAttr{Attr_set: unix.MOUNT_ATTR_RDONLY}); err != nil {
		return fmt.Errorf("뿌리 잠그기: %w", err)
	}
	_ = unix.Setrlimit(unix.RLIMIT_CORE, &unix.Rlimit{}) // 죽을 때 메모리(암호가 있을 수 있다)를 파일로 남기지 않는다
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return err
	}
	if err := unix.Prctl(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_CLEAR_ALL, 0, 0, 0); err != nil {
		return err
	}
	env := []string{"HOME=/tmp", "TMPDIR=/tmp", "TZ=UTC", "LC_ALL=C.UTF-8", "PATH=/usr/bin:/bin"}
	return fmt.Errorf("프로그램 켜기: %w", syscall.Exec(s.Program, append([]string{s.Program}, s.Args...), env))
}

// attach 는 바깥의 경로를 칸 안의 같은 자리에 붙인다. 링크는 가리키는 곳의 내용을 붙인다.
func attach(root string, b platform.Bind, ro, optional bool) error {
	p := b.In
	real, err := filepath.EvalSymlinks(b.Host)
	if err != nil {
		if optional && errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("%s: %w", filepath.Base(p), err)
	}
	st, err := os.Stat(real)
	if err != nil {
		return err
	}
	to := filepath.Join(root, p)
	if st.IsDir() {
		err = os.MkdirAll(to, 0o755)
	} else if err = os.MkdirAll(filepath.Dir(to), 0o755); err == nil {
		var f *os.File
		if f, err = os.OpenFile(to, os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			_ = f.Close()
		}
	}
	if err != nil {
		return fmt.Errorf("%s 자리 만들기: %w", filepath.Base(p), err)
	}
	if err := unix.Mount(real, to, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
		return fmt.Errorf("%s 붙이기: %w", filepath.Base(p), err)
	}
	attr := unix.MountAttr{Attr_set: unix.MOUNT_ATTR_NOSUID}
	if ro {
		attr.Attr_set |= unix.MOUNT_ATTR_RDONLY
	}
	if err := unix.MountSetattr(unix.AT_FDCWD, to, unix.AT_RECURSIVE, &attr); err != nil {
		return fmt.Errorf("%s 잠그기: %w", filepath.Base(p), err)
	}
	return nil
}

// Sandbox 는 떼어 놓은 칸에서 프로그램을 켠다. 칸을 만들지 못했으면 ErrNoIsolation이다. 그냥 켜는 길은 없다.
func (l Linux) Sandbox(ctx context.Context, s platform.SandboxSpec) (proc.Result, error) {
	none := proc.Result{Code: -1}
	for _, w := range s.Writable {
		for _, bad := range slices.Concat(s.Probe.Hidden, s.Probe.DenyWrite) {
			if inside(bad, w.Host) || inside(bad, w.In) || inside(w.In, bad) && bad != "/" { // 운영 폴더가 시험 폴더 안에 있거나, 칸 안에서 같은 이름으로 보인다
				return none, fmt.Errorf("%w: 시험 폴더와 지킬 폴더가 겹칩니다", platform.ErrNoIsolation)
			}
		}
	}
	for _, r := range s.ReadOnly { // 다른 이름으로 붙이므로, 가려야 할 폴더를 품고 있어도 칸 안에서는 알아채지 못한다. 붙이기 전에 본다
		at, err := filepath.EvalSymlinks(r.Host)
		if err != nil {
			return none, fmt.Errorf("%w: 칸에 붙일 것을 읽지 못했습니다(%v)", platform.ErrNoIsolation, err)
		}
		for _, h := range s.Probe.Hidden {
			if q, err := filepath.EvalSymlinks(h); err == nil {
				h = q
			}
			if inside(h, at) {
				return none, fmt.Errorf("%w: 칸에 붙일 폴더 안에 가려야 할 폴더가 있습니다", platform.ErrNoIsolation)
			}
		}
	}
	root, err := os.MkdirTemp("", "drc-room-")
	if err != nil {
		return none, err
	}
	defer os.Remove(root)
	self, err := os.Executable()
	if err != nil {
		return none, err
	}
	program := "/drc/bin/" + filepath.Base(s.Program) // 프로그램이 지킬 폴더 안에 깔려 있어도 그 폴더의 이름이 칸 안에 생기지 않게 한다
	spec, _ := json.Marshal(initSpec{Root: root, Program: program, Args: s.Args, Writable: s.Writable, ReadOnly: append([]platform.Bind{{Host: s.Program, In: program}}, s.ReadOnly...)})
	x := exec.CommandContext(ctx, self)
	x.Args = []string{initName}
	x.Env = []string{specEnv + "=" + string(spec)}
	x.Stdin = bytes.NewReader(s.Stdin)
	var out, said proc.Capped
	out.Max, said.Max = 64<<20, 64<<10
	x.Stdout, x.Stderr = &out, &said
	flags := syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS | syscall.CLONE_NEWPID | syscall.CLONE_NEWIPC | syscall.CLONE_NEWUTS
	if !s.Network {
		flags |= syscall.CLONE_NEWNET
	}
	if l.noIsolation { // 시험에서만 켠다: 격리를 끄면 시작하지 않는지 본다
		flags = 0
	}
	x.SysProcAttr = &syscall.SysProcAttr{Cloneflags: uintptr(flags), Setpgid: true, Pdeathsig: syscall.SIGKILL,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: os.Getuid(), HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: os.Getgid(), HostID: os.Getgid(), Size: 1}},
		AmbientCaps: []uintptr{unix.CAP_SYS_ADMIN}}
	if l.noIsolation {
		x.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	}
	x.Cancel = func() error { return syscall.Kill(-x.Process.Pid, syscall.SIGKILL) }
	x.WaitDelay = 8 * time.Second
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := x.Start(); err != nil {
		return none, fmt.Errorf("%w: 이 컴퓨터가 일반 사용자의 격리를 허락하지 않습니다(%v)", platform.ErrNoIsolation, err)
	}
	err = x.Wait()
	r := proc.Result{Code: x.ProcessState.ExitCode(), Stdout: out.Bytes(), Stderr: said.String(), Over: out.Over}
	if ctx.Err() != nil {
		return r, ctx.Err()
	}
	if r.Code == failCode {
		return r, fmt.Errorf("%w: %s", platform.ErrNoIsolation, strings.TrimSpace(r.Stderr))
	}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return r, err
	}
	return r, nil
}

func inside(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && (rel == "." || filepath.IsLocal(rel))
}
