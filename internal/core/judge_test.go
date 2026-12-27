package core

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2027, 1, 14, 3, 0, 0, 0, time.UTC)

// world 는 모두 초록인 모습이다. 시험은 여기서 하나씩 빼거나 망가뜨린다.
type world struct {
	t   Target
	ev  []Evidence
	now time.Time
}

func (w *world) run(r Run) *Run {
	r.Format, r.Target, r.Seq = FormatRun, w.t.ID, int64(len(w.ev)+1)
	w.ev = append(w.ev, Evidence{Run: &r})
	return &r
}
func (w *world) drill(d Drill) *Drill {
	d.Format, d.Target, d.Seq = FormatDrill, w.t.ID, int64(len(w.ev)+1)
	w.ev = append(w.ev, Evidence{Drill: &d})
	return &d
}
func (w *world) check(c Check) *Check {
	c.Format, c.Target, c.Seq = FormatCheck, w.t.ID, int64(len(w.ev)+1)
	if c.Store == "s_far" && c.Where == "" {
		c.Where = w.t.Stores[1].Where()
	}
	w.ev = append(w.ev, Evidence{Check: &c})
	return &c
}

func green() *world {
	w := &world{now: t0}
	m := Machine{CPUs: 2, MemoryMB: 8000, OS: "linux", Link: "same_machine"}
	folder := Scope{Path: "/srv/upload", Volatile: []string{"logs/*.log"}, Must: []string{"contracts"}}
	db := Scope{}
	w.t = Target{Format: FormatTarget, ID: "t_1", Name: "쇼핑몰 서버", OS: "linux", AlwaysOn: true, PaperID: "p_1",
		Items: []Item{
			{ID: "i_db", Name: "쇼핑몰 DB", Kind: "postgres", Rank: 1, Scope: db, Goal: Goal{RPOMin: 15, RTOMin: 60}, Schedule: Schedule{Full: "daily@02:00", LogEveryMin: 5}, Tests: Tests{9, 92}},
			{ID: "i_up", Name: "첨부 폴더", Kind: "folder", Rank: 2, Scope: folder, Goal: Goal{RPOMin: 1500, RTOMin: 240}, Schedule: Schedule{Full: "daily@02:00"}, Tests: Tests{92, 92}},
		},
		Stores: []Store{{ID: "s_nas", Place: PlaceOffice, Kind: "folder", Path: "/mnt/nas"}, {ID: "s_far", Place: PlaceFar, Kind: "s3", Bucket: "b"}}}
	at := t0.Add(-3 * time.Minute)
	w.run(Run{ID: "r1", Item: "i_db", Job: "backup", Store: "s_nas", Start: at.Add(-time.Minute), End: at, AsOf: at.Add(-time.Minute), Snapshot: "db1", Result: ResOK, Scope: &db})
	w.run(Run{ID: "r2", Item: "i_up", Job: "backup", Store: "s_nas", Start: at.Add(-time.Minute), End: at, AsOf: at.Add(-time.Minute), Snapshot: "up1", Result: ResOK, Scope: &folder})
	w.run(Run{ID: "r3", Job: "copy", Store: "s_far", Start: at, End: at.Add(time.Minute), Result: ResOK, Holds: []SnapRef{{"i_db", "db1", at.Add(-time.Minute), "base"}, {"i_up", "up1", at.Add(-time.Minute), "folder"}}})
	w.check(Check{ID: "c1", Store: "s_far", What: "store_fit", At: at, Value: CheckValue{Lock: "direct", Days: 30}})
	w.check(Check{ID: "c2", Store: "s_far", What: "lock_floor", At: at, Value: CheckValue{OK: true, Floor: t0.Add(25 * 24 * time.Hour), Objects: 10}})
	w.check(Check{ID: "c3", What: "paper", At: at, Value: CheckValue{PaperID: "p_1", Opened: true, Confirmed: true}})
	for i, s := range []string{"s_nas", "s_far"} {
		place := PlaceOffice
		if s == "s_far" {
			place = PlaceFar
		}
		from := func(snap string) From {
			return From{Store: s, Place: place, Where: w.t.Stores[i].Where(), Snapshot: snap, AsOf: at.Add(-time.Minute), OfficeHidden: s == "s_far"}
		}
		w.drill(Drill{ID: "d_db_" + s, Item: "i_db", Kind: "db", Scope: "full", From: from("db1"), Start: at.Add(time.Minute), End: at.Add(2 * time.Minute), Range: db,
			Isolation: Isolation{"none", "denied", true}, Seconds: Seconds{Total: 60}, Machine: m, By: "person", Result: ResOK,
			DB: &DBCompare{Mark: "exact", MarksTried: 3, MarksGot: 1, Reached: true, Tables: 42, ContentEqual: 42, SchemaEqual: true, IndexCheck: "not_needed"}})
		w.drill(Drill{ID: "d_up_" + s, Item: "i_up", Kind: "folder", Scope: "full", From: from("up1"), Start: at.Add(time.Minute), End: at.Add(2 * time.Minute), Range: folder,
			Isolation: Isolation{"not_needed", "denied", true}, Seconds: Seconds{Total: 30}, Machine: m, By: "person", Result: ResOK,
			Files: &FileCompare{Total: 100, HashEqual: 98, Volatile: 2}})
	}
	return w
}

func (w *world) judge() Verdict { return Judge(w.t, w.ev, w.now) }

func (w *world) cell(item, store string) Cell {
	for _, c := range w.judge().Cells {
		if c.Item == item && c.Store == store {
			return c
		}
	}
	panic("칸이 없다")
}

func (w *world) find(id string) Evidence {
	for _, e := range w.ev {
		if e.Drill != nil && e.Drill.ID == id || e.Run != nil && e.Run.ID == id || e.Check != nil && e.Check.ID == id {
			return e
		}
	}
	panic("증거가 없다: " + id)
}

