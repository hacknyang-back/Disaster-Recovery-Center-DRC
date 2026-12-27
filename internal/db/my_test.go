//go:build linux

package db

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/mylog"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/myroom"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/mytest"
)

// 온갖 것이 든 가게: 한글과 이모지, 큰 값, 빈 표, 외래 키, 트리거, 뷰, 함수, 이벤트, 감춘 칸, 계산하는 칸, 나뉜 표, 실수와 이진 값.
var myShop = []string{
	"create table `손님`(id int primary key, `이름` varchar(100), `잔액` decimal(20,4) not null) engine=InnoDB default charset=utf8mb4",
	"create table `주문`(id bigint auto_increment primary key, `손님` int not null, `금액` decimal(12,2), `때` timestamp(6) default current_timestamp(6), `메모` text, constraint `손님의 것` foreign key(`손님`) references `손님`(id)) engine=InnoDB default charset=utf8mb4",
	"create table `빈 표`(id int primary key, b blob) engine=InnoDB",
	"create table `기록`(id bigint auto_increment primary key, w varchar(200), t datetime(6)) engine=InnoDB",
	"create table `온갖 값`(id int primary key, f float, d double, b bit(12), j json, y year, tm time(3), dt date, bin varbinary(64), e enum('가','나'), s set('x','y'), hidden int invisible default 7, twice int as (id*2) stored) engine=InnoDB default charset=utf8mb4",
	"create table `옛 글자`(id int primary key, v varchar(50)) engine=InnoDB default charset=euckr",
	"create table `나뉜 표`(id int, k int, primary key(id,k)) engine=InnoDB partition by hash(k) partitions 3",
	"create table `똑같은 줄`(a varchar(9), b int) engine=InnoDB",
	"create trigger `주문 뒤` after insert on `주문` for each row insert into `기록`(w,t) values(concat('주문 ',new.`손님`,' 🐘'), now(6))",
	"create view `큰 손님` as select * from `손님` where `잔액`>100000",
	"create function `두 배`(x int) returns int deterministic return x*2",
	"create procedure `정리`() delete from `기록` where id<0",
	"create event `밤마다` on schedule every 1 day do delete from `기록` where id<0",
	"insert into `손님` with recursive n(i) as (select 1 union all select i+1 from n where i<1000) select i, concat('손님 ',i,' 😀'), 100000 from n",
	"insert into `주문`(`손님`,`금액`,`메모`) select id, id*1.5, repeat('가',id%50) from `손님`",
	"insert into `온갖 값`(id,f,d,b,j,y,tm,dt,bin,e,s) values(1,0.1,1e300/3,b'101010101010','{\"한글\": [1, 2.5, null]}',2026,'-12:34:56.789','2026-12-27',x'00ff00fe','나','x,y'),(2,3.4e38,-0.0,b'0',null,null,null,null,'','가','')",
	"insert into `온갖 값`(id,f) values(3,16777217),(4,0.30000001)",
	"insert into `옛 글자` values(1,'한글 옛 글자')",
	"insert into `나뉜 표` select id, id%7 from `손님`",
	"insert into `똑같은 줄` values('A',1),('A',1),('A',1),('B',1)",
	"insert into `빈 표` values(1,repeat('x',900))", "delete from `빈 표`",
	"create table `큰 값`(id int primary key, b longblob) engine=InnoDB", "insert into `큰 값` values(1,repeat('큰',5000000)),(2,'')",
}

func myFill(s *mytest.Server, db string) {
	s.SQL("create database if not exists `" + db + "` character set utf8mb4")
	s.In(db, append([]string{"set session cte_max_recursion_depth=100000"}[:b2(s.Kind == "mysql")], myShop...)...)
}

func b2(b bool) int {
	if b {
		return 1
	}
	return 0
}

// myBusy 는 쉬지 않고 쓰는 업무다. 한 작업 안에서 옮기기, 넣기, 되돌리기가 섞여 있다.
func myBusy(s *mytest.Server, dbs []string, workers int) (stop func() int64) {
	var n atomic.Int64
	var wg sync.WaitGroup
	quit := make(chan struct{})
	for w := range workers {
		c := s.Admin(dbs[w%len(dbs)])
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer c.Close()
			for {
				select {
				case <-quit:
					return
				default:
				}
				a, b := rand.IntN(1000)+1, rand.IntN(1000)+1
				last := "commit"
				if rand.IntN(10) == 0 {
					last = "rollback"
				}
				for _, q := range []string{"begin", fmt.Sprintf("update `손님` set `잔액`=`잔액`-7 where id=%d", min(a, b)), "savepoint x", fmt.Sprintf("insert into `주문`(`손님`,`금액`) values(%d,7)", a), "release savepoint x",
					fmt.Sprintf("update `손님` set `잔액`=`잔액`+7 where id=%d", max(a, b)), last} {
					if err := c.Exec(ctx, q); err != nil {
						_ = c.Exec(ctx, "rollback")
						break
					}
				}
				n.Add(1)
			}
		}()
	}
	return func() int64 { close(quit); wg.Wait(); return n.Load() }
}

