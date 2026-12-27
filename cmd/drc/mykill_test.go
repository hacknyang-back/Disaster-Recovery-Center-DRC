//go:build linux

package main

import (
	"math/rand/v2"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/mytest"
)

// agent 는 사람이 켜 둔 일꾼이다.
func (k kit) agent() *exec.Cmd {
	k.t.Helper()
	x := exec.Command(filepath.Join(k.bin, "drc"), "agent")
	x.Env = []string{"HOME=" + k.home, "PATH=/usr/bin:/bin"}
	if err := x.Start(); err != nil {
		k.t.Fatal(err)
	}
	k.t.Cleanup(func() { _ = x.Process.Kill(); _ = x.Wait() })
	time.Sleep(time.Second)
	time.Sleep(time.Second)
	return x
}

// 진짜 실행 파일로 더하고, 뜨는 도중의 아무 때나 일꾼을 강제로 끝낸다. 운영의 쓰기가 막힌 채 남거나 비밀번호가 남으면 안 되고, 다시 켜면 이어져야 한다.
func TestMyAgentKilled(t *testing.T) {
	mytest.Each(t, func(t *testing.T, kind string) {
		s := mytest.New(t, kind)
		s.SQL("create database shop")
		s.In("shop", "create table t(id int auto_increment primary key, v varchar(100)) engine=InnoDB", "insert into t(v) values('하나'),('둘')")
		k := build(t)
		if out, err := k.try("", "exercise"); err != nil || !strings.Contains(out, "일꾼을 먼저 켜세요") {
			t.Errorf("일꾼이 꺼져 있는데 말하지 않는다: %v %s", err, out)
		}
		if out, err := k.try("", "exercise", "start"); err == nil || !strings.Contains(out, "일꾼을 먼저 켜세요") {
			t.Errorf("일꾼 없이 훈련을 시작한다: %v %s", err, out)
		}
		x := k.agent()
		k.run("keep", filepath.Join(t.TempDir(), "외장"))
		out, err := k.try("backup-pw\n", "add-db", s.Dir, "3306", "drc_backup", "--kind", kind, "--bin", s.Bin, "--xtrabackup", s.Tool)
		if err != nil {
			t.Fatalf("%v %s", err, out)
		}
		k.run("backup")
		for i := range 4 {
			done := make(chan struct{})
			go func() { _, _ = k.try("", "backup"); close(done) }()
			time.Sleep(time.Duration(300+rand.IntN(4000)) * time.Millisecond)
			_ = x.Process.Kill()
			_ = x.Wait()
			<-done
			time.Sleep(500 * time.Millisecond)
			if o, _ := exec.Command("pgrep", "-af", "bin/(mariadb-backup|xtrabackup|mariadb-binlog|mysqlbinlog) .*"+s.Dir).Output(); len(o) > 0 {
				t.Errorf("%d번째: 일꾼이 죽었는데 도구가 남아 돈다: %s", i, o)
			}
			t0 := time.Now()
			s.In("shop", "insert into t(v) values('끝난 뒤 "+strconv.Itoa(i)+"')", "flush tables")
			if d := time.Since(t0); d > 3*time.Second {
				t.Errorf("일꾼이 죽은 뒤 쓰기가 %v 막혔다", d)
			}
			x = k.agent()
			if o, _ := exec.Command("grep", "-rl", "--include=login.cnf", "backup-pw", k.home).Output(); len(o) > 0 {
				t.Errorf("비밀번호가 든 파일이 남았다: %s", o)
			}
		}
		k.run("backup")
		k.run("drill")
		if out := k.run("status"); !strings.Contains(out, "되살려 봤음") {
			t.Errorf("다시 켠 뒤 초록이 되지 않는다: %s", out)
		}
	})
}