func TestBaselineIsGreen(t *testing.T) {
	v := green().judge()
	if v.Answer.Color != "green" || v.Answer.Word != "예" {
		t.Fatalf("모두 맞는데 초록이 아니다: %+v", v.Answer)
	}
	for _, c := range v.Cells {
		if c.State != Proven || c.Proven == nil || c.Proven.Snapshot == "" || c.Proven.Store != c.Store || c.Proven.TestedAt.IsZero() {
			t.Fatalf("초록에 근거가 없다: %+v", c)
		}
		if !strings.Contains(c.Word, "사본") || !strings.Contains(c.Word, "되살려 봤음") {
			t.Fatalf("어느 사본을 언제 되살렸는지 안 적혔다: %q", c.Word)
		}
	}
	if d := green().cell("i_up", "s_far").Declared; len(d) == 0 || !strings.Contains(d[0], "늘 바뀌는 파일 2개") {
		t.Fatalf("미리 정해 둔 것이 초록에 함께 안 보인다: %v", d)
	}
}

// breakers 는 하나만으로도 첫 화면의 초록이 사라져야 하는 일들이다. want는 다른 장소 칸의 상태, 비었으면 답만 본다.
var breakers = []struct {
	name string
	want State
	item string
	do   func(w *world)
}{
	{"전체 시험이 없다", Unknown, "i_up", func(w *world) { w.drop("d_up_s_far") }},
	{"사무실 시험만 있다", Unknown, "i_db", func(w *world) { w.drop("d_db_s_far") }},
	{"작은 시험뿐이다", Unknown, "i_up", func(w *world) { w.find("d_up_s_far").Drill.Scope = "sample" }},
	{"비교 못 한 파일 하나", Partial, "i_up", func(w *world) { f := w.find("d_up_s_far").Drill.Files; f.HashEqual--; f.Changing++ }},
	{"100만 개 가운데 하나를 못 읽음", Partial, "i_up", func(w *world) {
		*w.find("d_up_s_far").Drill.Files = FileCompare{Total: 1_000_000, HashEqual: 999_999, Unreadable: 1}
	}},
	{"크기만 비교", Partial, "i_up", func(w *world) { f := w.find("d_up_s_far").Drill.Files; f.HashEqual--; f.SizeOnly++ }},
	{"특수 파일 하나", Partial, "i_up", func(w *world) { f := w.find("d_up_s_far").Drill.Files; f.HashEqual--; f.Special++ }},
	{"기록표에 없던 파일", Partial, "i_up", func(w *world) { w.find("d_up_s_far").Drill.Files.Extra++ }},
	{"다른 파일 하나인데 ok라고 적힘", Fail, "i_up", func(w *world) { f := w.find("d_up_s_far").Drill.Files; f.HashEqual--; f.Mismatch++ }},
	{"없는 파일 하나인데 ok라고 적힘", Fail, "i_up", func(w *world) { f := w.find("d_up_s_far").Drill.Files; f.HashEqual--; f.Missing++ }},
	{"수가 안 맞음", Unknown, "i_up", func(w *world) { w.find("d_up_s_far").Drill.Files.Total++ }},
	{"아무것도 비교 안 함", Unknown, "i_up", func(w *world) { *w.find("d_up_s_far").Drill.Files = FileCompare{} }},
	{"모두 늘 바뀌는 파일", Unknown, "i_up", func(w *world) { *w.find("d_up_s_far").Drill.Files = FileCompare{Total: 5, Volatile: 5} }},
	{"음수로 맞춘 수", Unknown, "i_up", func(w *world) { *w.find("d_up_s_far").Drill.Files = FileCompare{Total: 1, HashEqual: 4, SizeOnly: -3} }},
	{"꼭 있어야 하는 것이 없음", Fail, "i_up", func(w *world) { w.find("d_up_s_far").Drill.Missing = []string{"contracts"} }},
	{"새 사본에 꼭 있어야 하는 것이 없음", Fail, "i_up", func(w *world) {
		w.find("r2").Run.Problems = []Problem{{Code: ProbMustMissing, Count: 1, Sample: []string{"contracts"}}}
	}},
	{"격리를 확인 안 함", Unknown, "i_db", func(w *world) { w.find("d_db_s_far").Drill.Isolation.Proved = false }},
	{"네트워크가 열린 채 DB를 켬", Unknown, "i_db", func(w *world) { w.find("d_db_s_far").Drill.Isolation.Network = "not_needed" }},
	{"운영에 쓸 수 있었음", Unknown, "i_up", func(w *world) { w.find("d_up_s_far").Drill.Isolation.ProdWrite = "allowed" }},
	{"사무실 사본을 안 가림", Unknown, "i_up", func(w *world) { w.find("d_up_s_far").Drill.From.OfficeHidden = false }},
	{"어느 사본인지 모름", Unknown, "i_up", func(w *world) { w.find("d_up_s_far").Drill.From.Snapshot = "" }},
	{"기준점을 하나도 얻지 못함", Partial, "i_db", func(w *world) {
		*w.find("d_db_s_far").Drill.DB = DBCompare{Mark: "none", MarksTried: 20, Reached: true, Tables: 42, SchemaEqual: false, IndexCheck: "not_needed"}
	}},
	{"비교할 수 없는 기준점", Partial, "i_db", func(w *world) { w.find("d_db_s_far").Drill.DB.Mark = "not_comparable" }},
	{"기준점을 못 얻었는데 비교했다고 적힘", Unknown, "i_db", func(w *world) { w.find("d_db_s_far").Drill.DB.MarksGot = 0 }},
	{"부탁한 시각보다 일찍 멈춤", Fail, "i_db", func(w *world) { w.find("d_db_s_far").Drill.DB.Reached = false }},
	{"건수만 비교한 표", Partial, "i_db", func(w *world) { d := w.find("d_db_s_far").Drill.DB; d.ContentEqual--; d.CountOnly++ }},
	{"내용이 다른 표", Fail, "i_db", func(w *world) { d := w.find("d_db_s_far").Drill.DB; d.ContentEqual--; d.Mismatch++ }},
	{"구조가 다름", Fail, "i_db", func(w *world) { w.find("d_db_s_far").Drill.DB.SchemaEqual = false }},
	{"색인을 안 봄", Partial, "i_db", func(w *world) { w.find("d_db_s_far").Drill.DB.IndexCheck = "not_done" }},
	{"시험이 실패함", Fail, "i_db", func(w *world) { w.find("d_db_s_far").Drill.Result = ResFailed }},
	{"시험을 시작 못 함", Unknown, "i_db", func(w *world) { w.find("d_db_s_far").Drill.Result = ResNotRun }},
	{"모르는 결과", Unknown, "i_db", func(w *world) { w.find("d_db_s_far").Drill.Result = "great" }},
	{"시험이 오래됨", Due, "i_up", func(w *world) {
		d := w.find("d_up_s_far").Drill
		d.Start, d.End = d.Start.AddDate(0, 0, -93), d.End.AddDate(0, 0, -93)
	}},
	{"범위를 바꾼 뒤 시험 안 함", Due, "i_up", func(w *world) { w.t.Items[1].Scope.Volatile = nil }},
	{"꼭 있어야 하는 것을 더함", Due, "i_up", func(w *world) { w.t.Items[1].Scope.Must = append(w.t.Items[1].Scope.Must, "invoices") }},
	{"새 사본이 읽지 못한 파일을 가짐", Partial, "i_up", func(w *world) {
		r := w.find("r2").Run
		r.Result, r.Problems = ResPartial, []Problem{{Code: ProbUnreadable, Count: 3, Sample: []string{"회계/마감.xlsx"}}}
	}},
	{"갑자기 많이 바뀜", Due, "i_up", func(w *world) { w.find("r2").Run.SuddenChange = true }},
	{"복사 실패", Fail, "i_up", func(w *world) {
		w.run(Run{ID: "bad", Job: "copy", Store: "s_far", Start: t0, End: t0, Result: ResFailed, Problems: []Problem{{Code: "denied"}}})
	}},
	{"복사가 세 번 끊김", Fail, "i_up", func(w *world) {
		for i := range 3 {
			w.run(Run{ID: fmt.Sprint("x", i), Job: "copy", Store: "s_far", Start: t0, End: t0, Result: ResInterrupted})
		}
	}},
	{"다른 장소의 조각이 깨짐", Fail, "i_up", func(w *world) {
		w.check(Check{ID: "rp", Store: "s_far", What: "read_part", At: t0, Value: CheckValue{Part: 3, Of: 30, Bad: 1}})
	}},
	{"깨진 기록", Unknown, "i_up", func(w *world) { w.ev = append(w.ev, Evidence{Bad: "사슬이 끊겼다"}) }},
	{"빈 증거", Unknown, "i_up", func(w *world) { w.ev = append(w.ev, Evidence{}) }},
	{"다른 컴퓨터의 기록", Unknown, "i_up", func(w *world) { w.find("d_up_s_far").Drill.Target = "t_2" }},
	{"미래의 기록", Unknown, "i_up", func(w *world) { w.find("d_up_s_far").Drill.End = t0.Add(time.Hour) }},
	{"시계가 하루 넘게 틀림", Unknown, "i_up", func(w *world) {
		w.check(Check{ID: "ck", What: "clock", At: t0, Value: CheckValue{SkewSec: -90000}})
	}},
	{"누가 숨긴 뒤 되살려 보지 않음", Unknown, "i_up", func(w *world) {
		w.check(Check{ID: "tp", Store: "s_far", What: "lock_floor", At: t0, Value: CheckValue{OK: true, Objects: 10, Hidden: 9, Touched: t0.Add(-time.Hour), Floor: t0.Add(25 * 24 * time.Hour)}})
	}},
	{"예정한 백업이 안 돎", Due, "i_db", func(w *world) { w.now = t0.Add(time.Hour) }},
	{"목표 RTO 넘김", "", "", func(w *world) { w.find("d_db_s_far").Drill.Seconds.Total = 67 * 60 }},
	{"목표 RPO 넘김", "", "", func(w *world) { w.t.Items[0].Goal.RPOMin = 1; w.t.Items[0].Schedule.LogEveryMin = 5 }},
	{"지킬 수 없는 목표", "", "", func(w *world) { w.t.Items[1].Goal.RPOMin = 60 }},
	{"걸린 시간이 안 적힘", "", "", func(w *world) { w.find("d_db_s_far").Drill.Seconds.Total = 0 }},
	{"종이로 연 적 없음", "", "", func(w *world) { w.find("c3").Check.Value.Opened = false }},
	{"다른 종이로 열었음", "", "", func(w *world) { w.t.PaperID = "p_2" }},
	{"종이가 오래됨", "", "", func(w *world) { w.find("c3").Check.At = t0.AddDate(0, 0, -93) }},
	{"잠금 없음", "", "", func(w *world) { w.find("c1").Check.Value.Lock = "none" }},
	{"잠금을 확인 못 함", "", "", func(w *world) { w.find("c1").Check.Value.Lock = "unknown" }},
	{"잠금 검사가 없음", "", "", func(w *world) { w.drop("c1") }},
	{"잠금이 곧 풀림", "", "", func(w *world) { w.find("c2").Check.Value.Floor = t0.Add(6 * 24 * time.Hour) }},
	{"잠기지 않은 조각", "", "", func(w *world) {
		w.find("c2").Check.Value.Unlocked, w.find("c2").Check.Value.OK = 1, false
	}},
	{"어제는 좋았고 오늘은 안 잠긴 조각이 있음", "", "", func(w *world) {
		w.check(Check{ID: "c9", Store: "s_far", What: "lock_floor", At: t0, Value: CheckValue{Objects: 10, Unlocked: 5, Unextended: 5, Floor: t0.Add(25 * 24 * time.Hour)}})
	}},
	{"어제는 좋았고 오늘은 텅 비었음", "", "", func(w *world) {
		w.check(Check{ID: "c9", Store: "s_far", What: "lock_floor", At: t0})
	}},
	{"저절로 붙는 잠금이 하루뿐", "", "", func(w *world) { w.find("c1").Check.Value.Days = 1 }},
	{"잠금을 확인한 지 오래됨", "", "", func(w *world) { w.find("c1").Check.At = t0.AddDate(0, 0, -61) }},
	{"다른 통에서 확인한 잠금", "", "", func(w *world) { w.find("c1").Check.Where = "s3:옛 통" }},
	{"다른 통에서 늘린 잠금", "", "", func(w *world) { w.find("c2").Check.Where = "s3:옛 통" }},
	{"다른 장소에서 사본이 사라짐", Unknown, "i_up", func(w *world) {
		w.check(Check{ID: "c9", Store: "s_far", What: "lock_floor", At: t0, Value: CheckValue{OK: true, Objects: 10, Gone: []string{"up9"}, Floor: t0.Add(25 * 24 * time.Hour)}})
	}},
	{"다른 장소가 열리지 않음", Unknown, "i_up", func(w *world) {
		w.check(Check{ID: "c9", Store: "s_far", What: "lock_floor", At: t0, Value: CheckValue{OK: true, Objects: 10, Shut: "corrupt", Floor: t0.Add(25 * 24 * time.Hour)}})
	}},
	{"잠금 늘리기가 멈춤", "", "", func(w *world) { w.find("c2").Check.At = t0.Add(-73 * time.Hour) }},
	{"잠금 늘리기 실패뿐", "", "", func(w *world) { w.find("c2").Check.Value.OK = false }},
	{"다른 장소가 없음", "", "", func(w *world) { w.t.Stores = w.t.Stores[:1] }},
	{"지킬 것이 없음", "", "", func(w *world) { w.t.Items = nil }},
}

