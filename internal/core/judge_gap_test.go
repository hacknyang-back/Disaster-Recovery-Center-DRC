package core

import (
	"strings"
	"testing"
	"time"
)

// 발행 전에 "거짓 초록을 찾아라"라고 시킨 점검이 찾아낸 길들이다. 하나하나가 정말로 초록이 나왔던 것이다.

func (w *world) must(t *testing.T, item, store string, want State, code string) {
	t.Helper()
	c := w.cell(item, store)
	if c.State != want || code != "" && c.Reasons[0].Code != code {
		t.Errorf("%s(%s)이어야 하는데 %s %+v", want, code, c.State, c.Reasons)
	}
}

// again 은 있던 시험을 조금 고쳐 한 번 더 한 것이다.
func (w *world) again(id string, change func(d *Drill)) *Drill {
	d := *w.find(id).Drill
	f := *d.Files
	d.ID, d.Files = NewID("d"), &f
	change(&d)
	return w.drill(d)
}

func newest(w *world, snap string, at time.Time) {
	folder := w.t.Items[1].Scope
	w.run(Run{ID: "r_" + snap, Item: "i_up", Job: "backup", Store: "s_nas", Start: at, End: at.Add(time.Minute), AsOf: at, Snapshot: snap, Result: ResOK, Scope: &folder})
}

func TestOldCopyDoesNotHideANewFailure(t *testing.T) {
	w := green()
	at := t0.Add(time.Hour)
	w.now = at.Add(time.Hour)
	newest(w, "up2", at)
	bad := func(d *Drill) {
		d.From.Snapshot, d.From.AsOf, d.Start, d.End, d.Result = "up2", at, at.Add(time.Minute), at.Add(2*time.Minute), ResMismatch
		*d.Files = FileCompare{Total: 100, HashEqual: 10, Mismatch: 88, Volatile: 2}
	}
	later := func(d *Drill) { d.Start, d.End = at.Add(3*time.Minute), at.Add(4*time.Minute) }
	w.again("d_up_s_nas", bad)
	w.must(t, "i_up", "s_nas", Fail, ResMismatch)
	w.again("d_up_s_nas", later) // 옛 사본은 잘 되살아난다
	w.must(t, "i_up", "s_nas", Fail, "newer_failed")
	w.again("d_up_s_nas", func(d *Drill) { later(d); d.Files.HashEqual, d.Files.Changing = 97, 1; d.Result = ResPartial })
	w.must(t, "i_up", "s_nas", Fail, "newer_failed")
	w.again("d_up_s_nas", func(d *Drill) {
		later(d)
		d.From.Snapshot, d.From.AsOf, d.Result = "up3", at.Add(time.Minute), ResNotRun
	})
	w.must(t, "i_up", "s_nas", Fail, "newer_failed")
	w.again("d_up_s_nas", func(d *Drill) { later(d); d.From.Snapshot, d.From.AsOf = "up3", at.Add(time.Minute) }) // 더 새 사본이 되살아났다
	w.must(t, "i_up", "s_nas", Proven, "")
}

func TestProofIsTheNewestTestedCopy(t *testing.T) {
	w := green()
	at := t0.Add(time.Hour)
	w.now = at.Add(time.Hour)
	newest(w, "up2", at)
	w.again("d_up_s_nas", func(d *Drill) {
		d.From.Snapshot, d.From.AsOf, d.Start, d.End = "up2", at, at.Add(time.Minute), at.Add(2*time.Minute)
	})
	w.again("d_up_s_nas", func(d *Drill) { d.Start, d.End = at.Add(3*time.Minute), at.Add(4*time.Minute) })
	if c := w.cell("i_up", "s_nas"); c.State != Proven || c.Proven.Snapshot != "up2" || c.Untested != 0 {
		t.Errorf("%+v", c)
	}
	w = green() // 오래된 사본을 오늘 되살려 본 것은 오늘의 자료를 되살린 것이 아니다
	w.find("d_up_s_nas").Drill.From.AsOf = t0.AddDate(0, 0, -100)
	w.must(t, "i_up", "s_nas", Due, "test_old")
}

