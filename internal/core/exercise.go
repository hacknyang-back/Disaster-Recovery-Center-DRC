package core

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// 순서표의 단계가 할 수 있는 일. 명령을 적는 칸은 없다.
const (
	ActTell    = "tell"    // 재해를 알리고 훈련인지 진짜인지 고른다
	ActOpen    = "open"    // 복구 종이로 연다
	ActChoose  = "choose"  // 어느 때의 모습으로 되살릴지 고르고 승인한다
	ActRestore = "restore" // 항목 하나를 되살려 견준다
	ActPerson  = "person"  // 사람이 하는 일
	ActReport  = "report"  // 보고서를 만들고 끝낸다
)

// Plan 은 순서표다. 훈련과 진짜 재해가 같은 것을 쓴다.
type Plan struct {
	Format string `json:"format"`
	Steps  []Step `json:"steps"`
}

type Step struct {
	ID      string   `json:"id"`
	Title   string   `json:"title"`
	Who     string   `json:"who" enum:"person,drc"`
	Action  string   `json:"action" enum:"tell,open,choose,restore,person,report"`
	Item    string   `json:"item,omitempty"`     // restore
	After   []string `json:"after,omitempty"`    // 먼저 끝나야 하는 단계
	GoalMin int      `json:"goal_min,omitempty"` // 0이면 정하지 않음
}

// DefaultPlan 은 지키는 것들로 만든 기본 순서표다. 항목은 순위대로 되살린다.
func DefaultPlan(t Target) Plan {
	p := Plan{Format: FormatPlan}
	add := func(s Step) {
		if n := len(p.Steps); n > 0 {
			s.After = []string{p.Steps[n-1].ID}
		}
		p.Steps = append(p.Steps, s)
	}
	add(Step{ID: "tell", Title: "재해를 알리고 훈련인지 진짜인지 고른다", Who: "person", Action: ActTell, GoalMin: 5})
	add(Step{ID: "open", Title: "복구 종이로 저장소를 연다", Who: "person", Action: ActOpen, GoalMin: 5})
	add(Step{ID: "choose", Title: "되살릴 때를 고르고 승인한다", Who: "person", Action: ActChoose, GoalMin: 5})
	items := slices.Clone(t.Items)
	slices.SortStableFunc(items, func(a, b Item) int { return a.Rank - b.Rank })
	for i, it := range items {
		add(Step{ID: "restore_" + it.ID, Title: fmt.Sprintf("%d순위 되살려 견주기: %.150s", i+1, it.Label()), Who: "drc", Action: ActRestore, Item: it.ID})
	}
	add(Step{ID: "forget", Title: "지워 달라고 한 사람의 목록을 다시 적용한다", Who: "person", Action: ActPerson, GoalMin: 10})
	add(Step{ID: "look", Title: "업무 담당자가 눈으로 본다", Who: "person", Action: ActPerson, GoalMin: 10})
	add(Step{ID: "report", Title: "보고서를 만든다", Who: "drc", Action: ActReport, GoalMin: 1})
	return p
}