func (w *world) drop(id string) {
	for i, e := range w.ev {
		if e.Drill != nil && e.Drill.ID == id || e.Run != nil && e.Run.ID == id || e.Check != nil && e.Check.ID == id {
			w.ev = append(w.ev[:i:i], w.ev[i+1:]...)
			return
		}
	}
}

func TestNoFalseGreenSingle(t *testing.T) {
	for _, b := range breakers {
		t.Run(b.name, func(t *testing.T) {
			w := green()
			b.do(w)
			if a := w.judge().Answer; a.Color == "green" {
				t.Fatalf("거짓 초록: %+v", a)
			}
			if b.want != "" {
				if c := w.cell(b.item, "s_far"); c.State != b.want {
					t.Fatalf("상태가 %s이어야 하는데 %s: %+v", b.want, c.State, c.Reasons)
				}
			}
		})
	}
}

// 둘을 함께 망가뜨려도 하나가 다른 하나를 덮어 초록이 되면 안 된다.
func TestNoFalseGreenPairs(t *testing.T) {
	n := 0
	for i, a := range breakers {
		for j, b := range breakers {
			if i == j {
				continue
			}
			w := green()
			func() {
				defer func() { _ = recover() }() // 앞의 것이 증거를 지워 뒤의 것이 고칠 것이 없을 때
				a.do(w)
				b.do(w)
			}()
			if v := w.judge().Answer; v.Color == "green" {
				t.Errorf("거짓 초록: %s + %s", a.name, b.name)
			}
			n++
		}
	}
	t.Logf("%d가지 짝", n)
}