func TestCopyThatIsNoLongerThere(t *testing.T) {
	w := green()
	w.now = t0.Add(time.Hour)
	c := w.check(Check{Store: "s_nas", What: "present", At: t0, Value: CheckValue{Gone: []string{"up1"}}})
	w.must(t, "i_up", "s_nas", Unknown, "copy_gone")
	if x := w.cell("i_up", "s_nas"); x.Newest != nil {
		t.Error("없는 사본을 가장 새 사본이라고 한다")
	}
	w.must(t, "i_up", "s_far", Proven, "") // 다른 곳의 사본과는 상관없다
	c.Value = CheckValue{Gone: []string{"다른 것"}}
	w.must(t, "i_up", "s_nas", Proven, "")
	c.Value = CheckValue{Gone: []string{"up1"}}
	w.check(Check{Store: "s_nas", What: "present", At: t0, Value: CheckValue{Back: []string{"up1"}}})
	w.must(t, "i_up", "s_nas", Proven, "")
}

func TestStoreOutOfReachIsNotGreen(t *testing.T) {
	gone := []Problem{{Code: ProbUnreachable}}
	w := green()
	w.run(Run{Item: "i_up", Job: "backup", Store: "s_nas", Start: t0, End: t0, Result: ResFailed, Problems: gone})
	w.must(t, "i_up", "s_nas", Due, ProbUnreachable)
	w.run(Run{Item: "i_up", Job: "backup", Store: "s_nas", Start: t0, End: t0, Result: ResInterrupted}) // 끊긴 것이 앞의 것을 가리지 않는다
	w.must(t, "i_up", "s_nas", Due, ProbUnreachable)
	newest(w, "up2", t0)
	w.must(t, "i_up", "s_nas", Proven, "")

	w = green()
	c := w.check(Check{Store: "s_nas", What: "read_part", At: t0, Value: CheckValue{Part: 1, Of: 30, Reason: ProbUnreachable}})
	w.must(t, "i_up", "s_nas", Due, ProbUnreachable)
	c.Value.Reason = "wrong_password"
	w.must(t, "i_up", "s_nas", Fail, "wrong_password")
	newest(w, "up2", t0)
	w.must(t, "i_up", "s_nas", Proven, "")

	w = green() // 읽지 못한 것이 전에 찾은 깨진 묶음을 풀어 주지 않는다
	w.check(Check{Store: "s_nas", What: "read_part", At: t0, Value: CheckValue{Part: 1, Of: 30, Bad: 2}})
	w.check(Check{Store: "s_nas", What: "read_part", At: t0, Value: CheckValue{Part: 1, Of: 30, Reason: ProbUnreachable}})
	w.must(t, "i_up", "s_nas", Fail, "corrupt")
}

func TestWhatTheTestedCopyLeftOut(t *testing.T) {
	w := green()
	r := w.find("r2").Run
	r.Result, r.Problems = ResPartial, []Problem{{Code: ProbUnreadable, Count: 1, Sample: []string{"로그/a.log"}}}
	w.now = t0.Add(time.Hour)
	newest(w, "up2", t0) // 원본에서 그 파일이 사라져 새 백업은 깨끗하다
	w.must(t, "i_up", "s_nas", Partial, ProbUnreadable)
	if s := CopyState(*w.find("d_up_s_nas").Drill, r); s != Partial {
		t.Errorf("사본 목록에서는 %s", s)
	}
	w = green()
	w.find("d_up_s_far").Drill.Files.SkippedDB = 1
	w.must(t, "i_up", "s_far", Partial, ProbSkippedDB)
	w = green()
	w.find("d_up_s_far").Drill.Files.LinksOut = 3
	if a := w.judge().Answer; a.Color != "green" || !strings.Contains(strings.Join(a.Reasons, "|"), "링크 3개") {
		t.Errorf("%+v", a)
	}
}

func TestMissingRecords(t *testing.T) {
	w := green()
	w.check(Check{What: "ledger", At: t0, Value: CheckValue{Reason: GapCut}})
	w.must(t, "i_up", "s_nas", Unknown, "record_gap")
	w.now = t0.Add(time.Hour)
	w.again("d_up_s_nas", func(d *Drill) { d.Start, d.End = t0, t0.Add(time.Minute) })
	w.must(t, "i_up", "s_nas", Proven, "")
	w.must(t, "i_up", "s_far", Unknown, "record_gap")
}

