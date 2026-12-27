//go:build linux

package app

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/mysum"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/mytest"
)

func has(ps []core.Problem, code string) bool {
	return slices.ContainsFunc(ps, func(p core.Problem) bool { return p.Code == code })
}

// notGreen 은 되살려 봐도 초록이 아니어야 하는 때다. 까닭도 말해야 한다.
func (w *myWorld) notGreen(name string) core.Drill {
	w.t.Helper()
	d := w.drill()
	if c := w.cell(); d.Result == core.ResOK || c.State == core.Proven || len(c.Reasons) == 0 {
		w.t.Errorf("%s: 초록이면 안 된다. 훈련 %s %+v, 칸 %s", name, d.Result, d.DB, c.State)
	} else {
		w.t.Logf("%s: %s · %s · %s", name, d.Result, c.State, c.Reasons[0].Text)
	}
	return d
}

func (w *myWorld) green(name string) {
	w.t.Helper()
	d := w.drill()
	if c := w.cell(); d.Result != core.ResOK || c.State != core.Proven {
		w.t.Errorf("%s: 초록이어야 한다. 훈련 %s %+v %+v, 칸 %s %+v", name, d.Result, d.DB, d.Problems, c.State, c.Reasons)
	}
}

// 명령으로 적힌 기록과 InnoDB가 아닌 표는, 되살아나도 같다고 할 수 없다.
func TestMyDoubtfulIsNotGreen(t *testing.T) {
	mytest.Each(t, func(t *testing.T, kind string) {
		w := newMy(t, kind)
		w.backup()
		w.green("처음")
		c := w.my.Admin("shop") // 업무 프로그램 하나가 제 연결에서만 형식을 바꿔 쓴다. 서버의 설정만 봐서는 모른다
		for _, q := range []string{"set session binlog_format='STATEMENT'", "insert into `주문`(`손님`,`금액`,`메모`) values(1,1,uuid())"} {
			must(t, c.Exec(ctx, q))
		}
		c.Close()
		w.log()
		if d := w.notGreen("연결 하나가 명령으로 적음"); !has(d.Problems, core.ProbStatement) {
			t.Errorf("까닭이 다르다: %+v", d.Problems)
		}
		w.backup()
		w.green("새로 떠서 의심이 없어짐")
		if kind == "mariadb" { // 줄로 적는 서버도 구조를 바꾸는 명령은 글로 적는다. 채운 값이 원본과 다르다. MySQL은 이 명령을 받지 않는다
			w.my.In("shop", "alter table `주문` add column `번호표` varchar(40) default (uuid())")
			w.log()
			if d := w.notGreen("구조를 바꾸며 돌릴 때마다 다른 값을 채움"); !has(d.Problems, core.ProbStatement) {
				t.Errorf("까닭이 다르다: %+v", d.Problems)
			}
		}
		w.my.SQL("set global binlog_format='MIXED'")
		w.backup()
		w.my.In("shop", "update `손님` set `잔액`=`잔액`+1 where id=1")
		w.log()
		if d := w.notGreen("섞어 적음(MIXED)"); !has(d.Problems, core.ProbStatement) {
			t.Errorf("까닭이 다르다: %+v", d.Problems)
		}
		w.my.SQL("set global binlog_format='STATEMENT'")
		w.backup()
		if d := w.notGreen("서버가 명령으로 적음"); !has(d.Problems, core.ProbStatement) {
			t.Errorf("까닭이 다르다: %+v", d.Problems)
		}
		w.my.SQL("set global binlog_format='ROW'")
		w.now = time.Now()
		w.backup()
		w.green("다시 줄로 적음")
		w.my.In("shop", "create table `옛 표`(a int) engine=MyISAM", "insert into `옛 표` values(1),(2)")
		w.backup()
		if d := w.notGreen("InnoDB가 아닌 표"); d.DB == nil || d.DB.Skipped == 0 {
			t.Errorf("세지 못한 표가 없다고 한다: %+v", d.DB)
		}
	})
}

// 노아가 꺼진 사이에 서버가 기록을 버렸으면 빨강이다. 전체를 다시 뜨면 낫고, 끊기기 전의 시각으로도 여전히 돌아간다.
func TestMyLostLog(t *testing.T) {
	mytest.Each(t, func(t *testing.T, kind string) {
		w := newMy(t, kind)
		w.backup()
		w.my.In("shop", "insert into `주문`(`손님`,`금액`,`메모`) values(1,777,'끊기기 전')")
		want := w.my.One(mySum)
		time.Sleep(1100 * time.Millisecond)
		w.log()
		was := w.cell().Newest.AsOf.Truncate(time.Second)
		w.stop()
		w.my.In("shop", "insert into `주문`(`손님`,`금액`,`메모`) values(1,888,'아무도 받지 못함')", "flush binary logs", "flush binary logs")
		for end := time.Now().Add(2 * time.Minute); w.my.Logs() > 1; time.Sleep(time.Second) { // 서버는 받던 연결이 정말 끊긴 것을 알 때까지 조각을 지우지 않는다
			if w.my.SQL("purge binary logs to '" + w.my.Current() + "'"); time.Now().After(end) {
				t.Fatal("서버가 기록을 지우지 않는다")
			}
		}
		w.open()
		it, err := w.a.item(w.item)
		must(t, err)
		if r, err := w.a.SaveLog(ctx, it); err == nil || !has(r.Problems, core.ProbLogBroken) {
			t.Fatalf("끊긴 것을 모른다: %+v %v", r, err)
		}
		w.is(core.Fail, "")
		w.backup()
		w.green("다시 뜬 뒤")
		j := w.wait(w.a.RestoreAt(w.item, "", "", "", t.TempDir(), was))
		if r, _ := j.Result.(Restored); j.Error != "" || !r.OK || w.ask(r.Start, r.Path, mySum) != want {
			t.Errorf("끊기기 전으로 돌아가지 못한다: %s %s", j.Error, j.Detail)
		}
	})
}

