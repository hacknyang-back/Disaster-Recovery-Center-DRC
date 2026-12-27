//go:build linux

package app

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
)

// 네 번째 점검이 찾아낸 길들이다. 세 번째에서 고친 곳만 다시 봤는데, 고침이 새로 연 구멍이 둘 있었다.

type hookEng struct {
	engine.Engine
	after func()
}
type hookSes struct {
	engine.Session
	h *hookEng
}

func (h *hookEng) Open(c context.Context, r engine.Repo, s engine.Secrets, o engine.OpenOpts) (engine.Session, error) {
	x, err := h.Engine.Open(c, r, s, o)
	if err != nil {
		return nil, err
	}
	return hookSes{x, h}, nil
}
func (s hookSes) Backup(c context.Context, b engine.BackupSpec, p engine.Progress) (engine.Snapshot, error) {
	r, err := s.Session.Backup(c, b, p)
	if s.h.after != nil && b.Tags["kind"] == "folder" {
		s.h.after()
		s.h.after = nil
	}
	return r, err
}

// 백업 도중에 쓴 뒤 수정 시각을 원래대로 돌려놓는 프로그램(암호 볼륨 등)
func TestMtimePutBack(t *testing.T) {
	w := newWorld(t)
	p := filepath.Join(w.src, "주문.txt")
	old := time.Now().Add(-48 * time.Hour)
	must(t, os.Chtimes(p, old, old))
	h := &hookEng{Engine: w.a.eng}
	w.a.eng = h
	w.backup()
	w.drill()
	put(t, w.src, map[string]string{"new.txt": "x"})
	h.after = func() { must(t, os.WriteFile(p, []byte(strings.Repeat("도중 한 줄\n", 5000)), 0o644)) }
	r := w.backup()
	want := strings.Repeat("나중 한 줄\n", 5000)
	must(t, os.WriteFile(p, []byte(want), 0o644))
	must(t, os.Chtimes(p, old, old)) // 도구가 시각을 되돌린다
	r = w.backup()
	r = w.backup() // 그다음 백업도 같다
	j := w.wait(w.a.Restore(w.item, "", r.Snapshot, "주문.txt", t.TempDir()))
	got, _ := os.ReadFile(filepath.Join(j.Result.(Restored).Path, "주문.txt"))
	if string(got) != want {
		t.Errorf("사본에 옛 내용이 들어 있다: %s %q", r.Result, string(got[:16]))
	}
	if d := w.drillOf(r.Snapshot); d.Result != core.ResOK {
		t.Errorf("되살려 보기: %s %+v", d.Result, d.Files)
	}
}

func TestUnreadableDir(t *testing.T) {
	w := newWorld(t)
	w.backup()
	w.drill()
	p := filepath.Join(w.src, "견적")
	must(t, os.Chmod(p, 0))
	t.Cleanup(func() { _ = os.Chmod(p, 0o755) })
	r := w.backup()
	d := w.drill()
	t.Logf("drill %s %+v %+v", d.Result, d.Files, d.Problems)
	c := w.cell()
	r = w.backup()
	if c.State != core.Partial || !w.mayPrune(r) {
		t.Errorf("노랑이어야 하고 정리도 해야 한다: %s", c.State)
	}
}

func fakeAll(item string, ids map[int]string) (all []engine.Snapshot) {
	for i := range 500 {
		id := fmt.Sprintf("x%d", i)
		if ids[i] != "" {
			id = ids[i]
		}
		all = append(all, engine.Snapshot{ID: id, RecordAs: "/" + item, Start: time.Date(2026, 3, 10, 0, 0, 0, 0, time.UTC).AddDate(0, 0, i), Tags: map[string]string{"kind": "folder", "item": item}},
			engine.Snapshot{ID: "m" + id, RecordAs: "/drc-records", Tags: map[string]string{"kind": "records", "item": item, "for": id}})
	}
	return
}

func (w *world) check(name string, r core.Run, good string, all []engine.Snapshot) {
	k, ok := w.a.keep(r, all)
	gone := engine.Expired(all, k)
	w.t.Logf("%s: ok=%v always=%v gone=%d", name, ok, len(k.Always), len(gone))
	if ok && slices.Contains(gone, good) {
		w.t.Errorf("%s: 다 읽을 수 있던 마지막 사본을 지운다: %s", name, good)
	}
}

// S1 좋음, S2 좋음 → 나중에 S2가 다름, S3 일부만
func TestLastGoodAfterBetterBroke(t *testing.T) {
	w := newWorld(t)
	s1 := w.backup()
	w.drill()
	put(t, w.src, map[string]string{"b.txt": "둘째"})
	s2 := w.backup()
	bad := w.drill()
	bad.ID, bad.Seq, bad.Result, bad.Start, bad.End = "", 0, core.ResMismatch, w.now, w.now
	bad.Files = &core.FileCompare{Total: 6, HashEqual: 5, Mismatch: 1}
	must(t, w.a.record(core.Evidence{Drill: &bad}))
	must(t, os.Chmod(filepath.Join(w.src, "계약서.txt"), 0))
	r := w.backup()
	_ = w.drill()
	_ = w.cell()
	w.check("broken best", r, s1.Snapshot, w.fake(map[int]string{0: s1.Snapshot, 1: s2.Snapshot}))
}

