//go:build linux

package app

import (
	"os"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
)

// 업무 DB에서 비교할 순간을 얻지 못했으면(다른 빈 DB는 얻었더라도), 되살아났어도 내용이 같은지는 모른다. 초록이 아니다.
func TestNoMarkIsNotGreen(t *testing.T) {
	was := markBudget
	defer func() { markBudget = was }()
	markBudget = 3 * time.Second
	w := newDB(t)
	c0 := w.pg.Admin("shop") // 누가 표 하나를 통째로 붙잡고 있다
	must(t, c0.Exec(ctx, `begin; lock table "주문" in access exclusive mode`))
	j := w.wait(w.a.Backup(w.item))
	c0.Close()
	r, ok := j.Result.(core.Run)
	if j.Error != "" || !ok {
		t.Fatalf("셀 수 없다고 백업까지 실패했다: %s %s", j.Error, j.Detail)
	}
	d := w.drill()
	c := w.cell()
	if d.DB == nil || d.Result != core.ResPartial || c.State == core.Proven || c.Proven != nil {
		t.Fatalf("견주지 못했는데 초록이거나, 까닭이 다르다: %s %+v %s %+v / 백업 %+v", d.Result, d.DB, c.State, d.Problems, r)
	}
	t.Logf("%s %s %+v", d.Result, c.State, c.Reasons)
}

// 백업하는 동안 운영의 쓰기가 멈추지 않고, 응답이 얼마나 느려지는지 잰다.
func TestWritesKeepFlowing(t *testing.T) {
	rows, calm := "20000", 5*time.Second
	if os.Getenv("DRC_LONG") != "" {
		rows, calm = "500000", 60*time.Second
	}
	w := newDB(t)
	w.pg.SQL("shop", `insert into "주문"("손님","금액") select i%100+1, i from generate_series(1,`+rows+`) i;;create table "손님"(id int primary key, "잔액" numeric);;insert into "손님" select i, 1000 from generate_series(1,1000) i;;vacuum analyze`)
	type hit struct {
		at   time.Time
		took time.Duration
	}
	var mu sync.Mutex
	var hits []hit
	var wg sync.WaitGroup
	quit := make(chan struct{})
	for i := range 4 { // 사람 넷이 0.02초마다 주문한다. 멈춘 동안 밀린 것도 보이게, 정한 시각부터 잰다
		c := w.pg.Admin("shop")
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer c.Close()
			next := time.Now()
			for n := i; ; n += 4 {
				next = next.Add(20 * time.Millisecond)
				select {
				case <-quit:
					return
				case <-time.After(time.Until(next)):
				}
				err := c.Exec(ctx, `begin; insert into "주문"("손님","금액") values(7,1); update "손님" set "잔액"="잔액"-1 where id=`+strconv.Itoa(n%1000+1)+`; commit`)
				mu.Lock()
				if hits = append(hits, hit{next, time.Since(next)}); err != nil {
					t.Error(err)
				}
				mu.Unlock()
			}
		}()
	}
	say := func(name string, from, to time.Time) (worst time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		var l []time.Duration
		for _, h := range hits {
			if !h.at.Before(from) && h.at.Before(to) {
				l = append(l, h.took)
			}
		}
		if len(l) == 0 {
			t.Fatalf("%s: 쓰기가 하나도 없다", name)
		}
		slices.Sort(l)
		at := func(p float64) time.Duration { return l[int(p*float64(len(l)-1))].Round(100 * time.Microsecond) }
		t.Logf("%s: %.0f초 동안 %d건, 가운데 %v, 95%% %v, 99%% %v, 가장 느린 것 %v", name, to.Sub(from).Seconds(), len(l), at(.5), at(.95), at(.99), at(1))
		return at(1)
	}
	t0 := time.Now()
	time.Sleep(calm)
	t1 := time.Now()
	r := w.backup()
	t2 := time.Now()
	time.Sleep(time.Second)
	close(quit)
	wg.Wait()
	say("백업 전", t0, t1)
	worst := say("백업하는 동안", t1, t2)
	t.Logf("백업 %s, 기준점 %+v", r.Result, r.Marks)
	if worst > 5*time.Second {
		t.Errorf("쓰기가 %v 멈췄다", worst)
	}
}