type myWorld struct {
	s    *mytest.Server
	logs string
	base string
	srv  core.DBServer
	halt func()
}

func myBase(t *testing.T, s *mytest.Server) *myWorld {
	t.Helper()
	d := t.TempDir()
	w := &myWorld{s: s, logs: filepath.Join(d, "logs"), base: filepath.Join(d, "base")}
	must(t, os.Mkdir(w.logs, 0o700))
	w.halt = s.Receiving(w.logs)
	t.Cleanup(func() { w.halt() })
	src := s.Source()
	in, find, err := src.Check(ctx)
	must(t, err)
	for _, f := range find {
		if f.Stop {
			t.Fatalf("%+v", f)
		}
	}
	w.srv = in.Server
	t0 := time.Now()
	_, err = src.Base(ctx, in, mytest.Empty(t, w.base), true)
	must(t, err)
	t.Logf("통째로 뜨기 %.1f초, %dMB", time.Since(t0).Seconds(), in.Bytes>>20)
	return w
}

// room 은 받아 둔 것을 모아 되살릴 채비를 한다.
func (w *myWorld) room(t *testing.T) *myroom.Room {
	t.Helper()
	src := w.s.Source()
	h, err := src.Stamp(ctx, w.logs, "end", 20*time.Second)
	must(t, err)
	return w.roomOf(t, h)
}

func (w *myWorld) roomOf(t *testing.T, h core.LogHead) *myroom.Room {
	t.Helper()
	src := w.s.Source()
	d := t.TempDir()
	_, err := src.Collect(w.logs, filepath.Join(d, "logs"), h)
	must(t, err)
	must(t, src.Linked(ctx, filepath.Join(d, "logs"), core.LogHead{}, "", h))
	must(t, os.CopyFS(filepath.Join(d, "base"), os.DirFS(w.base)))
	r := &myroom.Room{Bin: w.s.Bin, Tool: w.s.Tool, Root: filepath.Join(d, "base"), Logs: filepath.Join(d, "logs"), Fast: true, Srv: w.srv, Log: h}
	t.Cleanup(r.Close)
	return r
}

func ready(t *testing.T, r *myroom.Room) *myroom.Room {
	t.Helper()
	t0 := time.Now()
	must(t, r.Prepare(ctx))
	must(t, r.Boot(ctx))
	t.Logf("맞추고 켜기 %.1f초", time.Since(t0).Seconds())
	_, _, err := r.Check()
	must(t, err)
	return r
}

func pos(t *testing.T, s string) mylog.Pos {
	t.Helper()
	p, err := mylog.ParsePos(s)
	must(t, err)
	return p
}

// 쉬지 않고 쓰는 DB에서 기준점을 여러 번 찍는다. 얻은 기준점은 되살린 것과 모두 같아야 한다.
func TestMyMarksOnABusyDB(t *testing.T) {
	mytest.Each(t, func(t *testing.T, kind string) {
		rounds := 12
		if os.Getenv("DRC_LONG") != "" {
			rounds = 100
		}
		s := mytest.New(t, kind)
		myFill(s, "가게")
		myFill(s, "b2")
		stop := myBusy(s, []string{"가게", "b2"}, 4)
		w := myBase(t, s)
		src := s.Source()
		var marks []core.Mark
		tried := 0
		t0 := time.Now()
		for range rounds {
			m, none, try, err := src.Mark(ctx, w.logs, nil, 30*time.Second, nil)
			must(t, err)
			if len(none) > 0 {
				t.Errorf("못 얻음: %v %v", none, try.Why)
			}
			tried += try.Tried
			marks = append(marks, m...)
		}
		took := time.Since(t0)
		work := stop()
		r := ready(t, w.room(t))
		equal := 0
		for _, m := range marks {
			must(t, r.Replay(ctx, pos(t, m.LSN)))
			got := core.DBCompare{SchemaEqual: true}
			_, err := r.Compare(ctx, m, &got)
			must(t, err)
			if got.Mismatch == 0 && got.Skipped == 0 && got.SchemaEqual && got.ContentEqual == got.Tables && got.Tables == 18 {
				equal++
			} else {
				t.Errorf("다르다: %+v", got)
			}
		}
		t.Logf("업무 %d건이 도는 동안(%.0f초) %d바퀴, 시도 %d번, 기준점 %d개 가운데 같은 것 %d개", work, took.Seconds(), rounds, tried, len(marks), equal)
		if equal != rounds {
			t.Errorf("%d개가 모두 같아야 한다", rounds)
		}
	})
}