// fake 는 fakeAll을 우리가 아는 사본으로 적어 둔다. 모두 파일 하나를 못 읽은 사본이다
func (w *world) fake(ids map[int]string) []engine.Snapshot {
	all := fakeAll(w.item, ids)
	for _, q := range all {
		if strings.HasPrefix(q.ID, "x") {
			must(w.t, w.a.record(core.Evidence{Run: &core.Run{Target: w.a.Target().ID, Item: w.item, Job: "backup", Store: w.office(), Start: w.now, End: w.now, AsOf: w.now, Snapshot: q.ID, Result: core.ResPartial, Files: 5,
				Problems: []core.Problem{{Code: core.ProbUnreadable, Count: 1}}}}))
		}
	}
	return all
}

func TestLastGoodOnTwoDisks(t *testing.T) {
	w := newWorld(t)
	s1 := w.backup()
	w.drill()
	other := w.dst + "-B"
	copyDir(t, w.dst, other)
	put(t, w.src, map[string]string{"b.txt": "둘째"})
	s2 := w.backup() // A에만
	w.drill()
	must(t, os.Rename(w.dst, w.dst+"-A"))
	must(t, os.Rename(other, w.dst))
	must(t, os.Chmod(filepath.Join(w.src, "계약서.txt"), 0))
	r := w.backup() // B
	d := w.drill()
	c := w.cell()
	t.Logf("B drill %s; cell %s %+v", d.Result, c.State, c.Reasons)
	r = w.backup()
	c = w.cell()
	all := w.fake(map[int]string{0: s1.Snapshot})
	_ = s2
	w.check("disk B", r, s1.Snapshot, all)
}

func TestLastGoodAfterReset(t *testing.T) {
	w := newWorld(t)
	good := w.backup()
	w.drill()
	must(t, os.Chmod(filepath.Join(w.src, "계약서.txt"), 0))
	w.backup()
	w.drill()
	w.stop()
	led := filepath.Join(w.dir, "ledger.jsonl")
	b, err := os.ReadFile(led)
	must(t, err)
	must(t, os.WriteFile(led, bytes.Replace(b, []byte(`"backup"`), []byte(`"backuq"`), 1), 0o600))
	w.open()
	_, err = w.a.ResetRecords()
	must(t, err)
	all := fakeAll(w.item, map[int]string{0: good.Snapshot})
	w.check("first backup after reset", core.Run{Item: w.item, Result: core.ResPartial, Problems: []core.Problem{{Code: core.ProbUnreadable}}}, good.Snapshot, all)
	r := w.backup()
	_ = w.cell()
	w.check("second backup after reset", r, good.Snapshot, all)
	d := w.drill()
	r = w.backup()
	t.Logf("drill %s", d.Result)
	w.check("after partial drill", r, good.Snapshot, all)
}

// 늘 특수 파일이 하나 있어 "모두 같음"이 한 번도 없었던 폴더
func TestLastGoodWithoutAPerfectOne(t *testing.T) {
	w := newWorld(t)
	must(t, syscall.Mkfifo(filepath.Join(w.src, "pipe"), 0o644))
	good := w.backup()
	d := w.drill()
	t.Logf("%s %+v", d.Result, d.Files)
	must(t, os.Chmod(filepath.Join(w.src, "계약서.txt"), 0))
	w.backup()
	w.drill()
	r := w.backup()
	w.check("never all equal", r, good.Snapshot, w.fake(map[int]string{0: good.Snapshot}))
}

// 시계가 앞서 간 때의 사본 F, 아는 사본 S, 상태를 되돌려 모르게 된 사본 U.
// 엔진은 진짜 시계로 시작 시각을 적으므로 F의 시각은 목록에서 바꿔 준다.
func TestUnknownCopyBesideFutureOne(t *testing.T) {
	w := newWorld(t)
	was := w.now
	h := &futureEng{Engine: w.a.eng}
	w.a.eng = h
	w.now = was.Add(3 * 365 * 24 * time.Hour)
	f := w.backup()
	h.id = f.Snapshot
	w.now = was
	put(t, w.src, map[string]string{"s.txt": "s"})
	s := w.backup()
	w.stop()
	old := w.dir + "-옛것"
	copyDir(t, w.dir, old)
	w.open()
	w.a.eng = h
	put(t, w.src, map[string]string{"u.txt": "u"})
	u := w.backup()
	w.stop()
	must(t, os.RemoveAll(w.dir))
	must(t, os.Rename(old, w.dir))
	w.open()
	w.a.eng = h
	t.Logf("F=%s S=%s U=%s", f.Snapshot[:6], s.Snapshot[:6], u.Snapshot[:6])
	if d := w.drill(); d.From.Snapshot != u.Snapshot {
		t.Fatalf("가장 새 사본이 아닌 것을 되살려 봤다: %s", d.From.Snapshot[:6])
	}
}

