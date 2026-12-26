//go:build linux

package app

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgtest"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform"
)

// 0.2의 고침을 다시 본 에이전트가 찾은 것들이다. 앞의 고침이 새로 만든 문제가 대부분이다.

type fakeDisk struct {
	platform.Platform
	free, all int64
	store     string
	limit     int64
	low       bool
}

func (f *fakeDisk) FreeBytes(string) (int64, error) {
	if f.store != "" && size(f.store) > f.limit {
		f.low = true
		return f.all / 100, nil
	}
	return f.free, nil
}
func (f *fakeDisk) DiskBytes(string) (int64, error) { return f.all, nil }

func daySum(t *testing.T, a *App, snap string, no []string, tabs map[string]int64) core.Run {
	m := core.Marks{Format: core.FormatMarks, NoMark: no}
	if tabs != nil {
		d := core.DBSum{Name: "shop"}
		for n, r := range tabs {
			d.Tables = append(d.Tables, core.TableSum{Name: n, Rows: r, A: "1", B: "1"})
		}
		m.Marks = []core.Mark{{Name: "x", DBs: []core.DBSum{d}}}
	}
	b, _ := json.Marshal(m)
	must(t, os.MkdirAll(filepath.Dir(a.marks(snap)), 0o700))
	must(t, os.WriteFile(a.marks(snap), b, 0o600))
	return core.Run{Snapshot: snap}
}

// 갑자기 비었는지는 "어제"가 아니라 "마지막으로 셀 수 있었던 날"과 견준다. 날마다 있는 일로는 부르지 않는다.
func TestSuddenDB(t *testing.T) {
	a := &App{o: Options{Dir: t.TempDir()}}
	type sums = map[string]int64
	load := func(snap string) (m core.Marks) {
		b, _ := os.ReadFile(a.marks(snap))
		must(t, json.Unmarshal(b, &m))
		return
	}
	full, empty := sums{"public.orders": 20000, "public.customers": 500}, sums{"public.orders": 0, "public.customers": 0}
	past := []core.Run{daySum(t, a, "d1", nil, full), daySum(t, a, "d2", []string{"shop"}, nil)}
	daySum(t, a, "d3", nil, empty)
	if !a.suddenDB(past, load("d3")) || !a.suddenDB(past[:1], load("d3")) {
		t.Error("빈 DB가 되었는데 묻지 않는다")
	}
	var p []core.Run
	for day := 10; day < 20; day++ {
		tabs := sums{"public.customers": 500}
		for k := range 4 {
			tabs[fmt.Sprintf("public.log_%d", day-k)] = int64(min(k, 1)) * 10000 // 오늘 것은 아직 비어 있다
		}
		id := fmt.Sprint("p", day)
		r := daySum(t, a, id, nil, tabs)
		if a.suddenDB(p, load(id)) {
			t.Errorf("%d일: 날마다 바뀌는 조각 표로 부른다", day)
		}
		p = append(p, r)
	}
	q := []core.Run{daySum(t, a, "q1", nil, sums{"public.orders": 1000, "public.jobs": 0}), daySum(t, a, "q2", nil, sums{"public.orders": 1000, "public.jobs": 900})}
	daySum(t, a, "q3", nil, sums{"public.orders": 1000, "public.jobs": 0})
	if a.suddenDB(q, load("q3")) {
		t.Error("비었다 찼다 하는 표로 부른다")
	}
	daySum(t, a, "q4", nil, sums{"public.jobs": 900})
	if !a.suddenDB(q, load("q4")) {
		t.Error("큰 표가 사라졌는데 묻지 않는다")
	}
}