// 도구와 서버의 판이 다르면 더할 수 없고, 이미 지키던 것은 백업이 실패한다. 조용히 뜨지 않는다.
func TestMyToolOfAnotherVersion(t *testing.T) {
	mytest.Each(t, func(t *testing.T, kind string) {
		w := newMy(t, kind)
		fake := filepath.Join(t.TempDir(), "bin")
		must(t, os.Mkdir(fake, 0o755))
		name, says := "mariadb-backup", "mariadb-backup based on MariaDB server 10.6.22-MariaDB Linux (x86_64)"
		if kind == "mysql" {
			name, says = "xtrabackup", "xtrabackup version 8.0.35-31 based on MySQL server 8.0.35 Linux (x86_64)"
		}
		must(t, os.WriteFile(filepath.Join(fake, name), []byte("#!/bin/sh\necho '"+says+"' >&2\n"), 0o755))
		d := w.my.Conn()
		d.ToolDir = fake
		c, err := w.a.CheckDB(ctx, kind, d, "backup-pw")
		if err != nil || c.OK {
			t.Errorf("판이 다른 도구로 뜰 수 있다고 한다: %+v %v", c, err)
		}
		must(t, w.a.change(func(q *core.Target) error { q.Items[0].DB.ToolDir = fake; return nil }))
		if j := w.wait(w.a.Backup(w.item)); j.Error == "" {
			t.Errorf("판이 다른 도구로 떴다: %+v", j.Result)
		}
		w.is(core.Fail, "")
	})
}

// 뜨는 내내 표를 만들고 고치고 비우고 지운다. 뜨기가 실패할 수는 있어도, 다른 것을 같다고 하거나 틀린 사본이 남으면 안 된다.
func TestMyTablesChangeMeanwhile(t *testing.T) {
	was := markBudget
	defer func() { markBudget = was }()
	markBudget = 20 * time.Second
	mytest.Each(t, func(t *testing.T, kind string) {
		w := newMy(t, kind)
		quit, done := make(chan struct{}), make(chan int)
		c := w.my.Admin("shop")
		go func() {
			n := 0
			defer func() { c.Close(); done <- n }()
			for {
				for _, q := range []string{"create table `새 표`(id int primary key, v varchar(50)) engine=InnoDB", "insert into `새 표` select id, `이름` from `손님`", "alter table `새 표` add column w int not null default 7, algorithm=instant",
					"create index i on `새 표`(v)", "alter table `손님` add column `덧칸` int", "alter table `손님` drop column `덧칸`", "rename table `새 표` to `바뀐 표`", "alter table `바뀐 표` engine=InnoDB", "truncate table `바뀐 표`", "drop table `바뀐 표`",
					"insert into `주문`(`손님`,`금액`,`메모`) values(3,5,'바꾸는 사이')"} {
					select {
					case <-quit:
						return
					default:
					}
					if err := c.Exec(ctx, q); err != nil && mysum.Code(err) == 0 {
						t.Error(err)
						return
					}
					n++
					time.Sleep(time.Duration(rand.IntN(60)) * time.Millisecond)
				}
			}
		}()
		made := 0
		for i := range 3 {
			j := w.wait(w.a.Backup(w.item))
			if j.Error != "" {
				t.Logf("%d번째 백업은 실패했다고 말한다: %s", i+1, j.Error)
				if c := w.cell(); c.State == core.Proven {
					t.Errorf("실패했는데 초록이다")
				}
				continue
			}
			made++
			d := w.drill()
			if d.Result != core.ResOK && d.Result != core.ResPartial {
				t.Errorf("%d번째: 백업은 됐다는데 되살아나지 않는다: %s %+v %+v", i+1, d.Result, d.Problems, d.DB)
			}
			t.Logf("%d번째: %s, 표 %d개 가운데 같음 %d, 건너뜀 %d", i+1, d.Result, d.DB.Tables, d.DB.ContentEqual, d.DB.Skipped)
		}
		close(quit)
		n := <-done
		want := w.my.One(mySum)
		w.log()
		j := w.wait(w.a.RestoreAt(w.item, "", "", "", t.TempDir(), time.Time{}))
		if r, _ := j.Result.(Restored); made > 0 && (j.Error != "" || w.ask(r.Start, r.Path, mySum) != want) {
			t.Errorf("끝까지 되살린 것이 원본과 다르다: %s %s", j.Error, j.Detail)
		}
		t.Logf("구조를 바꾼 명령 %d개, 뜬 것 %d/3", n, made)
	})
}

