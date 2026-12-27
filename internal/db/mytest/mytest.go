//go:build linux

// Package mytest 는 시험에서만 쓰는 MariaDB나 MySQL을 하나 만들어 켠다. DRC_TEST_MARIADB, DRC_TEST_MYSQL, DRC_TEST_XTRABACKUP에 프로그램 폴더를 적어야 한다.
package mytest

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/mysrc"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/mysum"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
)

type Server struct {
	T    testing.TB
	Kind string
	Bin  string
	Tool string
	Dir  string
	args []string
	x    *exec.Cmd
	done chan struct{}
}

// Each 는 같은 시험을 MariaDB와 MySQL에서 한 번씩 한다.
func Each(t *testing.T, fn func(t *testing.T, kind string)) {
	for _, k := range []string{"mariadb", "mysql"} {
		t.Run(k, func(t *testing.T) { fn(t, k) })
	}
}

// New 는 새 DB를 만들어 켜고, 백업 계정까지 만든다. 시험이 끝나면 끈다.
func New(t testing.TB, kind string, args ...string) *Server {
	t.Helper()
	s := &Server{T: t, Kind: kind, Bin: os.Getenv("DRC_TEST_" + strings.ToUpper(kind)), args: args}
	if s.Bin == "" {
		t.Skip("NOT RUN: DRC_TEST_" + strings.ToUpper(kind) + "에 프로그램 폴더를 적어야 한다")
	}
	if kind == "mysql" {
		if s.Tool = os.Getenv("DRC_TEST_XTRABACKUP"); s.Tool == "" {
			t.Skip("NOT RUN: DRC_TEST_XTRABACKUP에 XtraBackup의 프로그램 폴더를 적어야 한다")
		}
	}
	var err error
	if s.Dir, err = os.MkdirTemp("", "myt-"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Kill(); _ = os.RemoveAll(s.Dir) })
	base := filepath.Dir(s.Bin)
	var x *exec.Cmd
	if kind == "mariadb" {
		x = exec.Command(filepath.Join(base, "scripts/mariadb-install-db"), "--no-defaults", "--basedir="+base, "--datadir="+s.Data(), "--auth-root-authentication-method=normal", "--skip-test-db")
	} else {
		x = exec.Command(filepath.Join(s.Bin, "mysqld"), "--no-defaults", "--initialize-insecure", "--basedir="+base, "--datadir="+s.Data())
	}
	if b, err := x.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	s.Start()
	for _, q := range strings.Split(mysrc.Account(kind, "backup-pw"), ";\n") {
		s.SQL(strings.TrimSuffix(q, ";"))
	}
	return s
}

func (s *Server) Data() string { return filepath.Join(s.Dir, "data") }
func (s *Server) Sock() string { return filepath.Join(s.Dir, "mysqld.sock") }

func (s *Server) Start(more ...string) {
	s.T.Helper()
	args := []string{"--no-defaults", "--basedir=" + filepath.Dir(s.Bin), "--datadir=" + s.Data(), "--socket=" + s.Sock(), "--skip-networking", "--innodb-buffer-pool-size=128M", "--tmpdir=" + s.Dir, // /tmp를 함께 쓰면 나란히 켜는 서버가 서로의 임시 표를 지운다

		"--log-bin=binlog", "--binlog-format=ROW", "--server-id=1", "--sync-binlog=1", "--log-error=" + filepath.Join(s.Dir, "err")}
	name := "mariadbd"
	if s.Kind == "mysql" {
		name, args = "mysqld", append(args, "--mysqlx=OFF", "--innodb-redo-log-capacity=64M")
	}
	s.x = exec.Command(filepath.Join(s.Bin, name), append(append(args, s.args...), more...)...)
	s.x.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := s.x.Start(); err != nil {
		s.T.Fatal(err)
	}
	s.done = make(chan struct{})
	go func(x *exec.Cmd, done chan struct{}) { _ = x.Wait(); close(done) }(s.x, s.done)
	for end := time.Now().Add(time.Minute); ; {
		c, err := mysum.Dial(context.Background(), mysum.Addr{Host: s.Sock(), User: "root"})
		if err == nil {
			c.Close()
			return
		}
		select {
		case <-s.done:
			end = time.Time{}
		case <-time.After(100 * time.Millisecond):
		}
		if time.Now().After(end) {
			b, _ := os.ReadFile(filepath.Join(s.Dir, "err"))
			s.T.Fatalf("서버가 켜지지 않는다: %v\n%s", err, b[max(0, len(b)-3000):])
		}
	}
}