// 1TB 디스크에 140GB가 비어 있으면 모자란 것이 아니다. 정말 모자라면 백업을 멈추고, 저장소에 쓰는 동안에도 본다.
func TestDiskFloor(t *testing.T) {
	w := newDBOn(t, pgtest.New(t, "checkpoint_completion_target=0\n"))
	w.backup()
	it, err := w.a.item(w.item)
	must(t, err)
	real := w.a.plat
	for range 5 {
		w.pg.SQL("shop", `insert into "로그"(m) values('w');;select pg_switch_wal()`)
	}
	time.Sleep(2 * time.Second)
	w.a.plat = &fakeDisk{Platform: real, free: 140 << 30, all: 1000 << 30}
	if held := size(w.a.wal(w.item)); held < worthIt || w.a.brake(ctx, it) {
		t.Errorf("넉넉한데 받기를 끊는다(받아 둔 것 %d)", held)
	}
	if r := w.backup(); r.Result != core.ResOK {
		t.Errorf("넉넉한데 백업하지 않는다: %+v", r)
	}
	w.pg.SQL("shop", `create table blob as select decode(string_agg(md5(random()::text||j::text),''),'hex') b, i from generate_series(1,1500) i, generate_series(1,1000) j group by i`)
	f := &fakeDisk{Platform: real, free: 60 << 30, all: 100 << 30, store: w.dst, limit: size(w.dst) + 4<<20}
	w.a.plat = f
	r := w.backup()
	w.a.plat = real
	if t.Logf("%+v", r); !f.low {
		t.Skip("저장소가 늘어나는 것을 흉내 내지 못했다")
	}
	if r.Result != core.ResFailed || !slices.ContainsFunc(r.Problems, func(p core.Problem) bool { return p.Code == core.ProbNoSpace }) {
		t.Error("저장소가 운영 DB의 디스크를 채우는데 멈추지 않는다")
	}
}

// 변경 기록이 끊겨도, 끊기기 전까지 받아 둔 것은 버리지 않고 담는다. 사고 직전의 몇 분이 거기에 있다.
func TestTailIsKept(t *testing.T) {
	w := newDB(t)
	w.backup()
	it, err := w.a.item(w.item)
	must(t, err)
	w.pg.SQL("shop", `insert into "주문"("손님","금액") select 777, i from generate_series(1,333) i`)
	want := w.pg.One("shop", sumOf)
	p := pause()
	w.pg.SQL("shop", `insert into "로그"(m) values('p 뒤');;select pg_switch_wal()`)
	time.Sleep(2 * time.Second)
	src, err := w.a.source(it)
	must(t, err)
	must(t, src.DropSlot(ctx))
	for end := time.Now().Add(40 * time.Second); !w.a.broken1(it.ID) && time.Now().Before(end); {
		time.Sleep(200 * time.Millisecond)
	}
	if _, err := w.a.SaveLog(ctx, it); err == nil {
		t.Fatal("끊겼는데 말하지 않는다")
	}
	if n := size(w.a.wal(it.ID)); n > 0 {
		t.Errorf("담은 것을 치우지 않았다: %d", n)
	}
	w.pg.SQL("shop", `truncate "주문"`)
	w.backup()
	r, said := w.to("", p)
	if !r.OK {
		t.Fatalf("끊기기 직전으로 되돌아가지 못한다: %s", said)
	}
	if got := w.query(filepath.Join(r.Path, "data"), sumOf); got != want {
		t.Fatalf("되살린 것 %s, 그때 %s", got, want)
	}
}

// PostgreSQL을 올리면 자료 폴더도 옮겨 간다. 옛 폴더를 지키고 있으면 시험 칸이 운영의 폴더를 가리지 않는다.
func TestChangeDBMovesTheFolder(t *testing.T) {
	w := newDB(t)
	must(t, w.a.change(func(q *core.Target) error { q.Items[0].DB.DataDir = "/old/16/main"; return nil }))
	_, err := w.a.ChangeDB(ctx, w.item, "", "backup-pw", w.pg.Bin)
	must(t, err)
	if it, _ := w.a.item(w.item); it.DB.DataDir != w.pg.Data() {
		t.Fatalf("자료 폴더가 %s로 남았다", it.DB.DataDir)
	}
}