type futureEng struct {
	engine.Engine
	id string
}
type futureSes struct {
	engine.Session
	h *futureEng
}

func (h *futureEng) Open(c context.Context, r engine.Repo, s engine.Secrets, o engine.OpenOpts) (engine.Session, error) {
	x, err := h.Engine.Open(c, r, s, o)
	if err != nil {
		return nil, err
	}
	return futureSes{x, h}, nil
}
func (s futureSes) List(c context.Context) ([]engine.Snapshot, error) {
	all, err := s.Session.List(c)
	for i := range all {
		if all[i].ID == s.h.id {
			all[i].Start = all[i].Start.AddDate(3, 0, 0)
		}
	}
	slices.SortStableFunc(all, func(a, b engine.Snapshot) int { return a.Start.Compare(b.Start) })
	return all, err
}

// S1 읽힘(특수 파일 때문에 일부만), S2 읽힘 → 시험에서 깨짐, S3부터 파일 하나를 못 읽음
func TestLastGoodWhenNewestReadableBroke(t *testing.T) {
	w := newWorld(t)
	must(t, syscall.Mkfifo(filepath.Join(w.src, "pipe"), 0o644))
	s1 := w.backup()
	w.drill()
	put(t, w.src, map[string]string{"b.txt": "둘째"})
	s2 := w.backup()
	bad := w.drill()
	f := *bad.Files
	f.HashEqual--
	f.Mismatch++
	bad.ID, bad.Seq, bad.Result, bad.Files, bad.Start, bad.End = "", 0, core.ResMismatch, &f, w.now, w.now
	must(t, w.a.record(core.Evidence{Drill: &bad}))
	must(t, os.Chmod(filepath.Join(w.src, "계약서.txt"), 0))
	w.backup()
	w.drill()
	r := w.backup()
	w.check("다 읽은 가장 새 사본이 깨짐", r, s1.Snapshot, w.fake(map[int]string{0: s1.Snapshot, 1: s2.Snapshot}))
}

func TestNewerFailureIsNotForgotten(t *testing.T) {
	w := newWorld(t)
	w.backup()
	ok1 := w.drill()
	put(t, w.src, map[string]string{"b.txt": "둘째"})
	w.backup()
	bad := w.drill()
	add := func(d core.Drill, res string, zero bool) {
		d.ID, d.Seq, d.Result, d.Start, d.End = "", 0, res, w.now, w.now
		if zero {
			d.From.Snapshot, d.From.AsOf, d.Files = "", time.Time{}, nil
			d.Problems = []core.Problem{{Code: core.ProbUnreachable}}
		}
		must(t, w.a.record(core.Evidence{Drill: &d}))
	}
	add(bad, core.ResMismatch, false)
	add(ok1, core.ResOK, false)
	if !w.a.lastFailed(w.item, w.office()) {
		t.Fatal("더 옛 사본의 성공이 실패를 지웠다")
	}
	add(bad, core.ResFailed, true) // 디스크에 닿지 않아 실패
	add(ok1, core.ResOK, false)
	if !w.a.lastFailed(w.item, w.office()) {
		t.Error("더 새 사본의 실패를 잊었다")
	}
}

// 받는 칸의 엔진이 저장소를 연 바로 뒤에 보관하는 폴더가 통째로 지워져도 시험은 곧 끝나고, 뒤의 일이 막히지 않는다. 시연을 이어서 돌리다가 찾았다.
func TestStoreWipedWhileFetching(t *testing.T) {
	w := newWorld(t)
	w.ok(w.a.Backup(w.item))
	j := w.a.Drill(w.item, w.office(), "")
	for end := time.Now().Add(time.Minute); ; time.Sleep(time.Millisecond) {
		if l, _ := filepath.Glob(filepath.Join(w.dir, "work", "room-*", "engine", "engine-*", "cache", "kopia.repository")); len(l) > 0 {
			break
		} else if time.Now().After(end) {
			t.Fatal("받기가 시작되지 않는다")
		}
	}
	s, err := w.a.store("")
	must(t, err)
	must(t, os.RemoveAll(s.Path)) // 이때 지우면 엔진은 실패하지 않고 목록 읽기만 되풀이한다
	t0 := time.Now()
	limit, stop := context.WithTimeout(ctx, 90*time.Second)
	defer stop()
	d, err := w.a.Wait(limit, j.ID)
	must(t, err)
	if limit.Err() != nil {
		t.Fatal("90초가 지나도 끝나지 않는다")
	}
	t.Logf("%s 뒤에 끝남: %s", time.Since(t0).Round(time.Second), d.Error)
	if d.Error == "" {
		t.Fatal("지워진 저장소에서 되살렸다고 한다")
	}
	if w.cell().Color == "green" {
		t.Fatal("지워졌는데 초록이다")
	}
}
