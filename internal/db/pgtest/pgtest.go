// Package pgtest 는 시험에서만 쓰는 PostgreSQL을 하나 만들어 켠다. DRC_TEST_PG에 프로그램 폴더를 적어야 한다.
package pgtest

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgsrc"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgsum"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
)

type Server struct {
	T    testing.TB
	Bin  string
	Dir  string // 소켓과 데이터가 있는 폴더
	Port int
}

func Bin(t testing.TB) string {
	b := os.Getenv("DRC_TEST_PG")
	if b == "" {
		t.Skip("NOT RUN: DRC_TEST_PG에 PostgreSQL 프로그램 폴더를 적어야 한다")
	}
	return b
}

// New 는 새 DB를 만들어 켜고, 백업 계정까지 만든다. 시험이 끝나면 끈다.
func New(t testing.TB, conf string) *Server {
	t.Helper()
	d, err := os.MkdirTemp("", "pgt-")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{t, Bin(t), d, 5432}
	t.Cleanup(func() { s.Stop(); _ = os.RemoveAll(d) })
	s.run("initdb", "-D", s.Data(), "-U", "대장", "-A", "scram-sha-256", "--pwfile", s.file("pw", "root-pw"), "--locale=C.UTF-8", "-E", "UTF8", "--no-sync")
	s.file("data/postgresql.auto.conf", "listen_addresses=''\nunix_socket_directories='"+d+"'\nmax_slot_wal_keep_size='4GB'\nlog_statement=none\n"+conf)
	s.Start()
	s.SQL("postgres", pgsrc.Account("backup-pw", 0))
	return s
}

func (s *Server) Data() string { return filepath.Join(s.Dir, "data") }

func (s *Server) file(name, text string) string {
	p := filepath.Join(s.Dir, name)
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		s.T.Fatal(err)
	}
	return p
}

func (s *Server) run(name string, args ...string) {
	s.T.Helper()
	x := exec.Command(filepath.Join(s.Bin, name), args...)
	x.Env = []string{"LC_ALL=C.UTF-8", "PATH=/usr/bin:/bin"}
	if b, err := x.CombinedOutput(); err != nil {
		s.T.Fatalf("%s: %v\n%s", name, err, b)
	}
}

func (s *Server) Start() {
	s.run("pg_ctl", "-D", s.Data(), "-l", filepath.Join(s.Dir, "log"), "-w", "start")
}

func (s *Server) Stop() {
	x := exec.Command(filepath.Join(s.Bin, "pg_ctl"), "-D", s.Data(), "-m", "immediate", "-w", "stop")
	_ = x.Run()
}

func (s *Server) Admin(db string) *pgsum.Conn {
	s.T.Helper()
	c, err := pgsum.Dial(context.Background(), pgsum.Addr{Host: s.Dir, Port: s.Port, User: "대장", Password: "root-pw", DB: db})
	if err != nil {
		s.T.Fatal(err)
	}
	if err := c.Exec(context.Background(), `set search_path=public`); err != nil {
		s.T.Fatal(err)
	}
	return c
}

func (s *Server) SQL(db, sql string) {
	s.T.Helper()
	c := s.Admin(db)
	defer c.Close()
	for _, q := range strings.Split(sql, ";;") {
		if err := c.Exec(context.Background(), q); err != nil {
			s.T.Fatalf("%v\n%s", err, q)
		}
	}
}

func (s *Server) One(db, sql string) string {
	s.T.Helper()
	c := s.Admin(db)
	defer c.Close()
	v, err := c.One(context.Background(), sql)
	if err != nil {
		s.T.Fatalf("%v\n%s", err, sql)
	}
	return v
}

func (s *Server) Source() pgsrc.Source {
	return pgsrc.Source{Addr: pgsum.Addr{Host: s.Dir, Port: s.Port, User: "drc_backup", Password: "backup-pw"}, BinDir: s.Bin, Slot: "drc_test"}
}

// Receiving 은 변경 기록을 받기 시작한다. 돌아온 함수는 멈춘다.
func (s *Server) Receiving(dir string) (stop func()) {
	s.T.Helper()
	src := s.Source()
	if _, err := src.MakeSlot(context.Background()); err != nil {
		s.T.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			if err := src.Receive(ctx, dir); ctx.Err() == nil {
				fmt.Println("받기가 끊겼다:", err)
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

// Copy 는 폴더를 링크까지 그대로 옮긴다.
func Copy(t testing.TB, from, to string) {
	t.Helper()
	if b, err := exec.Command("cp", "-a", from, to).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, b)
	}
}