// Check 는 순서표가 쓸 수 있는 모양인지 본다. 되살리기는 반드시 종이로 열고 승인한 다음에 온다.
func (p Plan) Check(t Target) error {
	if p.Format != FormatPlan {
		return ErrBadData
	}
	if most := 100 + len(t.Items); len(p.Steps) < 5 || len(p.Steps) > most {
		return fmt.Errorf("순서표의 단계는 5개에서 %d개까지입니다", most)
	}
	at, seen, waits := map[string]int{}, map[string]string{}, p.waits() // 한 번만 나와야 하는 일
	for i, s := range p.Steps {
		if !ValidID(s.ID) || strings.TrimSpace(s.Title) == "" || utf8.RuneCountInString(s.Title) > 200 || s.GoalMin < 0 || s.GoalMin > 60*24*30 {
			return fmt.Errorf("%d번째 단계의 번호, 이름, 목표 시간을 다시 보세요", i+1)
		}
		if _, dup := at[s.ID]; dup {
			return fmt.Errorf("%d번째 단계의 번호가 앞의 것과 같습니다", i+1)
		}
		for _, a := range s.After {
			if _, ok := at[a]; !ok {
				return fmt.Errorf("%d번째 단계가 뒤에 있거나 없는 단계를 기다립니다", i+1)
			}
		}
		key := s.Action
		switch s.Action {
		case ActRestore:
			key += s.Item
			if !slices.ContainsFunc(t.Items, func(it Item) bool { return it.ID == s.Item }) {
				return fmt.Errorf("%d번째 단계가 되살릴 항목이 없습니다", i+1)
			}
			if c, ok := seen[ActChoose]; !ok || !waits[s.ID][c] {
				return fmt.Errorf("%d번째 단계: 되살리기는 되살릴 때를 고르고 승인한 뒤에 와야 합니다", i+1)
			}
		case ActPerson:
			key += s.ID
		case ActTell, ActOpen, ActChoose, ActReport:
		default:
			return fmt.Errorf("%d번째 단계가 모르는 일을 시킵니다", i+1)
		}
		if (s.Who == "drc") != (s.Action == ActRestore || s.Action == ActReport) {
			return fmt.Errorf("%d번째 단계의 맡은 사람이 하는 일과 맞지 않습니다", i+1)
		}
		if seen[key] != "" {
			return fmt.Errorf("%d번째 단계는 앞에서 이미 한 일입니다", i+1)
		}
		at[s.ID], seen[key] = i, s.ID
	}
	n := len(p.Steps)
	if p.Steps[0].Action != ActTell || p.Steps[1].Action != ActOpen || p.Steps[2].Action != ActChoose || p.Steps[n-1].Action != ActReport ||
		!waits[p.Steps[1].ID][p.Steps[0].ID] || !waits[p.Steps[2].ID][p.Steps[1].ID] {
		return errors.New("알리기, 종이로 열기, 때 고르기로 시작하고 보고서로 끝나야 합니다")
	}
	if len(waits[p.Steps[n-1].ID]) != n-1 { // 되살리기가 도는데 보고서가 나오면 안 된다
		return errors.New("보고서는 다른 단계가 모두 끝난 뒤에 만들어야 합니다")
	}
	return nil
}

// waits 는 단계마다, 건너서라도 기다리는 단계들이다. 앞에 있는 단계만 기다릴 수 있으므로 한 번에 채운다.
func (p Plan) waits() map[string]map[string]bool {
	all := map[string]map[string]bool{}
	for _, s := range p.Steps {
		w := map[string]bool{}
		for _, a := range s.After {
			w[a] = true
			maps.Copy(w, all[a])
		}
		all[s.ID] = w
	}
	return all
}

// Lacks 는 순서표에 없는 항목이다. 지킬 것을 더한 뒤 순서표를 고치지 않으면 생긴다.
func (p Plan) Lacks(t Target) (out []string) {
	for _, it := range t.Items {
		if !slices.ContainsFunc(p.Steps, func(s Step) bool { return s.Item == it.ID }) {
			out = append(out, it.ID)
		}
	}
	return
}

// Exercise 는 훈련이나 진짜 재해 한 번의 기록이다. 끝나면 해시를 기록장에 적어, 뒤에 고치면 드러나게 한다.
type Exercise struct {
	Format   string    `json:"format"`
	ID       string    `json:"id"`
	Target   string    `json:"target"`
	Name     string    `json:"name"`
	Real     bool      `json:"real"`           // 훈련이 아니라 진짜 재해
	Since    time.Time `json:"since,omitzero"` // 재해가 난 때. 잃은 시간과 걸린 시간을 여기서부터 센다
	Start    time.Time `json:"start"`
	End      time.Time `json:"end,omitzero"`
	By       string    `json:"by"`
	Machine  Machine   `json:"machine"`
	Store    string    `json:"store,omitempty"`
	Place    string    `json:"place,omitempty"`
	Where    string    `json:"where,omitempty"`
	PaperID  string    `json:"paper_id,omitempty"` // 무엇으로 열었나
	Hints    []Hint    `json:"hints,omitempty"`
	Best     time.Time `json:"best,omitzero"`   // 노아가 권한 때. 비었으면 지금 모습
	Found    []Seen    `json:"found,omitempty"` // 항목마다 가장 새 자료가 보이는 때
	Choice   Choice    `json:"choice"`
	Plan     Plan      `json:"plan"`
	Approved *Approval `json:"approved,omitempty"`
	Steps    []StepLog `json:"steps"`
	Items    []ItemLog `json:"items"`
	Result   string    `json:"result,omitempty" enum:"ok,partial,failed,interrupted"`
}

// Hint 는 되살릴 때를 고르는 데 도움이 되는 사실이다. 고르는 것은 사람이다.
type Hint struct {
	At  time.Time `json:"at,omitzero"` // 비었으면 지금 모습
	Why string    `json:"why"`
}

// Seen 은 항목 하나의 가장 새 자료가 보이는 때다. 도둑이 항목마다 다른 때에 건드렸을 수 있다.
type Seen struct {
	Item string    `json:"item"`
	At   time.Time `json:"at,omitzero"` // 비었으면 지금 모습
}

