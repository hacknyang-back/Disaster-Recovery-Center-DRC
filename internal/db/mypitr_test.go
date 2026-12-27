//go:build linux

package db

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/dbsrc"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/mylog"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/myroom"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/mytest"
)

// 정답은 노아가 아니라 이 시험이 적는다: 작업마다 부탁한 시각과 끝났다는 답을 들은 시각, 그때까지의 건수와 합계.
type done struct {
	before, after time.Time
	n, sum        int64
}

// 쉬지 않고 쓰는 DB에서 되돌릴 시점을 무작위로 골라, 시험이 적어 둔 정답과 견준다.
func TestMyRandomTimes(t *testing.T) {
	mytest.Each(t, func(t *testing.T, kind string) {
		picks := 8
		if os.Getenv("DRC_LONG") != "" {
			picks = 40
		}
		s := mytest.New(t, kind)
		s.SQL("create database shop")
		s.In("shop", "create table led(id int primary key, v bigint) engine=InnoDB", "create table tot(id int primary key, s bigint) engine=InnoDB", "insert into tot values(1,0)")
		myFill(s, "가게")
		w := myBase(t, s)
		stop := myBusy(s, []string{"가게"}, 3)
		c := s.Admin("shop")
		defer c.Close()
		var log []done
		sum := int64(0)
		for end := time.Now().Add(12 * time.Second); time.Now().Before(end); {
			v, n := rand.Int64N(1000)-300, int64(len(log)+1)
			d := done{before: time.Now(), n: n, sum: sum + v}
			for _, q := range []string{"begin", fmt.Sprintf("insert into led values(%d,%d)", n, v), fmt.Sprintf("update tot set s=s+%d", v), "commit"} {
				must(t, c.Exec(ctx, q))
			}
			d.after = time.Now()
			sum += v
			log = append(log, d)
			if n%200 == 0 {
				s.SQL("flush binary logs")
			}
			time.Sleep(time.Duration(rand.IntN(8)) * time.Millisecond)
		}
		s.SQL("drop table shop.led")
		stop()
		h, err := s.Source().Stamp(ctx, w.logs, "end", 20*time.Second)
		must(t, err)
		// 뒤로 갈 수는 없으므로 이른 시각부터 차례로 간다
		var at []time.Time
		first, last := log[0].after, log[len(log)-1].after
		for range picks {
			at = append(at, first.Add(time.Duration(rand.Int64N(int64(last.Sub(first))))))
		}
		at = append(at, last)
		for i := range at {
			for j := i; j > 0 && at[j].Before(at[j-1]); j-- {
				at[j], at[j-1] = at[j-1], at[j]
			}
		}
		r := ready(t, w.roomOf(t, h))
		for _, T := range at {
			stop, mixed, unsure, err := r.When(T)
			must(t, err)
			must(t, r.Replay(ctx, stop))
			k, err := r.Dial(ctx)
			must(t, err)
			row, err := k.Rows(ctx, `select (select count(*) from shop.led), (select coalesce(sum(v),0) from shop.led), (select s from shop.tot)`)
			k.Close()
			must(t, err)
			var n, sumv, tot int64
			fmt.Sscan(strings.Join(row[0], " "), &n, &sumv, &tot)
			if kind == "mariadb" { // 기록에 초까지만 적힌다. 부탁한 시각의 초가 시작될 때까지만 넣는다
				T = T.Truncate(time.Second)
			}
			lo, hi := int64(0), int64(0)
			for _, d := range log {
				if d.after.Before(T) {
					lo = d.n
				}
				if d.before.Before(T) {
					hi = d.n
				}
			}
			want := int64(0)
			if n > 0 {
				want = log[n-1].sum
			}
			if n < lo || n > hi || sumv != want || tot != want {
				t.Errorf("%s: %d건(합 %d, 다른 표의 합 %d). 정답은 %d~%d건, 합 %d", T.Format("05.000000"), n, sumv, tot, lo, hi, want)
			}
			t.Logf("%s → %s: %d건, 정답 %d~%d건, 합계 같음 %v, 뒤섞임 %d, 모름 %d", T.Format("15:04:05.000"), stop, n, lo, hi, sumv == want, mixed, unsure)
			if mixed+unsure > 0 { // 노아가 내내 보고 있었다. 모른다고 하면 멀쩡한 되돌리기가 늘 노랑이 된다
				t.Errorf("%s: 뒤섞임 %d, 모름 %d", T, mixed, unsure)
			}
		}
	})
}