func TestClockWentBack(t *testing.T) {
	w := green()
	d := w.find("d_up_s_nas").Drill // 그때 시계가 20시간 빨랐다
	d.From.AsOf, d.Start, d.End = t0.Add(20*time.Hour), t0.Add(20*time.Hour), t0.Add(20*time.Hour+time.Minute)
	w.find("r2").Run.AsOf = d.From.AsOf
	newest(w, "up2", t0.Add(10*time.Hour))
	w.now = t0.Add(22 * time.Hour)
	if c := w.cell("i_up", "s_nas"); c.State != Proven || c.Untested != 1 {
		t.Errorf("시험한 뒤에 뜬 사본을 세지 않았다: %s %d", c.State, c.Untested)
	}
	w = green()
	w.find("d_up_s_nas").Drill.Seconds.Total = 1e30
	w.must(t, "i_up", "s_nas", Unknown, "bad_record")
}

func TestSecondAuditGaps(t *testing.T) {
	extra := func(w *world) {
		w.check(Check{ID: "cx", Store: "s_nas", What: "present", At: w.now, Value: CheckValue{New: []string{"모르는 사본"}}})
	}
	for name, c := range map[string]struct {
		do   func(w *world)
		want State
		code string
	}{
		"우리가 모르는 사본이 저장소에 있다": {extra, Unknown, "record_gap"},
		"저장소의 자리가 바뀌었다":       {func(w *world) { w.t.Stores[0].Path = "/mnt/other" }, Unknown, "store_moved"},
		"가장 새 사본이 사라졌다": {func(w *world) {
			newest(w, "up2", t0)
			w.check(Check{ID: "cx", Store: "s_nas", What: "present", At: w.now, Value: CheckValue{Gone: []string{"up2"}}})
		}, Due, "newest_gone"},
		"시계가 앞으로 갔을 때의 시험": {func(w *world) {
			w.again("d_up_s_nas", func(d *Drill) { d.Start, d.End = t0.Add(9000*time.Hour), t0.Add(9001*time.Hour) })
		}, Unknown, "clock"},
	} {
		w := green()
		w.must(t, "i_up", "s_nas", Proven, "")
		c.do(w)
		w.must(t, "i_up", "s_nas", c.want, c.code)
		if name == "시계가 앞으로 갔을 때의 시험" || name == "우리가 모르는 사본이 저장소에 있다" { // 다시 되살려 보면 풀린다
			w.again("d_up_s_nas", func(d *Drill) { d.Start, d.End = w.now, w.now })
			w.must(t, "i_up", "s_nas", Proven, "")
		}
	}
	w := green()
	extra(w)
	w.must(t, "i_up", "s_far", Proven, "") // 다른 저장소의 일이다
}

// 같은 사본이 나중에 되살아났으면 풀려야 한다. 전에는 두 시각이 조금 달라 영영 풀리지 않았다.
func TestSameCopyHeals(t *testing.T) {
	w := green()
	w.again("d_up_s_nas", func(d *Drill) {
		d.From.AsOf, d.Result = d.From.AsOf.Add(time.Second), ResMismatch
		*d.Files = FileCompare{Total: 100, HashEqual: 97, Mismatch: 1, Volatile: 2}
	})
	w.must(t, "i_up", "s_nas", Fail, "")
	w.again("d_up_s_nas", func(d *Drill) {})
	w.must(t, "i_up", "s_nas", Proven, "")
}

// 못 센 DB가 하나 있다고, 센 DB의 빈 표까지 모른다고 하지 않는다.
func TestMissingNextToADarkDB(t *testing.T) {
	m := Marks{NoMark: []string{"arch"}, Marks: []Mark{{DBs: []DBSum{{Name: "shop", Tables: []TableSum{{Name: "public.orders"}}}}}}}
	m.Scope.Must = []string{"public.orders", "public.gone"}
	if l := m.Missing(); len(l) != 1 || l[0] != "public.orders" {
		t.Errorf("%v", l)
	}
}