// Opens 는 항목 하나를 어느 때의 모습으로 여는가다. 노아가 권한 대로면 항목마다 다를 수 있다.
func (e Exercise) Opens(item string) time.Time {
	if e.Choice.Auto {
		for _, s := range e.Found {
			if s.Item == item {
				return s.At
			}
		}
	}
	return e.Choice.At
}

// Choice 는 사람이 고르고 승인하는 것이다.
type Choice struct {
	At   time.Time `json:"at,omitzero"`    // 저장소를 이 시각의 모습으로 연다. 비우면 지금
	DBAt time.Time `json:"db_at,omitzero"` // 진짜 재해: DB를 이 시각까지 되돌린다
	Auto bool      `json:"auto,omitempty"` // 노아가 권한 때 그대로다. 항목마다 Found의 때로 열고, 진짜 재해에서는 되살아나지 않으면 앞선 모습도 찾는다
	Into string    `json:"into,omitempty"` // 진짜 재해: 되살릴 새 폴더
}

type Approval struct {
	Hash string    `json:"hash"`
	At   time.Time `json:"at"`
	By   string    `json:"by"`
}

type StepLog struct {
	ID    string    `json:"id"`
	State string    `json:"state" enum:"waiting,doing,done,failed,skipped"`
	Start time.Time `json:"start,omitzero"`
	End   time.Time `json:"end,omitzero"`
	By    string    `json:"by,omitempty"`
	Note  string    `json:"note,omitempty"`
	Stuck []Hint    `json:"stuck,omitempty"` // 막힌 때와 까닭
}

// ItemLog 는 항목 하나를 되살린 결과다. Drill은 견준 수까지 든 기록이다.
type ItemLog struct {
	Item  string    `json:"item"`
	Name  string    `json:"name"`
	Goal  Goal      `json:"goal"`
	OK    bool      `json:"ok"` // 견준 것이 모두 같다
	Text  string    `json:"text"`
	Ready time.Time `json:"ready,omitzero"` // 이때부터 쓸 수 있다
	Path  string    `json:"path,omitempty"` // 진짜 재해: 되살린 폴더
	Run   string    `json:"run,omitempty"`  // 진짜 재해: DB를 켜는 명령
	Notes []string  `json:"notes,omitempty"`
	Drill *Drill    `json:"drill,omitempty"`
}

// Whole 은 이어서 할 수 있는 기록인지다. 파일이 상했거나 누가 고쳤으면, 단계의 짝이 어긋나 엉뚱한 것을 되살린다.
func (e Exercise) Whole() bool {
	t := Target{}
	for _, s := range e.Plan.Steps { // 그사이 없앤 항목은 되살릴 때 말한다. 여기서는 모양만 본다
		if s.Action == ActRestore {
			t.Items = append(t.Items, Item{ID: s.Item})
		}
	}
	return e.Plan.Check(t) == nil && slices.EqualFunc(e.Plan.Steps, e.Steps, func(s Step, l StepLog) bool { return s.ID == l.ID })
}

