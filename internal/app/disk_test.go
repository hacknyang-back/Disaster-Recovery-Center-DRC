//go:build linux

package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	var q []core.Run
	for i, n := range []int64{700, 0, 800, 0, 900} {
		q = append(q, daySum(t, a, fmt.Sprint("q", 10+i), nil, sums{"public.orders": 1000, "public.jobs": n}))
	}
	daySum(t, a, "q3", nil, sums{"public.orders": 1000, "public.jobs": 0})
	if a.suddenDB(q, load("q3")) {
		t.Error("비었다 찼다 하는 표로 부른다")
	}
	daySum(t, a, "q4", nil, sums{"public.jobs": 900})
	if !a.suddenDB(q, load("q4")) {
		t.Error("큰 표가 사라졌는데 묻지 않는다")
	}
	// 새로 생긴 표가 줄어든 것을 가리지 못한다
	many, none := sums{}, sums{"public.audit": 100000, "public.audit_1": 100000}
	for i := range 8 {
		many[fmt.Sprintf("public.%c", 'a'+i)], none[fmt.Sprintf("public.%c", 'a'+i)] = 1000, 0
	}
	m := []core.Run{daySum(t, a, "m1", nil, many)}
	daySum(t, a, "m2", nil, none)
	if !a.suddenDB(m, load("m2")) {
		t.Error("표 여덟이 모두 비었는데, 새 표가 생겼다고 묻지 않는다")
	}
	// 만든 날 비어 있던 표도, 채운 뒤에 비면 묻는다
	var g []core.Run
	for i, n := range []int64{0, 1400, 1400, 1400} {
		g = append(g, daySum(t, a, fmt.Sprint("g", i), nil, sums{"public.rest": 1500, "public.orders": n}))
	}
	daySum(t, a, "g9", nil, sums{"public.rest": 1500, "public.orders": 0})
	if !a.suddenDB(g, load("g9")) {
		t.Error("만든 날 비어 있던 표라고, 통째로 비어도 묻지 않는다")
	}
	// 주마다 비우는 표는 처음 몇 번만 묻는다
	var wk []core.Run
	weekly := 0
	for i := range 70 {
		id := fmt.Sprint("wk", 100+i)
		r := daySum(t, a, id, nil, sums{"public.rest": 1000, "public.week": int64(i%7) * 200})
		if a.suddenDB(wk, load(id)) {
			weekly++
		}
		wk = append(wk, r)
	}
	if weekly > 3 {
		t.Errorf("주마다 비우는 표를 70일 동안 %d번 묻는다", weekly)
	}
	// 전에 두 번 비었다고, 가장 큰 표가 정말 빈 날을 놓치지 않는다
	for name, days := range map[string][]int{"고르지 않게": {4, 15}, "날마다 비던 DB 전체": nil} {
		var h []core.Run
		for i := range 20 {
			tabs := sums{"public.orders": 10000, "public.customers": 500}
			if slices.Contains(days, i) {
				tabs["public.orders"] = 0
			}
			if days == nil {
				tabs = sums{"public.orders": int64(i%2) * 10000}
			}
			h = append(h, daySum(t, a, fmt.Sprint("h", i, name), nil, tabs))
		}
		last := sums{"public.orders": 0, "public.customers": 500}
		if days == nil {
			last = sums{"public.orders": 0}
		}
		daySum(t, a, "h"+name, nil, last)
		if !a.suddenDB(h, load("h"+name)) {
			t.Errorf("%s: 가장 큰 표가 비었는데 묻지 않는다", name)
		}
	}
	// DB를 없앤 일은 한 번만 묻는다
	two := core.Marks{Format: core.FormatMarks, Marks: []core.Mark{{Name: "x", DBs: []core.DBSum{{Name: "shop", Tables: []core.TableSum{{Name: "public.orders", Rows: 1000}}}, {Name: "old", Tables: []core.TableSum{{Name: "public.x", Rows: 5000}}}}}}}
	b, _ := json.Marshal(two)
	must(t, os.WriteFile(a.marks("z0"), b, 0o600))
	z, asked := []core.Run{{Snapshot: "z0"}}, 0
	for i := range 6 {
		id := fmt.Sprint("z", i+1)
		r := daySum(t, a, id, nil, sums{"public.orders": 1000})
		if a.suddenDB(z, load(id)) {
			asked++
		}
		z = append(z, r)
	}
	if asked != 1 {
		t.Errorf("DB 하나를 없앤 것을 %d번 묻는다", asked)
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
	_, err = src.Leave(ctx)
	must(t, err)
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
	_, err := w.a.ChangeDB(ctx, w.item, "", "backup-pw", w.pg.Bin, "")
	must(t, err)
	if it, _ := w.a.item(w.item); it.DB.DataDir != w.pg.Data() {
		t.Fatalf("자료 폴더가 %s로 남았다", it.DB.DataDir)
	}
}