// 디스크가 차면 뜨다가 멈추고 운영에 자리를 돌려준다. 받아 둔 것을 버려야 할 만큼 차면 끊겼다고 말하고, 자리가 생기면 다시 떠서 낫는다.
func TestMyDiskFills(t *testing.T) {
	mytest.Each(t, func(t *testing.T, kind string) {
		w := newMy(t, kind)
		w.backup()
		real := w.a.plat
		f := &fakeDisk{Platform: real, free: 60 << 30, all: 100 << 30, store: w.a.path("work"), limit: 20 << 20}
		w.a.plat = f
		j := w.wait(w.a.Backup(w.item))
		r, _ := j.Result.(core.Run)
		if !f.low || j.Error == "" && r.Result == core.ResOK || !strings.Contains(j.Error+core.ProblemText(r.Problems), "빈자리") {
			t.Errorf("뜨는 자리가 찼는데 멈추지 않는다: %v %s %+v", f.low, j.Error, r)
		}
		if n := size(w.a.path("work")); n > 1<<20 {
			t.Errorf("뜨다 만 것이 남아 자리를 차지한다: %dMB", n>>20)
		}
		// 받아 둔 기록까지 버려야 한다. 그와 함께 서버도 갑자기 꺼졌다 켜진다
		w.my.In("shop", "insert into `주문`(`손님`,`금액`,`메모`) select a.id, 1, repeat('큰 줄 ',15) from `손님` a, `손님` b, (select 1 union select 2 union select 3 union select 4) c, (select 1 union select 2 union select 3 union select 4 union select 5) d")
		time.Sleep(3 * time.Second)
		it, err := w.a.item(w.item)
		must(t, err)
		w.a.plat = &fakeDisk{Platform: real, free: 1 << 30, all: 100 << 30}
		if held := size(w.a.wal(w.item)); !w.a.brake(ctx, it) {
			t.Errorf("디스크가 다 찼는데 받아 둔 것(%dMB)을 놓지 않는다", held>>20)
		}
		w.my.Kill()
		w.my.Start()
		if _, err := w.a.SaveLog(ctx, it); err == nil {
			t.Error("버렸는데 담았다고 한다")
		}
		w.is(core.Fail, "")
		w.a.plat = real
		w.backup()
		w.green("자리가 생긴 뒤")
	})
}

// 겹친 사고: 업무가 쉬지 않고 쓰는 가운데 받기가 끊기고, 서버가 갑자기 꺼지고, 일꾼도 꺼졌다 켜진다. 되풀이해도 잃거나 겹치는 것이 없어야 한다.
func TestMyManyTroubles(t *testing.T) {
	mytest.Each(t, func(t *testing.T, kind string) {
		w := newMy(t, kind)
		w.my.In("shop", "create table led(id int primary key, v bigint) engine=InnoDB")
		w.backup()
		type point struct {
			at  time.Time
			n   int
			sum int64
		}
		var log []point
		sum, n := int64(0), 0
		write := func(k int) {
			c := w.my.Admin("shop")
			defer c.Close()
			for range k {
				n++
				v := rand.Int64N(1000)
				must(t, c.Exec(ctx, fmt.Sprintf("insert into led values(%d,%d)", n, v)))
				sum += v
			}
		}
		for range 3 {
			write(100)
			w.my.Kill()
			w.my.Start()
			write(30)
			w.stop()
			write(30)
			w.my.SQL("flush binary logs")
			w.open()
			it, err := w.a.item(w.item)
			must(t, err)
			src, err := w.a.source(it)
			must(t, err)
			must(t, w.a.listen(it, src)) // 일꾼이 켜지자마자 하는 일이다
			write(30)
			time.Sleep(2100 * time.Millisecond)
			log = append(log, point{time.Now(), n, sum})
			time.Sleep(1100 * time.Millisecond)
			for end := time.Now().Add(time.Minute); ; time.Sleep(time.Second) { // 다시 붙을 때까지는 담지 못했다고 해야 한다
				if _, err = w.a.SaveLog(ctx, it); err == nil || time.Now().After(end) {
					break
				}
			}
			must(t, err)
		}
		w.green("사고 뒤")
		for _, p := range log {
			j := w.wait(w.a.RestoreAt(w.item, "", "", "", t.TempDir(), p.at))
			r, _ := j.Result.(Restored)
			if j.Error != "" || !r.OK {
				t.Fatalf("%s %s %+v", j.Error, j.Detail, r)
			}
			if got := w.ask(r.Start, r.Path, "select concat(count(*),' ',sum(v)) from shop.led"); got != fmt.Sprint(p.n, " ", p.sum) {
				t.Errorf("%s, 정답 %d %d", got, p.n, p.sum)
			}
		}
	})
}