// Hash 는 승인이 묶이는 값이다. 순서표, 고른 때, 저장소, 훈련인지 진짜인지 가운데 하나만 달라져도 달라진다.
func (e Exercise) Hash() string {
	b, _ := json.Marshal([]any{e.ID, e.Target, e.Real, e.Since, e.Store, e.Where, e.Best, e.Found, e.Choice, e.Plan})
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Allowed 는 지금 내용 그대로 승인받았는지다.
func (e Exercise) Allowed() bool { return e.Approved != nil && e.Approved.Hash == e.Hash() }

// began 은 시간을 재기 시작하는 때다. 재해가 난 때를 적었으면 그때부터다. 사람이 알아채기까지의 시간도 멈춘 시간이다.
func (e Exercise) began() time.Time {
	if !e.Since.IsZero() && e.Since.Before(e.Start) {
		return e.Since
	}
	return e.Start
}

// Until 은 재해부터 모든 단계가 끝날 때까지다. 되살린 뒤에 사람이 확인한 시간까지다.
func (e Exercise) Until() time.Duration {
	if e.End.IsZero() {
		return 0
	}
	return e.End.Sub(e.began())
}

// Took 은 재해부터 이 항목의 자료가 되살아날 때까지다. 그때까지 사람이 한 단계의 시간도 들어 있다. 그 뒤에 사람이 확인하는 시간은 Until에 있다.
func (e Exercise) Took(l ItemLog) time.Duration {
	if l.Ready.IsZero() {
		return 0
	}
	return l.Ready.Sub(e.began())
}

// RTO 는 걸린 시간을 목표와 견준다. 되살리지 못했으면 지킨 것이 아니다.
func (e Exercise) RTO(l ItemLog) Axis {
	if l.Ready.IsZero() {
		return Axis{"bad", "되살리지 못했습니다", ""}
	}
	return RTOAxis(l.Goal, e.Took(l))
}

// RPO 는 잃은 시간을 목표와 견준다. 되살린 자료의 시각부터 재해가 난 때까지다.
func (e Exercise) RPO(l ItemLog) Axis {
	if l.Drill == nil || l.Drill.From.AsOf.IsZero() || l.Ready.IsZero() {
		return Axis{"unknown", "되살린 자료가 없어 잃은 시간을 모릅니다", ""}
	}
	if e.Since.IsZero() {
		return Axis{"unknown", "재해가 난 때를 적지 않아 잃은 시간을 모릅니다", ""}
	}
	lost := e.Since.Sub(l.Drill.From.AsOf)
	if lost < 0 {
		return Axis{"unknown", "재해가 난 때보다 뒤에 뜬 사본이라 잃은 시간을 셀 수 없습니다. 진짜 재해였다면 이미 망가진 자료일 수 있습니다", ""}
	}
	text := Span(lost)
	if lost < time.Second {
		text = "1초도 안 됨"
	}
	if l.Goal.RPOMin <= 0 {
		return Axis{"unset", "목표 미설정. 잃은 시간 " + text, ""}
	}
	goal := time.Duration(l.Goal.RPOMin) * time.Minute
	if lost > goal {
		return Axis{"over", fmt.Sprintf("목표 넘김(%s): 목표 %s, 잃은 시간 %s", Span(lost-goal), Span(goal), text), ""}
	}
	return Axis{"met", fmt.Sprintf("목표 %s 안: 잃은 시간 %s", Span(goal), text), ""}
}

// NotYet 은 아직 되살리지 않은 항목의 말이다. 훈련을 시작할 때 지키는 것을 모두 이렇게 적어 두어, 되살리지 않은 것이 보고서에서 빠지지 않게 한다.
const NotYet = "아직 되살리지 않았습니다"

// NotInPlan 은 순서표에 없어서 되살리지 않는 항목의 말이다.
const NotInPlan = "순서표에 없어서 되살리지 않았습니다"

// untried 는 순서표에는 있는데 결과가 아예 없는 항목이다.
func (e Exercise) untried() (out []Step) {
	for _, s := range e.Plan.Steps {
		if s.Action == ActRestore && !slices.ContainsFunc(e.Items, func(l ItemLog) bool { return l.Item == s.Item }) {
			out = append(out, s)
		}
	}
	return
}

// Summary 는 끝난 뒤의 한 낱말이다. 하나라도 되살리지 않았거나 견주지 못했으면 "됨"이 아니다.
func (e Exercise) Summary() string {
	back, good, all := 0, 0, len(e.Items)+len(e.untried())
	for _, l := range e.Items {
		if !l.Ready.IsZero() {
			if back++; l.OK {
				good++
			}
		}
	}
	switch {
	case back == 0:
		return ResFailed
	case good < all || slices.ContainsFunc(e.Steps, func(l StepLog) bool { return l.State == "failed" || l.State == "skipped" }):
		return ResPartial
	}
	return ResOK
}

// Headline 은 보고서 맨 위의 한 문장이다.
func (e Exercise) Headline() string {
	var good, bad []string
	from, as, took := map[bool]string{true: "다른 장소의", false: "가까운 곳의"}[e.Place == PlaceFar], time.Time{}, time.Duration(0)
	for _, l := range e.Items {
		if l.Ready.IsZero() || !l.OK {
			bad = append(bad, l.Name)
			continue
		}
		if good = append(good, l.Name); l.Drill != nil && (as.IsZero() || l.Drill.From.AsOf.Before(as)) {
			as = l.Drill.From.AsOf
		}
		took = max(took, e.Took(l))
	}
	for _, s := range e.untried() {
		bad = append(bad, s.Title)
	}
	day := e.Start.In(KST).Format("2006년 1월 2일")
	if len(good) == 0 {
		return fmt.Sprintf("%s, %s 사본으로 되살려 원본과 같다고 확인한 것이 없습니다.", day, from)
	}
	s := fmt.Sprintf("%s, %s %s 사본만으로 되살렸고 원본 기록과 같았습니다(%s). 자료가 되살아나기까지 %s 걸렸습니다.", day, from, Stamp(as), strings.Join(good, ", "), Span(took))
	if len(bad) > 0 {
		s += fmt.Sprintf(" 되살리지 못했거나 같은지 확인하지 못한 것: %s.", strings.Join(bad, ", "))
	}
	return s
}