// 서버가 같은 조각 안의 옛 모습으로 돌아가면 받아 둔 마지막 조각은 앞이 새 역사, 뒤가 옛 역사가 된다. 그것을 옛 줄의 끝으로 담으면
// 되살릴 때 가운데가 통째로 빠지고도 "됐다"고 하고, 멀쩡한 기록까지 정리된다.
func TestTailOfAnotherLife(t *testing.T) {
	w := newDB(t)
	w.pg.SQL("postgres", `select pg_switch_wal()`)
	w.backup()
	b := w.backup()
	w.log()
	w.pg.Stop()
	vm := filepath.Join(t.TempDir(), "vm")
	pgtest.Copy(t, w.pg.Data(), vm)
	_ = os.Remove(filepath.Join(vm, "postmaster.pid"))
	w.pg.Start()
	w.pg.SQL("shop", `insert into "주문"("손님","금액") select 777, i from generate_series(1,20000) i`)
	want := w.pg.One("shop", sumOf)
	q := pause()
	w.pg.SQL("shop", `insert into "로그"(m) values('q 뒤')`)
	w.log()
	time.Sleep(50 * time.Millisecond)
	w.pg.SQL("shop", `insert into "로그"(m) values('마지막')`)
	time.Sleep(6 * time.Second)
	w.swapIn(vm, false)
	w.pg.SQL("shop", `insert into "로그"(m) values('새 삶')`)
	time.Sleep(8 * time.Second)
	it, err := w.a.item(w.item)
	must(t, err)
	for range 2 {
		if _, err := w.a.SaveLog(ctx, it); err == nil {
			t.Error("다른 역사인데 이어진다고 한다")
		}
	}
	w.backup()
	w.backup()
	for _, at := range []time.Time{q, {}} {
		r, said := w.to(b.Snapshot, at)
		if !r.OK {
			t.Fatalf("%v: 되돌아가지 못한다: %s", at, said)
		}
		if got := w.query(filepath.Join(r.Path, "data"), sumOf); got != want {
			t.Errorf("%v: 됐다고 하는데 되살린 것 %s, 그때 %s", at, got, want)
		}
	}
}

type oneDisk struct {
	platform.Platform
	base, all int64
	wal, far  string
}

func (f *oneDisk) FreeBytes(string) (int64, error) { return f.base - size(f.wal), nil }
func (f *oneDisk) DiskBytes(string) (int64, error) { return f.all, nil }
func (f *oneDisk) SameDisk(a, b string) string {
	if inside(a, f.far) || inside(b, f.far) {
		return "no"
	}
	return "yes"
}