// 증거의 수를 아무렇게나 바꾼다. 초록이면 따로 적은 조건을 모두 채워야 한다.
func TestNoFalseGreenRandom(t *testing.T) {
	r := rand.New(rand.NewSource(20261226))
	greens := 0
	for range 40000 {
		w := green()
		for range 1 + r.Intn(3) {
			e := w.ev[r.Intn(len(w.ev))]
			n := int64(r.Intn(4) - 1)
			switch {
			case e.Drill != nil && e.Drill.Files != nil:
				f := e.Drill.Files
				*[]*int64{&f.Total, &f.HashEqual, &f.SizeOnly, &f.Changing, &f.Unreadable, &f.Special, &f.Volatile, &f.Missing, &f.Mismatch, &f.Extra}[r.Intn(10)] += n
			case e.Drill != nil:
				m := e.Drill.DB
				*[]*int{&m.Tables, &m.ContentEqual, &m.CountOnly, &m.Skipped, &m.Volatile, &m.Mismatch, &m.MarksGot}[r.Intn(7)] += int(n)
				m.Reached = r.Intn(9) != 0
			case e.Run != nil:
				e.Run.Result = []string{ResOK, ResOK, ResFailed, ResInterrupted, ResPartial, "?"}[r.Intn(6)]
				if e.Run.Result == ResPartial {
					e.Run.Problems = []Problem{{Code: ProbUnreadable, Count: 1}}
				}
			case e.Check != nil:
				e.Check.At = e.Check.At.Add(-time.Duration(r.Intn(100*24)) * time.Hour)
			}
		}
		if w.judge().Answer.Color != "green" {
			continue
		}
		greens++
		if why := oracle(w); why != "" {
			b, _ := json.Marshal(w.ev)
			t.Fatalf("거짓 초록: %s\n%s", why, b)
		}
	}
	if greens == 0 || greens > 30000 {
		t.Fatalf("이 시험이 아무것도 가르지 못했다: 초록 %d", greens)
	}
	t.Logf("40000번 가운데 초록 %d번, 모두 조건을 채움", greens)
}

// oracle 은 판정 함수를 보지 않고 따로 쓴 조건이다.
func oracle(w *world) string {
	for _, it := range w.t.Items {
		ok := false
		for _, e := range w.ev {
			d := e.Drill
			if d == nil || d.Item != it.ID || d.From.Place != PlaceFar {
				continue
			}
			if f := d.Files; f != nil {
				ok = f.HashEqual > 0 && f.HashEqual+f.Volatile == f.Total && f.SizeOnly == 0 && f.Changing == 0 && f.Unreadable == 0 && f.Special == 0 && f.Missing == 0 && f.Mismatch == 0 && f.Extra == 0 && f.Volatile >= 0
			}
			if m := d.DB; m != nil {
				ok = m.ContentEqual > 0 && m.ContentEqual+m.Volatile == m.Tables && m.CountOnly == 0 && m.Skipped == 0 && m.Mismatch == 0 && m.Volatile >= 0 && m.Reached && m.MarksGot > 0
			}
		}
		if !ok {
			return it.ID + "의 비교가 모자란다"
		}
	}
	for _, e := range w.ev {
		if e.Run != nil && e.Run.Job == "copy" && e.Run.Result != ResOK {
			return "복사가 실패했다"
		}
		if e.Run != nil && e.Run.Result == "?" && e.Run.Item != "" && e.Run.Job == "copy" {
			return "모르는 결과"
		}
		if c := e.Check; c != nil && c.What == "paper" && w.now.Sub(c.At) > 92*24*time.Hour {
			return "종이가 오래됐다"
		}
		if c := e.Check; c != nil && c.What == "lock_floor" && w.now.Sub(c.At) > 72*time.Hour {
			return "잠금 늘리기가 멈췄다"
		}
	}
	return ""
}