func (s *Server) end(sig syscall.Signal) {
	if s.x != nil {
		_ = s.x.Process.Signal(sig)
		<-s.done
		s.x = nil
	}
}

// Kill 은 갑자기 끈다. Stop은 곱게 끈다.
func (s *Server) Kill() { s.end(syscall.SIGKILL) }
func (s *Server) Stop() { s.end(syscall.SIGTERM) }

func (s *Server) Admin(db string) *mysum.Conn {
	s.T.Helper()
	c, err := mysum.Dial(context.Background(), mysum.Addr{Host: s.Dir, User: "root"})
	if err != nil {
		s.T.Fatal(err)
	}
	if db != "" {
		if err := c.Exec(context.Background(), "use "+mysum.Quote(db)); err != nil {
			s.T.Fatal(err)
		}
	}
	return c
}

func (s *Server) SQL(q ...string) { s.T.Helper(); s.In("", q...) }

func (s *Server) In(db string, q ...string) {
	s.T.Helper()
	c := s.Admin(db)
	defer c.Close()
	for _, x := range q {
		if err := c.Exec(context.Background(), x); err != nil {
			s.T.Fatalf("%v\n%.500s", err, x)
		}
	}
}

func (s *Server) One(q string) string {
	s.T.Helper()
	c := s.Admin("")
	defer c.Close()
	v, err := c.One(context.Background(), q)
	if err != nil {
		s.T.Fatalf("%v\n%s", err, q)
	}
	return v
}

// Current 는 서버가 지금 쓰는 변경 기록의 이름이다.
func (s *Server) Current() string {
	s.T.Helper()
	c := s.Admin("")
	defer c.Close()
	q := "show binary log status"
	if c.Maria {
		q = "show master status"
	}
	r, err := c.Rows(context.Background(), q)
	if err != nil || len(r) != 1 {
		s.T.Fatal(r, err)
	}
	return r[0][0]
}

// Logs 는 서버가 가진 변경 기록 조각의 수다.
func (s *Server) Logs() int {
	s.T.Helper()
	c := s.Admin("")
	defer c.Close()
	r, err := c.Rows(context.Background(), "show binary logs")
	if err != nil {
		s.T.Fatal(err)
	}
	return len(r)
}

func (s *Server) Conn() core.DBConn {
	return core.DBConn{Host: s.Dir, Port: 3306, User: "drc_backup", BinDir: s.Bin, ToolDir: s.Tool}
}

func (s *Server) Source() mysrc.Source { return mysrc.Of(s.Kind, s.Conn(), "backup-pw", "i_test") }

// Receiving 은 변경 기록을 받기 시작한다. 돌아온 함수는 멈춘다.
func (s *Server) Receiving(dir string) (stop func()) {
	s.T.Helper()
	src := s.Source()
	if _, err := src.Open(context.Background(), dir, false); err != nil {
		s.T.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	seen := make(chan struct{})
	go func() { defer close(seen); src.Watch(ctx, dir) }()
	go func() {
		defer func() { <-seen; close(done) }()
		for ctx.Err() == nil {
			if err := src.Receive(ctx, dir); ctx.Err() == nil {
				s.T.Logf("받기가 끊겼다: %s", strconv.Quote(err.Error()))
				time.Sleep(time.Second)
			}
		}
	}()
	return func() { cancel(); <-done }
}

func Empty(t testing.TB, p string) engine.EmptyDir {
	t.Helper()
	d, err := engine.NewEmptyDir(p)
	if err != nil {
		t.Fatal(err)
	}
	return d
}
