//go:build linux

package db

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/dbsrc"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/myroom"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/mytest"
)

// 점검이 찾아낸 것들이다. 고친 것을 되돌리면 떨어진다.

// 오래 걸린 DELETE가 도는 가운데의 시각으로 되돌리면, 그때 보이던 줄이 모두 있어야 한다. MariaDB의 기록에는 시작한 때만 있다.
func TestMyLongDelete(t *testing.T) {
	mytest.Each(t, func(t *testing.T, kind string) {
		s := mytest.New(t, kind)
		s.SQL("create database a", "create table a.t(i int primary key) engine=InnoDB", "insert into a.t values(1),(2),(3)")
		w := myBase(t, s)
		time.Sleep(1500 * time.Millisecond)
		s.SQL("delete from a.t where sleep(2)=0")
		time.Sleep(1500 * time.Millisecond)
		h, err := s.Source().Stamp(ctx, w.logs, "end", 20*time.Second)
		must(t, err)
		r := w.roomOf(t, h)
		T := time.Now().Add(-4500 * time.Millisecond)
		see := func(name string, at time.Time, want string) {
			r := ready(t, r)
			stop, mixed, unsure, err := r.When(at)
			must(t, err)
			must(t, r.Replay(ctx, stop))
			k, err := r.Dial(ctx)
			must(t, err)
			defer k.Close()
			n, err := k.One(ctx, "select count(*) from a.t")
			must(t, err)
			if n != want || mixed+unsure != 0 {
				t.Errorf("%s: %s줄, %s줄이어야 한다(뒤섞임 %d, 모름 %d)", name, n, want, mixed, unsure)
			}
		}
		see("도는 가운데", T, "3")
		r = w.roomOf(t, h)
		see("끝난 뒤", time.Now(), "0")
		if kind == "mariadb" { // 노아가 보고 있지 않았으면 모른다고 한다
			r = w.roomOf(t, h)
			must(t, os.Remove(filepath.Join(r.Logs, "noah.seen")))
			must(t, r.Prepare(ctx))
			if _, _, unsure, err := r.When(T); err != nil || unsure == 0 {
				t.Errorf("언제 끝났는지 모르는 것을 말하지 않는다: %d %v", unsure, err)
			}
		}
	})
}

// 받는 동안 관리자가 기록을 새로 시작하면 이름도 크기도 비슷한 다른 조각이 생긴다. 옛것을 새것인 줄 알고 담으면 안 된다.
func TestMyResetWhileReceiving(t *testing.T) {
	mytest.Each(t, func(t *testing.T, kind string) {
		s := mytest.New(t, kind)
		s.SQL("create database a", "create table a.t(v char(8)) engine=InnoDB")
		if kind == "mysql" {
			s.SQL("reset binary logs and gtids")
		} else {
			s.SQL("reset master")
		}
		dir := filepath.Join(t.TempDir(), "logs")
		must(t, os.Mkdir(dir, 0o700))
		defer s.Receiving(dir)()
		add := func(v string, n int) {
			for range n {
				s.SQL("insert into a.t values('" + v + "')")
			}
		}
		add("AAAAAAAA", 5)
		_, err := s.Source().Stamp(ctx, dir, "one", 20*time.Second)
		must(t, err)
		add("AAAAAAAA", 10)
		time.Sleep(time.Second)
		if kind == "mysql" {
			s.SQL("reset binary logs and gtids")
		} else {
			s.SQL("reset master")
		}
		add("BBBBBBBB", 10)
		if h, err := s.Source().Stamp(ctx, dir, "two", 5*time.Second); !errors.Is(err, dbsrc.ErrLogBroken) {
			t.Errorf("새로 시작한 것을 모른다: %+v %v", h, err)
		}
	})
}

// 복제본이면 더할 수 없다. 권한이 없어 모르는 것도 괜찮다고 하지 않는다.
func TestMyReplica(t *testing.T) {
	mytest.Each(t, func(t *testing.T, kind string) {
		s := mytest.New(t, kind)
		stops := func() (out []string) {
			_, l, err := s.Source().Check(ctx)
			must(t, err)
			for _, f := range l {
				if f.Stop {
					out = append(out, f.Code)
				}
			}
			return
		}
		if l := stops(); len(l) > 0 {
			t.Fatalf("멀쩡한 서버를 막는다: %v", l)
		}
		if kind == "mariadb" {
			s.SQL("change master 'other' to master_host='127.0.0.1', master_user='x', master_port=1")
		} else {
			s.SQL("change replication source to source_host='127.0.0.1', source_user='x', source_port=1")
		}
		if l := stops(); strings.Join(l, ",") != "standby" {
			t.Errorf("복제본인 것을 모른다: %v", l)
		}
		if kind == "mariadb" {
			s.SQL("revoke slave monitor on *.* from drc_backup@localhost")
			if l := stops(); strings.Join(l, ",") != "no_rights" {
				t.Errorf("볼 권한이 없는 것을 말하지 않는다: %v", l)
			}
		}
	})
}

