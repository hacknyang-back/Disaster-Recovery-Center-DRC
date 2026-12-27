package core

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func planTarget() Target {
	return Target{ID: "t_1", Name: "쇼핑몰", Items: []Item{{ID: "i_up", Name: "첨부", Rank: 2, Kind: "folder"}, {ID: "i_db", Name: "주문 DB", Rank: 1, Kind: "postgres"}}}
}

func TestDefaultPlan(t *testing.T) {
	p := DefaultPlan(planTarget())
	if err := p.Check(planTarget()); err != nil {
		t.Fatal(err)
	}
	if p.Steps[3].Item != "i_db" || p.Steps[4].Item != "i_up" {
		t.Errorf("순위대로가 아니다: %+v", p.Steps)
	}
	if l := p.Lacks(planTarget()); len(l) != 0 {
		t.Errorf("%v", l)
	}
}

// 승인 없이 되살리거나, 차례를 건너뛰거나, 모르는 일을 시키는 순서표는 받지 않는다.
func TestPlanCheck(t *testing.T) {
	for name, spoil := range map[string]func(p *Plan){
		"승인을 기다리지 않는 되살리기":  func(p *Plan) { p.Steps[3].After = []string{"open"} },
		"아무것도 기다리지 않는 되살리기": func(p *Plan) { p.Steps[3].After = nil },
		"종이로 열지 않고 고르기":     func(p *Plan) { p.Steps[2].After = []string{"tell"} },
		"되살리기를 기다리지 않는 보고서": func(p *Plan) { p.Steps[len(p.Steps)-1].After = []string{"choose"} },
		"없는 항목":        func(p *Plan) { p.Steps[3].Item = "i_no" },
		"같은 번호":        func(p *Plan) { p.Steps[4].ID = p.Steps[3].ID },
		"뒤의 단계를 기다림":   func(p *Plan) { p.Steps[3].After = append(p.Steps[3].After, "look") },
		"모르는 일":        func(p *Plan) { p.Steps[5].Action = "rm" },
		"사람이 한다는 되살리기": func(p *Plan) { p.Steps[3].Who = "person" },
		"보고서 없음":       func(p *Plan) { p.Steps = p.Steps[:len(p.Steps)-1] },
		"음수 목표":        func(p *Plan) { p.Steps[0].GoalMin = -1 },
		"이름 없음":        func(p *Plan) { p.Steps[6].Title = " " },
	} {
		p := DefaultPlan(planTarget())
		if spoil(&p); p.Check(planTarget()) == nil {
			t.Errorf("%s: 받았다", name)
		}
	}
}

func done(t *testing.T) Exercise {
	t.Helper()
	at := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	p := DefaultPlan(planTarget())
	e := Exercise{ID: "e_1", Target: "t_1", Since: at, Start: at.Add(3 * time.Minute), Place: PlaceFar, Plan: p}
	for _, s := range p.Steps {
		e.Steps = append(e.Steps, StepLog{ID: s.ID, State: "done"})
	}
	for _, id := range []string{"i_db", "i_up"} {
		e.Items = append(e.Items, ItemLog{Item: id, Name: id, OK: true, Goal: Goal{RPOMin: 15, RTOMin: 10}, Ready: at.Add(9 * time.Minute), Drill: &Drill{Result: ResOK, From: From{AsOf: at.Add(-4 * time.Minute)}}})
	}
	return e
}

// 되살아난 것과 목표를 지킨 것은 따로다. 걸린 시간은 재해가 난 때부터, 사람이 한 일까지 센다.
func TestExerciseAxes(t *testing.T) {
	e := done(t)
	if e.Summary() != ResOK || e.RPO(e.Items[0]).State != "met" || e.RTO(e.Items[0]).State != "met" || e.Took(e.Items[0]) != 9*time.Minute {
		t.Fatalf("%s %+v %+v", e.Summary(), e.RPO(e.Items[0]), e.RTO(e.Items[0]))
	}
	e.Items[0].Ready = e.Since.Add(17 * time.Minute)
	if a := e.RTO(e.Items[0]); a.State != "over" || !strings.Contains(a.Text, "되살리기 성공, 목표 넘김(7분)") {
		t.Errorf("%+v", a)
	}
	if e.Items[0].Drill.From.AsOf = e.Since.Add(-time.Hour); e.RPO(e.Items[0]).State != "over" {
		t.Errorf("%+v", e.RPO(e.Items[0]))
	}
	if e.Items[0].Goal = (Goal{}); e.RPO(e.Items[0]).State != "unset" || e.RTO(e.Items[0]).State != "unset" {
		t.Error("정하지 않은 목표를 지켰다고 한다")
	}
	e.Since = time.Time{}
	if e.RPO(e.Items[0]).State != "unknown" {
		t.Error("재해가 난 때를 모르는데 잃은 시간을 말한다")
	}
}

// 하나라도 모자라면 "됨"이 아니다.
func TestExerciseSummary(t *testing.T) {
	for name, c := range map[string]struct {
		spoil func(e *Exercise)
		want  string
	}{
		"하나를 견주지 못함": {func(e *Exercise) { e.Items[1].OK = false }, ResPartial},
		"하나를 안 되살림":  {func(e *Exercise) { e.Items = e.Items[:1] }, ResPartial},
		"단계를 건너뜀":    {func(e *Exercise) { e.Steps[6].State = "skipped" }, ResPartial},
		"둘 다 실패": {func(e *Exercise) {
			for i := range e.Items {
				e.Items[i].OK, e.Items[i].Ready = false, time.Time{}
			}
		}, ResFailed},
		"아무것도 없음": {func(e *Exercise) { e.Items = nil }, ResFailed},
	} {
		e := done(t)
		if c.spoil(&e); e.Summary() != c.want {
			t.Errorf("%s: %s, 바랐던 것 %s", name, e.Summary(), c.want)
		}
		if h := e.Headline(); c.want == ResFailed && !strings.Contains(h, "없습니다") {
			t.Errorf("%s: %s", name, h)
		}
	}
}