func TestOfficeFailureDoesNotChangeAnswer(t *testing.T) {
	w := green()
	w.run(Run{ID: "gone", Job: "copy", Store: "s_far", Start: t0, End: t0, Result: ResFailed, Problems: []Problem{{Code: ProbSourceMissing}}})
	v := w.judge()
	if v.Answer.Color != "green" {
		t.Fatalf("사무실 사본의 실패가 답을 바꿨다: %+v", v.Answer)
	}
	if c := w.cell("i_db", "s_nas"); c.State != Fail {
		t.Fatalf("사무실 사본이 빨강이 아니다: %s", c.State)
	}
}

func TestBackupSuccessDoesNotClearDrillFailure(t *testing.T) {
	w := green()
	w.find("d_up_s_far").Drill.Result = ResMismatch
	w.run(Run{ID: "later", Item: "i_up", Job: "backup", Store: "s_nas", Start: t0, End: t0, AsOf: t0, Snapshot: "up2", Result: ResOK, Scope: &w.t.Items[1].Scope})
	if c := w.cell("i_up", "s_far"); c.State != Fail {
		t.Fatalf("백업 성공이 시험의 실패를 지웠다: %s", c.State)
	}
}

func TestNewCopyIsNotCoveredByOldDrill(t *testing.T) {
	w := green()
	n := t0.Add(-30 * time.Second)
	w.run(Run{ID: "r9", Item: "i_up", Job: "backup", Store: "s_nas", Start: n, End: n, AsOf: n, Snapshot: "up2", Result: ResOK, Scope: &w.t.Items[1].Scope})
	w.run(Run{ID: "c9", Job: "copy", Store: "s_far", Start: n, End: n, Result: ResOK, Holds: []SnapRef{{"i_up", "up2", n, "folder"}}})
	c := w.cell("i_up", "s_far")
	if c.State != Proven || c.Untested != 1 || c.Proven.Snapshot != "up1" || !strings.Contains(c.Word, "새 사본 1개는 아직 되살려 보지 않음") {
		t.Fatalf("새 사본을 되살려 보지 않았다는 말이 없다: %+v", c)
	}
}

func TestGoalsAreSeparateFromRecovery(t *testing.T) {
	w := green()
	w.find("d_db_s_far").Drill.Seconds.Total = 67 * 60
	v := w.judge()
	if v.Answer.Color != "yellow" || v.Answer.Word != "살릴 수 있지만 목표 시간을 넘깁니다" {
		t.Fatalf("%+v", v.Answer)
	}
	c := w.cell("i_db", "s_far")
	if c.State != Proven || !strings.Contains(c.RTO.Text, "되살리기 성공, 목표 넘김(7분)") {
		t.Fatalf("되살아난 것과 목표를 넘긴 것이 섞였다: %s %q", c.State, c.RTO.Text)
	}
	w = green()
	w.t.Items[0].Goal, w.t.Items[1].Goal = Goal{}, Goal{}
	v = w.judge()
	if v.Answer.Color != "green" || !strings.Contains(strings.Join(v.Answer.Reasons, " "), "목표 미설정") {
		t.Fatalf("목표 미설정이 안 보인다: %+v", v.Answer)
	}
	for _, c := range v.Cells {
		if c.RPO.State != "unset" || c.RTO.State != "unset" || strings.Contains(c.RPO.Text+c.RTO.Text, "지켰") {
			t.Fatalf("정하지 않은 목표를 지켰다고 한다: %+v", c)
		}
	}
}

func TestImpossibleGoalIsSaidEvenAfterSuccess(t *testing.T) {
	w := green()
	w.t.Items[1].Goal.RPOMin = 60 // 백업은 하루 한 번
	c := w.cell("i_up", "s_far")
	if c.RPO.State != "cannot" || !strings.Contains(c.RPO.Text, "이 설정으로는 목표를 지킬 수 없음") || c.RPO.Fix == "" {
		t.Fatalf("%+v", c.RPO)
	}
	if c.OnTime.State != "ok" {
		t.Fatalf("제때 돈 백업을 늦었다고 한다: %+v", c.OnTime)
	}
}

func TestOnTimeAllowance(t *testing.T) {
	w := green()
	r := w.find("r1").Run
	for _, x := range []struct {
		after time.Duration
		late  bool
	}{{4 * time.Minute, false}, {9 * time.Minute, false}, {11 * time.Minute, true}} {
		w.now = r.AsOf.Add(x.after)
		if got := w.cell("i_db", "s_nas").OnTime.State == "late"; got != x.late && w.now.After(r.End) {
			t.Fatalf("%v 뒤: 늦음=%v, 기대=%v", x.after, got, x.late)
		}
	}
}

// 한 번 당하고 되살려 봐서 초록이 된 뒤에, 같은 조각을 또 덮으면 개수는 그대로다. 그래도 초록이 꺼져야 한다.
func TestSecondAttackIsSeen(t *testing.T) {
	w := green()
	hit := func(id string, touched, at time.Time) {
		w.check(Check{ID: id, Store: "s_far", What: "lock_floor", At: at, Value: CheckValue{OK: true, Objects: 10, Second: 9, Touched: touched, Floor: t0.Add(25 * 24 * time.Hour)}})
	}
	hit("a1", t0.Add(-100*time.Second), t0.Add(-90*time.Second))
	for _, id := range []string{"d_db_s_far", "d_up_s_far"} {
		d := *w.find(id).Drill
		d.ID, d.Start, d.End = id+"2", t0.Add(-80*time.Second), t0.Add(-50*time.Second)
		w.drill(d)
	}
	hit("a2", t0.Add(-100*time.Second), t0.Add(-40*time.Second))
	if c := w.judge().Answer.Color; c != "green" {
		t.Fatalf("그 뒤로 아무 일도 없었는데 %s", c)
	}
	hit("a3", t0.Add(-30*time.Second), t0.Add(-20*time.Second))
	if c := w.judge().Answer.Color; c == "green" {
		t.Fatal("또 덮었는데 초록이다")
	}
}

