//go:build linux

package db

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgroom"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgtest"
)

var ctx = context.Background()

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

const shop = `create table "주문"(id bigserial primary key, "손님" int, "금액" numeric, "때" timestamptz default clock_timestamp(), "메모" text);;
create table "손님"(id int primary key, "잔액" numeric not null, "이름" text collate "C");;
insert into "손님" select i, 100000, '손님 '||i from generate_series(1,1000) i;;
insert into "주문"("손님","금액","메모") select i%1000+1, i, repeat('가',i%50) from generate_series(1,5000) i;;
create table "똑같은 줄"(a text, b int);; insert into "똑같은 줄" select 'A',1 from generate_series(1,7)`

// busy 는 쉬지 않고 쓰는 업무다. 옮기기, 넣기, 되돌리기, 안쪽 작업(savepoint)이 섞여 있다.
func busy(t testing.TB, s *pgtest.Server, dbs []string, workers int) (stop func() int64) {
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
				q := fmt.Sprintf(`begin; update "손님" set "잔액"="잔액"-7 where id=%d; savepoint x; insert into "주문"("손님","금액") values(%d,7); release x; update "손님" set "잔액"="잔액"+7 where id=%d; commit`, min(a, b), a, max(a, b))
				if rand.IntN(10) == 0 {
					q = strings.Replace(q, "commit", "rollback", 1)
				}
				if err := c.Exec(ctx, q); err != nil {
					_ = c.Exec(ctx, "rollback")
				}
				n.Add(1)
			}
		}()
	}
	return func() int64 { close(quit); wg.Wait(); return n.Load() }
}

// 쉬지 않고 쓰는 DB에서 기준점을 여러 번 찍는다. 마지막 확인을 통과한 것은 모두 같아야 한다. 얻은 비율은 따로 적는다.
func TestMarksOnABusyDB(t *testing.T) {
	rounds := 12
	if os.Getenv("DRC_LONG") != "" {
		rounds = 50 // DB 둘에 50번씩, 모두 100번
	}
	s := pgtest.New(t, "max_wal_size='4GB'\n")
	s.SQL("postgres", `create database "가게" template template0;; create database b2`)
	s.SQL("가게", shop)
	s.SQL("b2", shop)
	d := t.TempDir()
	wal := filepath.Join(d, "wal")
	must(t, os.Mkdir(wal, 0o700))
	halt := s.Receiving(wal)
	defer func() { halt() }()
	src := s.Source()
	in, find, err := src.Check(ctx)
	must(t, err)
	for _, f := range find {
		if f.Stop {
			t.Fatalf("%+v", f)
		}
	}
	stop := busy(t, s, []string{"가게", "b2"}, 4)
	base := pgtest.Empty(t, filepath.Join(d, "base"))
	_, err = src.Base(ctx, in, base, true)
	must(t, err)
	var marks []core.Mark
	tried, fails := 0, 0
	t0 := time.Now()
	for range rounds {
		m, none, try, err := src.Mark(ctx, wal, nil, 30*time.Second, nil)
		must(t, err)
		tried += try.Tried
		fails += len(none)
		marks = append(marks, m...)
	}
	took := time.Since(t0)
	work := stop()
	log, err := src.Stamp(ctx, "drc_end", 20*time.Second)
	must(t, err)
	halt()
	halt = func() {}
	r := &pgroom.Room{Bin: s.Bin, Root: base.Path(), WAL: wal, Fast: true, Srv: in.Server, Log: log}
	must(t, r.Prepare(ctx))
	defer r.Close()
	exact, equal := 0, 0
	for _, m := range marks {
		c, err := r.Start(ctx, pgroom.Goal{Name: m.Name})
		must(t, err)
		got := core.DBCompare{SchemaEqual: true}
		ok, _, err := r.Compare(ctx, c, m, &got)
		c.Close()
		must(t, err)
		if !ok {
			continue
		}
		exact++
		if got.Mismatch == 0 && got.SchemaEqual && got.ContentEqual == got.Tables {
			equal++
		} else {
			t.Errorf("확인을 통과했는데 다르다: %+v", got)
		}
	}
	t.Logf("업무 %d건이 도는 동안(%.0f초) %d바퀴, 기준점 %d개를 얻고 %d개를 못 얻음(시도 %d번). 되살린 뒤의 확인을 통과 %d개, 그 가운데 같은 것 %d개", work, took.Seconds(), rounds, len(marks), fails, tried, exact, equal)
	if equal != exact {
		t.Error("통과한 것은 모두 같아야 한다")
	}
	if exact == 0 {
		t.Error("비교할 수 있는 기준점을 하나도 얻지 못했다")
	}
}