// 되살린 DB에서 한 줄만 바꿔도 잡아낸다. 구조, 권한, 함수를 바꿔도 잡아낸다.
func TestMyOneChange(t *testing.T) {
	mytest.Each(t, func(t *testing.T, kind string) {
		s := mytest.New(t, kind)
		myFill(s, "가게")
		w := myBase(t, s)
		ms, none, try, err := s.Source().Mark(ctx, w.logs, nil, 30*time.Second, nil)
		must(t, err)
		if len(none) > 0 {
			t.Fatal(none, try.Why)
		}
		r := ready(t, w.room(t))
		must(t, r.Replay(ctx, pos(t, ms[0].LSN)))
		diff := func() core.DBCompare {
			d := core.DBCompare{SchemaEqual: true}
			_, err := r.Compare(ctx, ms[0], &d)
			must(t, err)
			return d
		}
		if d := diff(); d.Mismatch != 0 || d.Skipped != 0 || !d.SchemaEqual || d.ContentEqual != 9 {
			t.Fatalf("손대지 않았는데 다르다: %+v", d)
		}
		c, err := r.Dial(ctx)
		must(t, err)
		defer c.Close()
		must(t, c.Exec(ctx, "use `가게`"))
		for _, x := range []struct {
			name, do, undo string
			table          bool
		}{
			{"두 손님의 잔액을 맞바꿈(건수와 합계는 같음)", "update `손님` set `잔액`=`잔액`+if(id=5,1,-1) where id in (5,6)", "update `손님` set `잔액`=`잔액`-if(id=5,1,-1) where id in (5,6)", true},
			{"감춘 칸", "update `온갖 값` set hidden=8 where id=1", "update `온갖 값` set hidden=7 where id=1", true},
			{"실수의 끝자리", "update `온갖 값` set f=0.10000001 where id=1", "update `온갖 값` set f=0.1 where id=1", true},
			{"빈 글자와 없음", "update `온갖 값` set bin=null where id=2", "update `온갖 값` set bin='' where id=2", true},
			{"옛 글자표의 글자", "update `옛 글자` set v='한글 옛 글짜'", "update `옛 글자` set v='한글 옛 글자'", true},
			{"똑같은 줄 하나가 바뀜", "update `똑같은 줄` set a='B' where a='A' limit 1", "update `똑같은 줄` set a='A' where a='B' limit 1", true},
			{"큰 값의 한 글자", "update `큰 값` set b=insert(b,7000000,1,'x') where id=1", "update `큰 값` set b=repeat('큰',5000000) where id=1", true},
			{"함수의 내용", "drop function `두 배`", "create function `두 배`(x int) returns int deterministic return x*2", false},
			{"색인", "create index i on `손님`(`이름`)", "drop index i on `손님`", false},
			{"트리거", "drop trigger `주문 뒤`", "", false},
			{"권한", "create user z@localhost", "", false},
		} {
			before := diff()
			must(t, c.Exec(ctx, x.do))
			d := diff()
			if x.table && d.Mismatch != before.Mismatch+1 || !x.table && d.SchemaEqual && before.SchemaEqual {
				t.Errorf("%s: 잡지 못했다 %+v", x.name, d)
			}
			if x.undo == "" {
				continue
			}
			must(t, c.Exec(ctx, x.undo))
			if d := diff(); d.Mismatch != before.Mismatch {
				t.Errorf("%s: 되돌렸는데 다르다 %+v", x.name, d)
			}
		}
	})
}