func TestAttackThenDrillIsGreenWithAlarm(t *testing.T) {
	w := green()
	at := t0.Add(-90 * time.Second)
	w.check(Check{ID: "tp", Store: "s_far", What: "lock_floor", At: at, Value: CheckValue{OK: true, Objects: 10, Hidden: 9, Touched: t0.Add(-time.Hour), Floor: t0.Add(25 * 24 * time.Hour)}})
	if w.judge().Answer.Color != "gray" {
		t.Fatalf("공격 뒤에도 전의 시험으로 답한다: %+v", w.judge().Answer)
	}
	for _, id := range []string{"d_db_s_far", "d_up_s_far"} {
		d := *w.find(id).Drill
		d.ID, d.Start, d.End = id+"2", at.Add(time.Second), at.Add(40*time.Second)
		w.drill(d)
	}
	v := w.judge()
	if v.Answer.Color != "green" || len(v.Alarms) == 0 {
		t.Fatalf("되살렸으면 초록이고 경보는 남아야 한다: %+v %v", v.Answer, v.Alarms)
	}
}

func TestScheduleParsing(t *testing.T) {
	for s, ok := range map[string]bool{"daily@02:00": true, "every@60": true, "manual": true, "": false, "daily@25:00": false, "every@0": false, "hourly": false} {
		if (Schedule{Full: s}).Valid() != ok {
			t.Errorf("%q", s)
		}
	}
	got := Schedule{Full: "daily@02:00"}.NextFull(time.Date(2027, 1, 13, 17, 0, 1, 0, time.UTC)) // 한국 02:00:01
	if !got.Equal(time.Date(2027, 1, 14, 17, 0, 0, 0, time.UTC)) {
		t.Error(got)
	}
}

// 공격 전의 모습으로 연 시험이 근거가 되는 것은, 건드려진 것을 안 뒤에 종이만으로 했고 잠금이 살아 있을 때뿐이다.
func TestOpenedPast(t *testing.T) {
	try := func(by string, tamper, drill time.Duration, floor time.Time) (Verdict, Cell) {
		w := green()
		if tamper >= 0 {
			w.check(Check{ID: "tp", Store: "s_far", What: "lock_floor", At: t0.Add(tamper), Value: CheckValue{OK: true, Objects: 10, Hidden: 9, Touched: t0.Add(-30 * time.Second), Floor: floor}})
		}
		for _, n := range []string{"d_db_s_far", "d_up_s_far"} {
			d := *w.find(n).Drill
			d.ID, d.By, d.From.OpenedAt = n+"2", by, t0.Add(-time.Minute)
			d.Start, d.End = t0.Add(drill), t0.Add(drill+30*time.Second)
			w.drill(d)
		}
		w.now = t0.Add(2 * time.Minute)
		v := Judge(w.t, w.ev, w.now)
		for _, c := range v.Cells {
			if c.Place == PlaceFar {
				return v, c
			}
		}
		return v, Cell{}
	}
	long := t0.Add(25 * 24 * time.Hour)
	v, c := try("disaster", 10*time.Second, 20*time.Second, long)
	if c.State != Proven || !strings.Contains(strings.Join(c.Declared, " "), "열쇠를 바꾸고") || v.Answer.Color == "green" && !strings.Contains(v.Answer.Next.Text, "열쇠") || len(v.Alarms) == 0 {
		t.Errorf("%+v %+v", c, v.Answer)
	}
	for name, f := range map[string]func() (Verdict, Cell){
		"저절로 돈 시험":         func() (Verdict, Cell) { return try("schedule", 10*time.Second, 20*time.Second, long) },
		"건드려지지 않았는데 지난 모습": func() (Verdict, Cell) { return try("disaster", -1, 20*time.Second, long) },
		"알기 전에 한 훈련":       func() (Verdict, Cell) { return try("disaster", 90*time.Second, 20*time.Second, long) },
		"잠금이 곧 풀림":         func() (Verdict, Cell) { return try("disaster", 10*time.Second, 20*time.Second, t0.Add(3*24*time.Hour)) },
	} {
		if v, c := f(); c.State == Proven || v.Answer.Color == "green" {
			t.Errorf("%s: 초록이다 %+v", name, c)
		}
	}
}

// 앞 모습으로 증명한 뒤에 일정표가 망가진 지금 모습을 열어 보다 실패해도 답은 그대로다. 그 밖의 실패는 모두 센다.
func TestWreckAfterProof(t *testing.T) {
	long, soon := t0.Add(25*24*time.Hour), t0.Add(3*24*time.Hour)
	try := func(floor time.Time, past, later func(*Drill)) (Verdict, Cell) {
		w := green()
		w.check(Check{ID: "tp", Store: "s_far", What: "lock_floor", At: t0.Add(10 * time.Second), Value: CheckValue{OK: true, Objects: 10, Hidden: 9, Touched: t0.Add(5 * time.Second), Floor: floor}})
		for _, n := range []string{"d_db_s_far", "d_up_s_far"} {
			d := *w.find(n).Drill
			d.ID, d.By, d.From.OpenedAt = n+"2", "disaster", t0.Add(-time.Minute)
			d.Start, d.End = t0.Add(20*time.Second), t0.Add(50*time.Second)
			if past != nil {
				past(&d)
			}
			w.drill(d)
			x := Drill{ID: n + "3", Item: d.Item, Kind: d.Kind, Scope: "full", By: "person", Start: t0.Add(60 * time.Second), End: t0.Add(61 * time.Second), Result: ResFailed,
				From: From{Store: d.From.Store, Place: d.From.Place, Where: d.From.Where}, Problems: []Problem{{Code: "no_repo"}}}
			if later != nil {
				later(&x)
			}
			w.drill(x)
		}
		w.now = t0.Add(2 * time.Minute)
		v := Judge(w.t, w.ev, w.now)
		for _, c := range v.Cells {
			if c.Place == PlaceFar && c.State != Proven {
				return v, c
			}
		}
		return v, Cell{State: Proven}
	}
	for name, f := range map[string]func(*Drill){"찾지 못함": nil, "표시 파일이 쓰레기": func(d *Drill) { d.Result, d.Problems[0].Code = ResCorrupt, "corrupt" }} {
		if v, c := try(long, nil, f); c.State != Proven || len(v.Alarms) == 0 {
			t.Errorf("%s: 증명한 것이 덮인다 %+v", name, c)
		}
	}
	for name, f := range map[string]func() (Verdict, Cell){
		"열쇠가 거절됨": func() (Verdict, Cell) { return try(long, nil, func(d *Drill) { d.Problems[0].Code = "denied" }) },
		"닿지 않음":   func() (Verdict, Cell) { return try(long, nil, func(d *Drill) { d.Problems[0].Code = ProbUnreachable }) },
		"열렸는데 깨짐": func() (Verdict, Cell) {
			return try(long, nil, func(d *Drill) { d.From.Snapshot, d.Problems[0].Code = "k9", "corrupt" })
		},
		"앞 모습도 이제 안 열림": func() (Verdict, Cell) {
			return try(long, nil, func(d *Drill) { d.By, d.From.OpenedAt = "disaster", t0.Add(-time.Minute) })
		},
		"사람이 연 앞 모습이 안 열림": func() (Verdict, Cell) {
			return try(long, nil, func(d *Drill) { d.From.OpenedAt = t0.Add(-time.Minute) })
		},
		"잠금이 곧 풀림":       func() (Verdict, Cell) { return try(soon, nil, nil) },
		"훈련이 실패했음":       func() (Verdict, Cell) { return try(long, func(d *Drill) { d.Result = ResFailed }, nil) },
		"알기 전에 한 훈련":     func() (Verdict, Cell) { return try(long, func(d *Drill) { d.Start = t0 }, nil) },
		"종이로 한 것이 아님":    func() (Verdict, Cell) { return try(long, func(d *Drill) { d.By = "schedule" }, nil) },
		"훈련은 다른 자리에서 했음": func() (Verdict, Cell) { return try(long, func(d *Drill) { d.From.Where = "s3:other/x/" }, nil) },
	} {
		if v, c := f(); c.State == Proven || v.Answer.Color == "green" {
			t.Errorf("%s: 초록이다", name)
		}
	}
}