// 표를 세는 동안 다른 관리 작업이 기다리면 손을 뗀다. 그 뒤에 업무의 읽기가 줄을 서기 때문이다. 잠그지 못하면 몇 번만 해 보고 그만둔다.
func TestMyMarkGivesWay(t *testing.T) {
	mytest.Each(t, func(t *testing.T, kind string) {
		s := mytest.New(t, kind)
		s.SQL("create database a", "create table a.t(i int auto_increment primary key, v char(200)) engine=InnoDB", "create table a.u(i int primary key) engine=InnoDB", "insert into a.t(v) values('x'),('y'),('z')")
		for range 18 {
			s.SQL("insert into a.t(v) select v from a.t limit 200000")
		}
		dir := filepath.Join(t.TempDir(), "logs")
		must(t, os.Mkdir(dir, 0o700))
		defer s.Receiving(dir)()
		run := func(before string, q ...string) (worst time.Duration, try core.MarkTry) {
			c := s.Admin("a")
			defer c.Close()
			if before != "" {
				must(t, c.Exec(ctx, before))
			}
			x, stop := context.WithCancel(ctx)
			done := make(chan struct{})
			go func() {
				defer close(done)
				u := s.Admin("a")
				defer u.Close()
				for x.Err() == nil {
					t0 := time.Now()
					for _, one := range q {
						_ = u.Exec(ctx, one)
					}
					worst = max(worst, time.Since(t0))
					time.Sleep(20 * time.Millisecond)
				}
			}()
			_, _, try, err := s.Source().Mark(ctx, dir, nil, 15*time.Second, nil)
			stop()
			<-done
			must(t, err)
			return worst, try
		}
		_, free := run("", "select 1")
		if free.Got != 1 {
			t.Fatalf("아무 일이 없는데 얻지 못했다: %+v", free)
		}
		for i := range 2 { // 업무의 짧은 읽기가, 우리와 남의 FLUSH 사이에 끼어 얼마나 기다리나
			f := []string{"flush tables", "flush tables with read lock"}[i]
			x, stop := context.WithCancel(ctx)
			done := make(chan struct{})
			go func() {
				defer close(done)
				c := s.Admin("a")
				defer c.Close()
				for x.Err() == nil {
					time.Sleep(700 * time.Millisecond)
					_ = c.Exec(ctx, f)
					_ = c.Exec(ctx, "unlock tables")
				}
			}()
			worst, _ := run("", "select v from a.t where i=1")
			stop()
			<-done
			t.Logf("%s와 겹친 동안 읽기 한 건의 가장 긴 시간 %v", f, worst)
			if worst > 1200*time.Millisecond { // 고치기 전에는 1.4초와 1.9초였다
				t.Errorf("%s: 읽기가 %v 멈췄다", f, worst)
			}
		}
		worst, try := run("lock tables t write", "insert ignore into u values(1)")
		t.Logf("누가 표를 잠가 둔 동안: %+v, 쓰기 한 건의 가장 긴 시간 %v", try, worst)
		if kind == "mysql" && (try.Tried > 3 || worst > 700*time.Millisecond) {
			t.Errorf("되풀이해서 쓰기를 멈춘다: %d번, %v", try.Tried, worst)
		}
	})
}

// 저장소에서 온 글자가 켜는 설정에 섞여 들지 않는다.
func TestMyConfFromAStranger(t *testing.T) {
	bad := "mysql\n[mysqld]\nplugin_dir=/proc/self/cwd\nplugin-load-add=evil.so\n#"
	if c, err := myroom.Conf(core.DBServer{Kind: bad, Major: 804}, "/usr/sbin/mysqld", "/x/data"); err == nil {
		t.Errorf("그대로 적었다: %q", c)
	}
	for _, v := range []string{"a\nplugin_dir=/x", "a\"", "ibdata1:12M;/etc/x:1M"} {
		if c, err := myroom.Conf(core.DBServer{Kind: "mysql", Major: 804, Settings: map[string]string{"innodb_data_file_path": v}}, "/usr/sbin/mysqld", "/x/data"); err == nil {
			t.Errorf("그대로 적었다: %q", c)
		}
	}
	if core.KnownDB(bad) || core.KnownDB("") || !core.KnownDB("mariadb") {
		t.Error("아는 DB가 아니다")
	}
}