// 변경 기록이 가운데에서 비거나 짧거나 바뀌었으면 그 앞에서 멈추고 닿지 못했다고 한다.
func TestMyBrokenLogs(t *testing.T) {
	mytest.Each(t, func(t *testing.T, kind string) {
		s := mytest.New(t, kind)
		myFill(s, "가게")
		w := myBase(t, s)
		for range 4 {
			s.In("가게", "insert into `주문`(`손님`,`금액`) select id, 1 from `손님`", "flush binary logs")
		}
		src := s.Source()
		h, err := src.Stamp(ctx, w.logs, "end", 20*time.Second)
		must(t, err)
		start, err := myroom.StartPos(filepath.Join(w.base, "data"))
		must(t, err)
		for name, harm := range map[string]func(dir string, l []string){
			"가운데 조각이 없음":    func(d string, l []string) { must(t, os.Remove(filepath.Join(d, l[len(l)-3]))) },
			"가운데 조각이 짧음":    func(d string, l []string) { cut(t, filepath.Join(d, l[len(l)-3]), -40) },
			"가운데 한 바이트가 다름": func(d string, l []string) { flip(t, filepath.Join(d, l[len(l)-3])) },
			"마지막 조각이 짧음":    func(d string, l []string) { cut(t, filepath.Join(d, l[len(l)-1]), -1) },
			"조각이 비어 있음":     func(d string, l []string) { must(t, os.Truncate(filepath.Join(d, l[len(l)-2]), 0)) },
		} {
			d := filepath.Join(t.TempDir(), "logs")
			_, err := src.Collect(w.logs, d, h)
			must(t, err)
			must(t, src.Linked(ctx, d, core.LogHead{}, "", h))
			c := filepath.Join(t.TempDir(), "copy")
			must(t, os.CopyFS(c, os.DirFS(d)))
			l, err := mylog.Files(c)
			must(t, err)
			harm(c, l)
			if err := src.Linked(ctx, c, core.LogHead{}, "", h); !errors.Is(err, dbsrc.ErrLogBroken) {
				t.Errorf("%s: 담을 때 놓쳤다: %v", name, err)
			}
			end := pos(t, h.End)
			if err := mylog.Scan(c, start, end, func(mylog.Tx) bool { return true }); err == nil {
				t.Errorf("%s: 되살릴 때 놓쳤다", name)
			}
		}
		// 사건의 경계에서 깨끗하게 잘리면 읽어서는 모른다. 서버가 아는 크기와 견줘야 드러난다
		w.halt()
		w.halt = func() {}
		l, err := mylog.Files(w.logs)
		must(t, err)
		n := l[len(l)-2]
		var last mylog.Tx
		st, err := os.Stat(filepath.Join(w.logs, n))
		must(t, err)
		must(t, mylog.Scan(w.logs, mylog.Pos{File: n}, mylog.Pos{File: n, Off: st.Size()}, func(x mylog.Tx) bool { last = x; return true }))
		must(t, os.Truncate(filepath.Join(w.logs, n), last.From.Off))
		if _, err := src.Stamp(ctx, w.logs, "again", time.Second); !errors.Is(err, dbsrc.ErrLogBroken) {
			t.Errorf("사건의 경계에서 잘린 것을 놓쳤다: %v", err)
		}
	})
}

func cut(t *testing.T, p string, by int64) {
	st, err := os.Stat(p)
	must(t, err)
	must(t, os.Truncate(p, st.Size()+by))
}

func flip(t *testing.T, p string) {
	b, err := os.ReadFile(p)
	must(t, err)
	b[len(b)/2] ^= 1
	must(t, os.WriteFile(p, b, 0o600))
}

// 받기가 끊겼다 붙어도 빠지거나 겹치는 것이 없다. 서버가 기록을 버렸거나, 새로 시작했거나, 옛 모습으로 돌아갔으면 끊긴 것이다.
func TestMyReceiving(t *testing.T) {
	mytest.Each(t, func(t *testing.T, kind string) {
		s := mytest.New(t, kind)
		s.SQL("create database a", "create table a.t(i int auto_increment primary key, v varchar(200)) engine=InnoDB")
		dir := filepath.Join(t.TempDir(), "logs")
		must(t, os.Mkdir(dir, 0o700))
		src := s.Source()
		write := func(n int) {
			for i := range n {
				s.SQL(fmt.Sprintf("insert into a.t(v) values(repeat('%d',100))", i%10))
			}
		}
		same := func(when string) {
			t.Helper()
			h, err := src.Stamp(ctx, dir, "x", 10*time.Second)
			if err != nil {
				t.Fatalf("%s: %v", when, err)
			}
			l, _ := mylog.Files(dir)
			must(t, src.Linked(ctx, dir, core.LogHead{}, "", h))
			for _, n := range l {
				a, _ := os.ReadFile(filepath.Join(dir, n))
				b, _ := os.ReadFile(filepath.Join(s.Data(), n))
				if len(a) > 21 && len(b) > 21 {
					a[21], b[21] = 0, 0
				}
				if string(a) != string(b) {
					t.Errorf("%s: %s가 서버의 것과 다르다(%d, %d)", when, n, len(a), len(b))
				}
			}
		}
		for i := range 4 { // 쓰는 도중에 끊고 다시 붙기를 되풀이한다
			halt := s.Receiving(dir)
			write(20)
			halt()
			write(20)
			if i%2 == 0 {
				s.SQL("flush binary logs")
			}
			write(5)
		}
		halt := s.Receiving(dir)
		same("다시 붙은 뒤")
		s.Kill() // 서버가 갑자기 꺼졌다가 다시 켜진다
		s.Start()
		write(5)
		same("서버가 갑자기 꺼졌다 켜진 뒤")
		halt()

		// 서버가 옛 모습으로 돌아간다(VM 되돌리기)
		s.Stop()
		old := filepath.Join(t.TempDir(), "old")
		must(t, os.CopyFS(old, os.DirFS(s.Data())))
		s.Start()
		halt = s.Receiving(dir)
		write(10)
		same("되돌리기 전")
		halt()
		s.Stop()
		must(t, os.RemoveAll(s.Data()))
		must(t, os.CopyFS(s.Data(), os.DirFS(old)))
		s.Start()
		write(30)
		if err := src.Receive(ctx, dir); !errors.Is(err, dbsrc.ErrLogBroken) {
			t.Errorf("서버가 옛 모습으로 돌아갔는데 이어 받았다: %v", err)
		}

		fresh := func() string {
			d := filepath.Join(t.TempDir(), "logs")
			must(t, os.Mkdir(d, 0o700))
			halt := s.Receiving(d)
			write(3)
			_, err := src.Stamp(ctx, d, "x", 10*time.Second)
			must(t, err)
			halt()
			return d
		}
		d := fresh()
		s.SQL("flush binary logs", "flush binary logs")
		for end := time.Now().Add(time.Minute); ; time.Sleep(200 * time.Millisecond) { // 방금 끊은 받기를 서버가 아직 붙어 있는 것으로 알면 그 기록은 지우지 않는다
			s.SQL("purge binary logs to '" + s.Current() + "'")
			if b, err := os.ReadFile(filepath.Join(s.Data(), "binlog.index")); err == nil && strings.Count(string(b), "binlog.") == 1 {
				break
			}
			if time.Now().After(end) {
				t.Fatal("서버가 기록을 지우지 않는다")
			}
		}
		if err := src.Receive(ctx, d); !errors.Is(err, dbsrc.ErrLogBroken) {
			t.Errorf("서버가 기록을 버렸는데 끊겼다고 하지 않는다: %v", err)
		}
		d = fresh()
		if kind == "mysql" {
			s.SQL("reset binary logs and gtids")
		} else {
			s.SQL("reset master")
		}
		write(40)
		c, cancel := context.WithTimeout(ctx, time.Minute) // 못 알아채면 끝없이 받는다. 멈추지 말고 떨어진다
		defer cancel()
		if err := src.Receive(c, d); !errors.Is(err, dbsrc.ErrLogBroken) {
			t.Errorf("서버가 기록을 새로 시작했는데 이어 받았다: %v", err)
		}
	})
}