// after 는 건드려진 것을 안 저장소에, 시험을 차례로 하나씩 더하고 판정한다. 시험은 항목마다 똑같이 넣는다.
func afterTamper(tune func(w *world), drills ...func(*Drill)) (Verdict, Cell) {
	w := green()
	w.check(Check{ID: "tp", Store: "s_far", What: "lock_floor", At: t0.Add(10 * time.Second), Value: CheckValue{OK: true, Objects: 10, Hidden: 9, Touched: t0.Add(5 * time.Second), Floor: t0.Add(25 * 24 * time.Hour)}})
	for _, n := range []string{"d_db_s_far", "d_up_s_far"} {
		for i, f := range drills {
			d := *w.find(n).Drill
			d.ID, d.By, d.From.OpenedAt = fmt.Sprintf("%s_%d", n, i), "disaster", t0.Add(-time.Minute)
			d.Start, d.End = t0.Add(time.Duration(20+i*10)*time.Second), t0.Add(time.Duration(25+i*10)*time.Second)
			if f != nil {
				f(&d)
			}
			w.drill(d)
		}
	}
	w.now = t0.Add(5 * time.Minute)
	if tune != nil {
		tune(w)
	}
	v := Judge(w.t, w.ev, w.now)
	for _, c := range v.Cells {
		if c.Place == PlaceFar {
			return v, c
		}
	}
	return v, Cell{}
}

func wreck(d *Drill) {
	*d = Drill{ID: d.ID, Item: d.Item, Kind: d.Kind, Scope: "full", By: "schedule", Start: d.Start, End: d.End, Result: ResFailed, From: From{Store: d.From.Store, Place: d.From.Place, Where: d.From.Where}, Problems: []Problem{{Code: "no_repo"}}}
}
func today(d *Drill)  { d.By, d.From.OpenedAt = "schedule", time.Time{} }
func broken(d *Drill) { d.Result = ResInterrupted }

// 저장소를 고쳐 지금 모습이 다시 열린 뒤에 난 실패는 새 사실이다. 앞의 훈련이 덮어 주면 거짓 초록이다.
func TestNewFailureAfterRepair(t *testing.T) {
	if v, c := afterTamper(nil, nil, wreck); c.State != Proven || v.Answer.Color != "green" {
		t.Fatalf("훈련으로 증명한 뒤의 아는 실패다: %+v %+v", c, v.Answer)
	}
	if v, c := afterTamper(nil, nil, today, wreck); c.State != Fail || v.Answer.Color != "red" {
		t.Errorf("고친 뒤에 새로 난 실패를 넘긴다: %+v", c)
	}
	if v, c := afterTamper(nil, nil, broken, wreck); c.State != Proven || v.Answer.Color != "green" {
		t.Errorf("끊긴 훈련 하나로 증명한 것이 사라진다: %+v", c)
	}
}

// 잠금을 더는 모르게 된 것이 새로 안 사실의 전부면, 답은 "아니요"가 아니라 노랑이다.
func TestLockLostAfterProof(t *testing.T) {
	v, c := afterTamper(func(w *world) { w.now = t0.Add(4 * 24 * time.Hour) }, nil, wreck)
	if c.State == Proven || c.State == Fail || v.Answer.Color == "green" {
		t.Errorf("%+v %+v", c, v.Answer)
	}
}

// 시계가 앞서 있던 때의 시험은, 그 시각이 지나도 나중에 안 공격을 덮지 못한다.
func TestFastClockDoesNotOutrunTampering(t *testing.T) {
	w := green()
	for _, n := range []string{"d_db_s_far", "d_up_s_far"} {
		d := *w.find(n).Drill
		d.ID, d.Start, d.End = n+"_fast", t0.Add(2*time.Hour), t0.Add(2*time.Hour+time.Minute)
		w.drill(d)
	}
	w.check(Check{ID: "tp", Store: "s_far", What: "lock_floor", At: t0.Add(10 * time.Second), Value: CheckValue{OK: true, Objects: 10, Hidden: 9, Touched: t0.Add(5 * time.Second), Floor: t0.Add(25 * 24 * time.Hour)}})
	w.now = t0.Add(3 * time.Hour)
	v := Judge(w.t, w.ev, w.now)
	for _, c := range v.Cells {
		if c.Place == PlaceFar && c.State == Proven {
			t.Errorf("건드려지기 전에 한 시험으로 초록이다: %+v", c)
		}
	}
}