// 짝이 되는 전체 사본이 없는 변경 기록은 두어도 쓸 데가 없다. 그것이 디스크를 차지한 채 백업까지 막으면 서로 기다린다.
func TestUselessLogGivesWay(t *testing.T) {
	w := newDB(t)
	it, err := w.a.item(w.item)
	must(t, err)
	w.backup()
	_, _, err = w.a.MoveOffice(ctx, filepath.Join(filepath.Dir(w.dst), "둘째"))
	must(t, err)
	for range 12 {
		w.pg.SQL("shop", `insert into "로그"(m) values('w');;select pg_switch_wal()`)
	}
	time.Sleep(4 * time.Second)
	wal := w.a.wal(w.item)
	w.a.plat = &oneDisk{Platform: w.a.plat, base: 10<<30 + size(wal) - 10<<20, all: 100 << 30, wal: wal, far: filepath.Dir(w.dst)}
	if held := size(wal); held < worthIt || !w.a.brake(ctx, it) {
		t.Fatalf("받기를 끊지 않았다(받아 둔 것 %d)", held)
	}
	if n := size(wal); n > 0 {
		t.Errorf("쓸 데 없는 것 %d바이트를 그대로 둔다", n)
	}
	w.a.plat = &oneDisk{Platform: w.a.plat.(*oneDisk).Platform, base: 11 << 30, all: 100 << 30, wal: wal, far: filepath.Dir(w.dst)}
	if r := w.backup(); r.Result != core.ResOK {
		t.Errorf("자리가 났는데 백업이 안 된다: %+v", r.Problems)
	}
}

// 운영의 디스크가 늘 모자란 컴퓨터라도, 다른 디스크로 바로 가는 폴더 백업은 된다.
func TestFolderToAnotherDisk(t *testing.T) {
	w := newDB(t)
	src := filepath.Join(t.TempDir(), "문서")
	put(t, src, map[string]string{"a": "x"})
	id, err := w.a.AddFolder(src, "문서")
	must(t, err)
	w.a.plat = &oneDisk{Platform: w.a.plat, base: 9 << 30, all: 100 << 30, wal: "/없음", far: filepath.Dir(w.dst)}
	w.item = id
	if r := w.backup(); r.Result != core.ResOK {
		t.Errorf("%+v", r.Problems)
	}
}

// 옛 곳이 멈춰서 옮기는 것일 수 있다. 마지막 담기를 끝없이 기다리면 가장 필요한 때에 옮기지 못한다.
func TestMoveDoesNotWaitForever(t *testing.T) {
	w := newDB(t)
	w.backup()
	it, err := w.a.item(w.item)
	must(t, err)
	w.a.logs.Lock() // 5분마다 도는 담기가 멈춘 저장소를 기다리고 있다
	t0 := time.Now()
	w.a.logStop = w.a.logs.Unlock // 그만두라고 하면 놓는다
	note := w.a.farewell(ctx, w.a.Target(), time.Second)
	if d := time.Since(t0); d > 5*time.Second || !strings.Contains(note, it.Name) {
		t.Errorf("%s 기다렸다. 못 담은 것을 말하지 않는다: %q", d, note)
	}
	w.a.logStop = nil
	w.backup() // 뒤의 백업까지 막혀 있지 않다
	w.a.logs.Lock()
	c, stop := context.WithTimeout(ctx, time.Second)
	defer stop()
	if _, err := w.a.SaveLog(c, it); err == nil || time.Since(t0) > 5*time.Minute {
		t.Errorf("그만두라고 해도 기다린다: %v", err)
	}
	w.a.logs.Unlock()
}

// 보관할 곳을 바꿀 때, 그때까지의 변경 기록은 짝이 있는 옛 곳에 담는다.
func TestMoveSavesTheLogFirst(t *testing.T) {
	w := newDB(t)
	w.backup()
	w.log()
	w.pg.SQL("shop", `insert into "주문"("손님","금액") values(1,1)`)
	at := w.a.dbState(w.item).Last.At
	_, _, err := w.a.MoveOffice(ctx, filepath.Join(filepath.Dir(w.dst), "둘째"))
	must(t, err)
	if now := w.a.dbState(w.item).Last.At; !now.After(at) {
		t.Errorf("옮기기 전에 담지 않았다: %v", now)
	}
	w.backup()
}