// 전체를 뜬 뒤에 만든 계정과 권한, 임시 표로 채운 자료, 번호표(SEQUENCE), 지난 모습까지 담는 표도 그대로 되살아난다.
func TestMyOddThings(t *testing.T) {
	mytest.Each(t, func(t *testing.T, kind string) {
		s := mytest.New(t, kind)
		myFill(s, "가게")
		if kind == "mariadb" {
			s.In("가게", "create sequence num start with 100", "create table hist(id int primary key, v int) engine=InnoDB with system versioning", "insert into hist values(1,1)")
		}
		w := myBase(t, s)
		s.In("가게", "create user `점원`@localhost identified by 'Aa1!staff'", "grant select, insert on `가게`.* to `점원`@localhost", "alter user `점원`@localhost account lock",
			"create temporary table tmp(a int, b varchar(20)) engine=InnoDB", "insert into tmp values(1,'임시'),(2,'임시')", "create table from_tmp engine=InnoDB as select * from tmp", "insert into from_tmp select a+10, b from tmp",
			"set @x := 42", "insert into from_tmp values(@x, concat('변수 ', @x))", "set time_zone='+05:00'", "create table at(t timestamp(6), d datetime(6)) engine=InnoDB", "insert into at values(now(6), now(6))",
			"start transaction", "insert into from_tmp values(99,'되돌림')", "savepoint a", "insert into from_tmp values(98,'되돌림')", "rollback to a", "insert into from_tmp values(97,'남음')", "commit",
			"start transaction", "insert into from_tmp values(96,'버림')", "rollback")
		if kind == "mariadb" {
			s.In("가게", "select nextval(num)", "update hist set v=v+1", "update hist set v=v+1", "delete from hist", "insert into hist values(2,5)")
		} else {
			s.In("가게", "xa start 'x1'", "insert into from_tmp values(95,'두 단계')", "xa end 'x1'", "xa prepare 'x1'", "xa commit 'x1'")
		}
		ms, none, try, err := s.Source().Mark(ctx, w.logs, nil, 30*time.Second, nil)
		must(t, err)
		if len(none) > 0 {
			t.Fatal(none, try.Why)
		}
		r := ready(t, w.room(t))
		must(t, r.Replay(ctx, pos(t, ms[0].LSN)))
		d := core.DBCompare{SchemaEqual: true}
		_, err = r.Compare(ctx, ms[0], &d)
		must(t, err)
		t.Logf("%+v", d)
		if d.Mismatch != 0 || !d.SchemaEqual || d.ContentEqual == 0 {
			t.Errorf("되살린 것이 다르다: %+v", d)
		}
	})
}