// 건드려진 뒤 더 앞의 사본으로 훈련에 성공했으면 그것이 근거다. 잃는 시간도 되살려 본 그 사본으로 센다.
func TestOlderCopyAfterTampering(t *testing.T) {
	old := func(d *Drill) { d.From.Snapshot, d.From.AsOf = "k_old", t0.Add(-10*time.Hour) }
	_, c := afterTamper(func(w *world) {
		for i := range w.t.Items {
			w.t.Items[i].Goal.RPOMin = 180
		}
	}, old, wreck)
	if slices.ContainsFunc(c.Reasons, func(r Reason) bool { return r.Code == "tampered" }) {
		t.Errorf("훈련을 했는데 안 했다고 한다: %+v", c.Reasons)
	}
	if c.RPO.State == "met" || !strings.Contains(c.RPO.Text, "10시간") {
		t.Errorf("되살려 보지 않은 사본으로 목표를 지켰다고 한다: %+v", c.RPO)
	}
}

// 걸린 시간을 재지 못한 훈련이, 그 앞 훈련의 "목표 넘김"을 지우지 않는다.
func TestUnmeasuredExerciseKeepsTheOver(t *testing.T) {
	w := green()
	it := w.t.Items[0]
	w.t.Items[0].Goal.RTOMin = 600
	add := func(sec float64) {
		w.check(Check{ID: fmt.Sprint("x", sec), Store: "s_far", What: "exercise", At: w.now, Value: CheckValue{Run: "e_1", Took: []Taken{{Item: it.ID, Seconds: sec}}}})
	}
	rto := func() string {
		for _, c := range Judge(w.t, w.ev, w.now).Cells {
			if c.Place == PlaceFar && c.Item == it.ID {
				return c.RTO.State
			}
		}
		return ""
	}
	if rto() != "met" {
		t.Fatal(rto())
	}
	add(100000)
	add(-5)
	if rto() != "over" {
		t.Error("재지 못한 훈련으로 목표를 지켰다고 한다")
	}
}

// 지금 모습이 다시 열렸다는 것은 그 항목의 시험이 아니어도 안다: 복사가 됐거나, 다른 항목의 시험이 열었다.
func TestRepairSeenElsewhere(t *testing.T) {
	seen := func(add func(w *world)) (Verdict, Cell) {
		return afterTamper(func(w *world) {
			add(w)
			d := *w.find("d_db_s_far_0").Drill
			d.ID, d.Start, d.End = "again", t0.Add(3*time.Minute), t0.Add(3*time.Minute+time.Second)
			wreck(&d)
			w.drill(d)
		}, nil)
	}
	red := func(v Verdict) bool { return v.Answer.Color == "red" }
	if v, _ := seen(func(*world) {}); v.Answer.Color != "green" {
		t.Fatalf("%+v", v.Answer)
	}
	if v, _ := seen(func(w *world) {
		w.run(Run{ID: "c9", Job: "copy", Store: "s_far", Start: t0.Add(time.Minute), End: t0.Add(2 * time.Minute), Result: ResOK})
	}); !red(v) {
		t.Errorf("복사가 된 뒤에 새로 안 열리는데 넘긴다: %+v", v.Answer)
	}
	if v, _ := seen(func(w *world) {
		d := *w.find("d_up_s_far_0").Drill
		d.ID, d.Start, d.End = "up_now", t0.Add(time.Minute), t0.Add(2*time.Minute)
		today(&d)
		w.drill(d)
	}); !red(v) {
		t.Errorf("다른 항목의 시험이 지금 모습을 연 뒤에 새로 안 열리는데 넘긴다: %+v", v.Answer)
	}
}

// 건드려지지 않은 저장소에서 지난 때를 골라 훈련했으면, 건드려졌다고 말하지 않는다.
func TestPastByChoiceIsNotTampering(t *testing.T) {
	w := green()
	d := *w.find("d_db_s_far").Drill
	d.ID, d.By, d.From.OpenedAt, d.Start, d.End = "d_past", "disaster", t0.Add(-time.Minute), t0.Add(time.Second), t0.Add(2*time.Second)
	w.drill(d)
	w.now = t0.Add(time.Minute)
	for _, c := range Judge(w.t, w.ev, w.now).Cells {
		if c.Place == PlaceFar && c.Item == d.Item && (strings.Contains(c.RPO.Text, "건드려진") || !strings.Contains(c.RPO.Text, "지난 모습") || strings.Contains(c.RPO.Fix, "열쇠")) {
			t.Errorf("%+v", c.RPO)
		}
	}
}

// 모르는 사본을 찾은 뒤에 다시 한 시험을, 그 앞에 한 시험이 밀어내지 않는다.
func TestStaleDrillDoesNotReplaceANewOne(t *testing.T) {
	w := green()
	w.check(Check{ID: "ex", Store: "s_far", What: "present", At: t0.Add(time.Second), Value: CheckValue{New: []string{"k_unknown"}}})
	find := func() (c Cell) {
		for _, x := range Judge(w.t, w.ev, w.now).Cells {
			if x.Place == PlaceFar && x.Item == w.t.Items[0].ID {
				c = x
			}
		}
		return
	}
	gap := func(r Reason) bool { return r.Code == "record_gap" }
	w.now = t0.Add(time.Minute)
	if !slices.ContainsFunc(find().Reasons, gap) {
		t.Fatalf("자료가 틀렸다: %+v", find().Reasons)
	}
	for _, e := range w.ev {
		if e.Drill != nil && e.Drill.Item == w.t.Items[0].ID && e.Drill.From.Store == "s_far" {
			d := *e.Drill
			d.ID, d.From.Snapshot, d.From.AsOf, d.Start, d.End = "d_older", "k_older", d.From.AsOf.Add(-time.Hour), t0.Add(2*time.Second), t0.Add(3*time.Second)
			w.drill(d)
			break
		}
	}
	if slices.ContainsFunc(find().Reasons, gap) {
		t.Errorf("다시 되살려 봤는데 안 했다고 한다: %+v", find().Reasons)
	}
}

// 표가 모두 같아도, 명령으로 적힌 기록이나 뒤섞인 시각이 적혀 있으면 초록이 아니다.
func TestDoubtIsNotGreen(t *testing.T) {
	for _, code := range []string{ProbStatement, ProbClockMixed} {
		d := Drill{Kind: "db", Result: ResOK, Problems: []Problem{{Code: code}}}
		if !slices.ContainsFunc(Truth(d), func(r Reason) bool { return r.Code == code && r.State == Partial }) {
			t.Errorf("%s: %+v", code, Truth(d))
		}
	}
}