// 승인은 그때 보인 내용에 묶인다.
func TestApprovalIsBound(t *testing.T) {
	for name, change := range map[string]func(e *Exercise){
		"고른 때":    func(e *Exercise) { e.Choice.At = e.Start },
		"자리":      func(e *Exercise) { e.Choice.Into = "/tmp/x" },
		"진짜인지":    func(e *Exercise) { e.Real = true },
		"재해가 난 때": func(e *Exercise) { e.Since = e.Since.Add(-time.Hour) },
		"권한 때":    func(e *Exercise) { e.Best = e.Start },
		"항목마다의 때": func(e *Exercise) { e.Found = []Seen{{Item: "i_db", At: e.Start}} },
		"저장소":     func(e *Exercise) { e.Where = "s3:x/y/z" },
		"단계 이름":   func(e *Exercise) { e.Plan.Steps[5].Title = "아무것도 안 함" },
		"단계 빼기":   func(e *Exercise) { e.Plan.Steps = e.Plan.Steps[:6] },
	} {
		e := done(t)
		if e.Allowed() {
			t.Fatal("승인이 없는데 된다")
		}
		e.Approved = &Approval{Hash: e.Hash()}
		if !e.Allowed() {
			t.Fatal("승인했는데 안 된다")
		}
		if change(&e); e.Allowed() {
			t.Errorf("%s이(가) 바뀌었는데 전의 승인이 통한다", name)
		}
	}
}

// 단계가 앞의 것을 모두 기다리게 적으면, 하나마다 두 배씩 느려졌다.
func TestPlanCheckIsQuick(t *testing.T) {
	p := DefaultPlan(planTarget())
	last := p.Steps[len(p.Steps)-1]
	p.Steps = p.Steps[:len(p.Steps)-1]
	var all []string
	for _, s := range p.Steps {
		all = append(all, s.ID)
	}
	for i := len(p.Steps); i < 99; i++ {
		s := Step{ID: fmt.Sprintf("p%d", i), Title: "사람의 일", Who: "person", Action: ActPerson, After: slices.Clone(all)}
		p.Steps, all = append(p.Steps, s), append(all, s.ID)
	}
	last.After = all
	p.Steps = append(p.Steps, last)
	t0 := time.Now()
	if err := p.Check(planTarget()); err != nil || time.Since(t0) > 5*time.Second {
		t.Fatalf("%s %v", time.Since(t0), err)
	}
}

func TestWholeExercise(t *testing.T) {
	if e := done(t); !e.Whole() {
		t.Fatal("멀쩡한 기록을 잇지 않는다")
	}
	for name, spoil := range map[string]func(e *Exercise){
		"번호가 어긋남": func(e *Exercise) { e.Steps[3].ID, e.Steps[4].ID = e.Steps[4].ID, e.Steps[3].ID },
		"단계가 모자람": func(e *Exercise) { e.Steps = e.Steps[:3] },
		"고르기가 없음": func(e *Exercise) {
			e.Plan.Steps = slices.Delete(e.Plan.Steps, 2, 3)
			e.Steps = slices.Delete(e.Steps, 2, 3)
		},
	} {
		e := done(t)
		e.Plan.Steps = slices.Clone(e.Plan.Steps)
		if spoil(&e); e.Whole() {
			t.Errorf("%s: 상한 기록을 잇는다", name)
		}
	}
}

// 재해가 난 뒤에 뜬 사본은 잃은 시간이 0인 것이 아니다. 망가진 뒤의 백업이 바로 이 모양이다.
func TestCopyAfterTheDisaster(t *testing.T) {
	e := done(t)
	e.Items[0].Drill.From.AsOf = e.Since.Add(time.Hour)
	if a := e.RPO(e.Items[0]); a.State != "unknown" || !strings.Contains(a.Text, "망가진 자료") {
		t.Errorf("%+v", a)
	}
}

// 되살리지 않은 것은 순서표에 없던 것도, 결과가 아예 없는 것도 한 줄 요약에 나온다.
func TestHeadlineNamesWhatIsLeft(t *testing.T) {
	e := done(t)
	e.Items = append(e.Items, ItemLog{Item: "i_new", Name: "새 폴더", Text: NotInPlan})
	if e.Summary() != ResPartial || !strings.Contains(e.Headline(), "새 폴더") {
		t.Errorf("%s %s", e.Summary(), e.Headline())
	}
	e = done(t)
	e.Items = e.Items[:1]
	if !strings.Contains(e.Headline(), e.Plan.Steps[4].Title) {
		t.Error(e.Headline())
	}
}

// 기본 순서표는 이름이 길어도, 항목이 많아도 제 규칙을 지킨다. 아니면 하던 훈련이 다시 켤 때 사라진다.
func TestDefaultPlanAlwaysPasses(t *testing.T) {
	long := planTarget()
	long.Items[0].Name = strings.Repeat("가", 240)
	many := planTarget()
	for i := range 150 {
		many.Items = append(many.Items, Item{ID: fmt.Sprintf("i_%d", i), Name: "폴더"})
	}
	for name, x := range map[string]Target{"긴 이름": long, "많은 항목": many} {
		if err := DefaultPlan(x).Check(x); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
