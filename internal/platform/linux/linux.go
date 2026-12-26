//go:build linux

// Package linux 는 운영체제 약속의 리눅스 쪽이다.
package linux

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform"
)

type Linux struct {
	Secrets     string // 비밀을 두는 폴더. 0700
	noIsolation bool
}

// WithoutIsolation 은 시험에서만 쓴다. 격리를 끄면 정말 시작하지 않는지 보려고 일부러 끈다.
func WithoutIsolation(l Linux) Linux { l.noIsolation = true; return l }

func (Linux) Describe() platform.HostInfo {
	h := platform.HostInfo{OS: "linux", CPUs: runtime.NumCPU()}
	h.Name, _ = os.Hostname()
	if b, err := os.ReadFile("/proc/meminfo"); err == nil {
		if f := strings.Fields(string(b)); len(f) > 1 {
			kb, _ := strconv.ParseInt(f[1], 10, 64)
			h.MemoryMB = kb / 1024
		}
	}
	if out, err := exec.Command("/usr/bin/ldd", "--version").Output(); err == nil {
		h.Libc, _, _ = strings.Cut(string(out), "\n")
	}
	return h
}

// CheckInstall 은 남이 우리 폴더에 끼어들 수 있는지 본다.
func (l Linux) CheckInstall(stateDir string) (out []platform.Problem) {
	for _, d := range []string{stateDir, l.Secrets} {
		st, err := os.Lstat(d)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || !st.IsDir() {
			out = append(out, platform.Problem{Code: "folder", Text: d + " 이(가) 폴더가 아닙니다"})
			continue
		}
		if s, ok := st.Sys().(*syscall.Stat_t); ok && int(s.Uid) != os.Geteuid() {
			out = append(out, platform.Problem{Code: "owner", Text: d + " 의 주인이 다른 사용자입니다"})
		}
		if st.Mode().Perm()&0o077 != 0 {
			out = append(out, platform.Problem{Code: "mode", Text: d + " 을(를) 다른 사용자가 볼 수 있습니다. chmod 700을 하세요"})
		}
	}
	return
}

var secretName = regexp.MustCompile(`^[a-z][a-z0-9_.-]{1,80}$`)

func (l Linux) secret(name string) (string, error) {
	if !secretName.MatchString(name) || strings.Contains(name, "..") {
		return "", fmt.Errorf("비밀의 이름이 맞지 않습니다: %.40q", name)
	}
	return filepath.Join(l.Secrets, name), nil
}

func (l Linux) SaveSecret(name string, v []byte) error {
	p, err := l.secret(name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(l.Secrets, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(l.Secrets, ".new-") // 0600으로 만들어진다
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(v); err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), p)
}

func (l Linux) LoadSecret(name string) ([]byte, error) {
	p, err := l.secret(name)
	if err != nil {
		return nil, err
	}
	st, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("비밀 파일을 다른 사용자가 볼 수 있습니다: %s", name)
	}
	return os.ReadFile(p)
}

func (l Linux) DeleteSecret(name string) error {
	p, err := l.secret(name)
	if err != nil {
		return err
	}
	if err := os.Remove(p); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// Freeze 는 리눅스에서는 원래 경로를 그대로 준다. 한 순간의 모습이 아니므로 백업 뒤에 바뀐 파일을 다시 본다.
func (Linux) Freeze(_ context.Context, path string) (platform.Frozen, error) {
	return platform.Frozen{Path: path, Release: func() error { return nil }}, nil
}

// LiveDBPaths 는 켜져 있는 DB가 쓰는 데이터 폴더를 /proc에서 찾는다. 볼 수 없는 프로그램은 폴더의 모양으로 거른다(internal/backup).
func (Linux) LiveDBPaths(context.Context) (out []platform.DBPath) {
	ps, _ := filepath.Glob("/proc/[0-9]*/comm")
	for _, p := range ps {
		b, _ := os.ReadFile(p)
		kind := map[string]string{"postgres": "postgres", "mysqld": "mysql", "mariadbd": "mariadb"}[strings.TrimSpace(string(b))]
		if kind == "" {
			continue
		}
		if cwd, err := os.Readlink(filepath.Join(filepath.Dir(p), "cwd")); err == nil && cwd != "/" { // 둘 다 데이터 폴더에서 돈다
			out = append(out, platform.DBPath{Kind: kind, Path: cwd})
		}
	}
	return
}

// sock 은 소켓의 자리를 짧게 부른다. 유닉스 소켓의 경로는 107바이트를 넘을 수 없는데, 한글 폴더 이름은 금방 넘는다.
func sock(stateDir string) (short string, done func(), err error) {
	d, err := os.Open(stateDir)
	if err != nil {
		return "", nil, err
	}
	return fmt.Sprintf("/proc/self/fd/%d/agent.sock", d.Fd()), func() { _ = d.Close() }, nil
}

type locked struct {
	net.Listener
	lock *os.File
}

func (l locked) Close() error {
	err := l.Listener.Close()
	_ = l.lock.Close() // 잠금도 함께 풀린다
	return err
}

// ListenLocal 은 이 상태 폴더를 쓰는 것이 우리 하나뿐임을 잠금으로 확인하고 소켓을 연다. 프로그램이 죽으면 잠금은 저절로 풀린다.
func (Linux) ListenLocal(stateDir string) (net.Listener, error) {
	f, err := os.OpenFile(filepath.Join(stateDir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, errors.New("노아가 이미 켜져 있습니다")
	}
	p, done, err := sock(stateDir)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	defer done()
	_ = os.Remove(p)
	old := syscall.Umask(0o177)
	l, err := net.Listen("unix", p)
	syscall.Umask(old)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	l.(*net.UnixListener).SetUnlinkOnClose(false) // 짧은 이름은 곧 사라진다. 남은 소켓 파일은 다음에 켤 때 지운다
	return locked{l, f}, nil
}

func (Linux) DialLocal(ctx context.Context, stateDir string) (net.Conn, error) {
	p, done, err := sock(stateDir)
	if err != nil {
		return nil, err
	}
	defer done()
	return (&net.Dialer{}).DialContext(ctx, "unix", p)
}

func (Linux) FreeBytes(path string) (int64, error) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(path, &s); err != nil {
		return 0, err
	}
	return int64(s.Bavail) * s.Bsize, nil
}

func (Linux) DiskBytes(path string) (int64, error) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(path, &s); err != nil {
		return 0, err
	}
	return int64(s.Blocks) * s.Bsize, nil
}

func (Linux) Forget(ctx context.Context, dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = unix.Syncfs(int(d.Fd())) // 아직 디스크에 안 간 것은 내보낼 수 없다
		_ = d.Close()
	}
	_ = filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil || !e.Type().IsRegular() {
			return nil
		}
		// 그사이 파이프나 링크로 바뀌었어도 멈추거나 따라가지 않는다
		if f, err := os.OpenFile(p, os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0); err == nil {
			_ = unix.Fadvise(int(f.Fd()), 0, 0, unix.FADV_DONTNEED)
			_ = f.Close()
		}
		return nil
	})
}

func (Linux) SameDisk(a, b string) string {
	x, err1 := os.Stat(a)
	y, err2 := os.Stat(b)
	if err1 != nil || err2 != nil {
		return "unknown"
	}
	if x.Sys().(*syscall.Stat_t).Dev == y.Sys().(*syscall.Stat_t).Dev {
		return "yes"
	}
	return "no" // 장치가 달라도 같은 디스크의 다른 칸일 수 있다. 화면에서 단정하지 않는다
}
