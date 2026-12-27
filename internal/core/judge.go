package core

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
)

// State 는 "되살아나는가"만 말한다. 목표를 지켰는지는 GoalAxis가 따로 말한다.
type State string

const (
	Fail    State = "fail"    // 빨강: 실패
	Unknown State = "unknown" // 회색: 모름
	Partial State = "partial" // 노랑: 일부만
	Due     State = "due"     // 노랑: 다시 볼 때
	Proven  State = "proven"  // 초록: 되살려 봤음
)

var rank = map[State]int{Fail: 0, Unknown: 1, Partial: 2, Due: 3, Proven: 4}

// Color 는 상태의 색이다. 색은 언제나 낱말과 함께 쓴다.
func (s State) Color() string {
	switch s {
	case Proven:
		return "green"
	case Partial, Due:
		return "yellow"
	case Fail:
		return "red"
	}
	return "gray"
}

// Reason 은 까닭 하나다. Code는 시험과 화면이, Text는 사람이 읽는다.
type Reason struct {
	State State    `json:"state"`
	Code  string   `json:"code"`
	Text  string   `json:"text"`
	Names []string `json:"names,omitempty"`
}

// Axis 는 따로따로 보이는 여섯 가지 가운데 하나다(DESIGN 3.8).
type Axis struct {
	State string `json:"state"` // ok, late, bad, unknown, unset, over, cannot, met, none
	Text  string `json:"text"`
	Fix   string `json:"fix,omitempty"`
}

// ProvenBy 는 초록에 늘 붙는 근거다. 어느 저장소의 어느 사본을 언제.
type ProvenBy struct {
	Drill    string    `json:"drill"`
	Store    string    `json:"store"`
	Snapshot string    `json:"snapshot"`
	AsOf     time.Time `json:"as_of"`
	TestedAt time.Time `json:"tested_at"`
	Seconds  float64   `json:"seconds"`
}

// Cell 은 항목 하나와 저장소 하나의 짝이다.
type Cell struct {
	Item     string    `json:"item"`
	Store    string    `json:"store"`
	Place    string    `json:"place"`
	State    State     `json:"state"`
	Color    string    `json:"color"`
	Word     string    `json:"word"`
	Reasons  []Reason  `json:"reasons"`
	Proven   *ProvenBy `json:"proven,omitempty"`
	Newest   *SnapRef  `json:"newest,omitempty"`
	Untested int       `json:"untested"`           // 되살려 본 사본보다 새 사본의 수
	Declared []string  `json:"declared,omitempty"` // 사람이 미리 정해 두어 비교하지 않은 것. 초록이어도 늘 보인다
	OnTime   Axis      `json:"on_time"`
	RPO      Axis      `json:"rpo"`
	RTO      Axis      `json:"rto"`
}

type Answer struct {
	Color   string   `json:"color"`
	Code    string   `json:"code"`
	Word    string   `json:"word"`
	Reasons []string `json:"reasons"`
	Next    Action   `json:"next"`
}

// Action 은 지금 할 일 하나다.
type Action struct {
	Code  string `json:"code"`
	Text  string `json:"text"`
	Item  string `json:"item,omitempty"`
	Store string `json:"store,omitempty"`
}

type Verdict struct {
	At     time.Time       `json:"at"`
	Answer Answer          `json:"answer"`
	Cells  []Cell          `json:"cells"`
	Locks  map[string]Axis `json:"locks"`
	Paper  Axis            `json:"paper"`
	Alarms []Reason        `json:"alarms,omitempty"`
}

const (
	paperDays     = 92
	lockFloorDays = 7
	LockAtLeast   = 20              // 새로 올린 것에 저절로 붙는 잠금은 적어도 이만큼이어야 한다. 잠금 지기는 하루에 한 번 돈다
	fitDays       = 60              // 달마다 하는 검사가 이만큼 안 되면 믿지 않는다
	strikes       = 3               // 끊김과 닿지 않음은 연속 세 번이면 빨강
	minAllowance  = 5 * time.Minute // 제때 돌았나를 볼 때의 가장 작은 여유
	futureSlack   = 5 * time.Minute
)

// Judge 는 대상과 증거와 지금 시각만 보고 답한다. 같은 입력이면 언제나 같은 답이 나온다.
func Judge(t Target, evs []Evidence, now time.Time) Verdict {
	b := book{t: t, now: now}
	b.read(evs)
	v := Verdict{At: now, Locks: map[string]Axis{}, Alarms: b.alarms}
	for _, s := range t.Stores {
		if s.Place == PlaceFar {
			v.Locks[s.ID] = b.lock(s)
			if t, _ := b.tampered(s.ID); !t.IsZero() {
				v.Alarms = append(v.Alarms, Reason{Fail, "tampered", "누가 다른 장소의 저장소를 건드렸습니다(덮기, 숨기기, 지우기, 낯선 조각 올리기 가운데 하나). 열쇠를 바꾸세요", nil})
			}
		}
	}
	for _, it := range t.Items {
		for _, s := range t.Stores {
			v.Cells = append(v.Cells, b.cell(it, s))
		}
	}
	v.Paper = b.paper()
	v.Answer = b.answer(v)
	return v
}

// book 은 증거를 종류별로 나눠 둔 것이다. 차례는 기록장의 차례를 그대로 지킨다.
type book struct {
	t      Target
	now    time.Time
	runs   []Run
	drills []Drill
	checks []Check
	broken []Reason // 하나라도 있으면 아무것도 초록이 될 수 없다
	alarms []Reason
	gap    int64                      // 기록이 빠진 것을 안 자리. 이보다 앞의 시험은 믿지 않는다
	gone   map[string]map[string]bool // 저장소 → 있다고 알던 사본 가운데 지금 없는 것
	extra  map[string]int64           // 저장소 → 우리가 모르는 사본을 본 자리. 이보다 앞의 시험은 믿지 않는다
	future int64                      // 지금보다 뒤의 시각이 적힌 마지막 기록의 자리
}

func (b *book) read(evs []Evidence) {
	evs = b.sane(evs)
	for _, e := range evs {
		switch {
		case e.Bad != "" || (e.Run == nil && e.Drill == nil && e.Check == nil):
			b.broken = append(b.broken, Reason{Unknown, "bad_record", "읽을 수 없는 기록이 있습니다: " + e.Bad, nil})
		case e.Run != nil:
			if e.Run.Target != b.t.ID {
				b.broken = append(b.broken, Reason{Unknown, "bad_record", "다른 컴퓨터의 기록이 섞여 있습니다", nil})
				continue
			}
			b.runs = append(b.runs, *e.Run)
		case e.Drill != nil:
			if e.Drill.Target != b.t.ID {
				b.broken = append(b.broken, Reason{Unknown, "bad_record", "다른 컴퓨터의 기록이 섞여 있습니다", nil})
				continue
			}
			b.drills = append(b.drills, *e.Drill)
		case e.Check != nil:
			if e.Check.Target != b.t.ID {
				b.broken = append(b.broken, Reason{Unknown, "bad_record", "다른 컴퓨터의 기록이 섞여 있습니다", nil})
				continue
			}
			b.checks = append(b.checks, *e.Check)
			switch c := e.Check; c.What {
			case "ledger":
				b.gap = c.Seq
			case "present":
				if b.gone == nil {
					b.gone = map[string]map[string]bool{}
				}
				if b.gone[c.Store] == nil {
					b.gone[c.Store] = map[string]bool{}
				}
				if len(c.Value.New) > 0 {
					if b.extra == nil {
						b.extra = map[string]int64{}
					}
					b.extra[c.Store] = c.Seq
				}
				for _, id := range c.Value.Gone {
					b.gone[c.Store][id] = true
				}
				for _, id := range c.Value.Back {
					delete(b.gone[c.Store], id)
				}
			}
		}
	}
	if c := b.lastCheck("clock", ""); c != nil && abs(c.Value.SkewSec) > 86400 {
		b.broken = append(b.broken, Reason{Unknown, "clock", "이 컴퓨터의 시계가 하루 넘게 틀립니다", nil})
	}
}

// Unreadable 은 기록장에 읽을 수 없는 줄이나 남의 줄이 있는지다. 이때만 기록장을 새로 시작할 수 있다.
func Unreadable(t Target, evs []Evidence) bool {
	b := book{t: t}
	b.read(evs)
	return b.stuck()
}

// sane 은 시계가 틀렸을 때 적힌 "지금보다 뒤의" 시각을 그다음 기록의 시각으로 당겨 놓는다. 원래 기록은 고치지 않는다.
// 당긴 뒤에도 그 기록보다 나중에 되살려 본 것이 없으면 초록이 될 수 없다(clock).
func (b *book) sane(evs []Evidence) []Evidence {
	out, limit := slices.Clone(evs), b.now.Add(futureSlack)
	next := b.now
	pull := func(seq int64, ts ...*time.Time) {
		bad := false
		for _, t := range ts {
			if t.After(limit) {
				*t, bad = next, true
			}
		}
		if bad {
			b.future = max(b.future, seq, 1)
		} else if t := *ts[0]; t.Before(next) && !t.IsZero() {
			next = t
		}
	}
	for i := len(out) - 1; i >= 0; i-- {
		switch e := &out[i]; {
		case e.Run != nil:
			r := *e.Run
			pull(r.Seq, &r.Start, &r.End, &r.AsOf)
			e.Run = &r
		case e.Drill != nil:
			d := *e.Drill
			pull(d.Seq, &d.Start, &d.End, &d.From.AsOf)
			e.Drill = &d
		case e.Check != nil:
			c := *e.Check
			pull(c.Seq, &c.At)
			e.Check = &c
		}
	}
	return out
}

func (b *book) lastCheck(what, store string) *Check {
	for i := len(b.checks) - 1; i >= 0; i-- {
		if c := &b.checks[i]; c.What == what && c.Store == store {
			return c
		}
	}
	return nil
}

// jobs 는 이 칸에 걸리는 실행 기록이다.
func (b *book) jobs(job, item, store string) (out []Run) {
	for _, r := range b.runs {
		if r.Job == job && r.Store == store && (job == "copy" || r.Item == item) {
			out = append(out, r)
		}
	}
	return
}

func soft(r Run) bool {
	return r.Result == ResInterrupted || (r.Result == ResFailed && len(r.Problems) > 0 && r.Problems[0].Code == ProbUnreachable)
}

// trouble 은 한 가지 일의 마지막 결과들을 보고 실패인지 말한다. 뒤에 성공이 있으면 풀린다.
func trouble(runs []Run, word string) (out []Reason) {
	n, far := 0, false
	for i := len(runs) - 1; i >= 0 && soft(runs[i]); i-- {
		n++
		far = far || runs[i].Result != ResInterrupted
	}
	if n >= strikes {
		return []Reason{{Fail, "unreachable", fmt.Sprintf("%s %d번 이어서 끊겼습니다", word, n), nil}}
	}
	if far { // 아직 빨강은 아니지만, 사본이 거기 그대로 있는지 모르므로 초록도 아니다
		out = append(out, unreached)
	}
	i := len(runs) - 1 - n
	if i < 0 {
		return
	}
	switch r := runs[i]; r.Result {
	case ResOK, ResPartial, ResNotRun:
	case ResFailed, ResCorrupt, ResMismatch:
		out = append(out, Reason{Fail, first(r.Problems, r.Result), fmt.Sprintf("마지막 %s 실패했습니다: %s", word, ProblemText(r.Problems)), sample(r.Problems)})
	default:
		out = append(out, Reason{Unknown, "bad_record", "모르는 결과가 적혀 있습니다: " + r.Result, nil})
	}
	return
}

var unreached = Reason{Due, ProbUnreachable, "보관하는 곳에 닿지 않습니다. 연결됐는지 확인하세요. 사본이 그대로 있는지 지금은 모릅니다", nil}

func (b *book) cell(it Item, s Store) Cell {
	c := Cell{Item: it.ID, Store: s.ID, Place: s.Place}
	add := func(rs ...Reason) { c.Reasons = append(c.Reasons, rs...) }
	add(b.broken...)

	// 1. 백업, 변경 기록, 복사가 실패했나
	backups := b.jobs("backup", it.ID, b.officeOf(s))
	if s.Place == PlaceOffice {
		add(trouble(backups, "백업이")...)
		logs := b.jobs("log", it.ID, s.ID)
		for _, r := range backups { // DB 전체를 뜰 때는 변경 기록도 함께 담는다. 그 앞에서 끊긴 것은 다시 떠서 풀렸다
			if r.Snapshot != "" {
				logs = slices.DeleteFunc(logs, func(l Run) bool { return l.Seq < r.Seq })
			}
		}
		add(trouble(logs, "변경 기록 저장이")...)
		for _, far := range b.t.Stores { // 복사가 멈춘 까닭이 사무실 저장소에 있으면 사무실의 실패다
			if far.Place != PlaceFar {
				continue
			}
			if rs := b.jobs("copy", "", far.ID); len(rs) > 0 {
				if last := rs[len(rs)-1]; last.Result != ResOK && sourceFault(last) {
					add(Reason{Fail, last.Problems[0].Code, "사무실 저장소가 망가졌거나 사라졌을 수 있습니다: " + ProblemText(last.Problems), nil})
				}
			}
		}
	} else {
		var own []Run
		for _, r := range b.jobs("copy", "", s.ID) {
			if !sourceFault(r) {
				own = append(own, r)
			}
		}
		add(trouble(own, "다른 장소로 복사가")...)
	}
	add(b.readPart(s)...)

	// 2. 이 저장소에 있는 사본들과, 그 사본을 뜰 때 알게 된 것
	held := b.held(it, s, backups)
	for i := range held {
		if c.Newest == nil || held[i].AsOf.After(c.Newest.AsOf) {
			c.Newest = &held[i]
		}
	}
	var sudden *Run
	for i := range backups {
		r := &backups[i]
		if !slices.ContainsFunc(held, func(h SnapRef) bool { return h.Snapshot == r.Snapshot }) {
			continue
		}
		if r.SuddenChange && !b.acked(r.ID) {
			sudden = r
		}
		if last := lastHeld(backups, held); last != nil && last.ID == r.ID {
			add(problems(r.Problems, "가장 새 사본")...)
		}
	}
	for i := len(backups) - 1; i >= 0; i-- { // 우리는 가장 새 사본을 지우지 않는다. 없으면 누가 지웠거나 디스크가 바뀐 것이다
		if r := &backups[i]; r.Snapshot != "" {
			if b.gone[s.ID][r.Snapshot] {
				add(Reason{Due, "newest_gone", "가장 새 사본이 보관하는 곳에서 사라졌습니다", nil})
			}
			break
		}
	}
	if sudden != nil {
		add(Reason{Due, "sudden_change", "내용이 갑자기 많이 바뀌었습니다. 내가 한 일이 맞는지 확인해 주세요", nil})
	}

	// 3. 되살려 봤나
	full, others := b.drillsOf(it.ID, s.ID)
	full = b.pastWreck(s, full)
	add(b.judgeDrills(it, s, full, others, &c)...)

	// 4. 예정한 백업이 제때 돌았나, 목표
	c.OnTime = b.onTime(it, s, backups, c.Newest)
	if c.OnTime.State == "late" {
		add(Reason{Due, "late", c.OnTime.Text, nil})
	}
	base, note, fix := c.Newest, "", "지금 백업하세요"
	for _, d := range full {
		if c.Proven != nil && d.ID == c.Proven.Drill && !d.From.OpenedAt.IsZero() { // 지난 모습으로 증명했으면, 되살아난다고 아는 것은 그 사본뿐이다
			base = &SnapRef{Item: it.ID, Snapshot: d.From.Snapshot, AsOf: d.From.AsOf}
			if note, fix = "(지난 모습으로 되살려 본 사본으로 셈)", "저장소의 지금 모습을 되살려 보세요"; b.knowing(s, d) {
				note, fix = "(건드려진 뒤에 되살려 본 사본으로 셈)", "저장소의 열쇠를 바꾸고, 새 자리로 다시 복사하세요"
			}
		}
	}
	c.RPO = b.rpo(it, s, backups, base, note, fix)
	c.RTO = b.rto(it, s, full)

	for i := range c.Reasons { // 같은 내용은 한 번만 저장하므로, 깨진 저장소에 다시 백업해도 깨진 조각을 그대로 쓴다
		if r := &c.Reasons[i]; r.Code == "corrupt" && r.State == Fail && s.Place == PlaceOffice {
			r.Text += ". 이 저장소에 다시 백업해도 낫지 않을 수 있습니다. 보관할 곳을 새 폴더로 바꾸세요"
			break
		}
	}
	slices.SortStableFunc(c.Reasons, func(x, y Reason) int { return rank[x.State] - rank[y.State] })
	c.State = Proven
	if len(c.Reasons) > 0 {
		c.State = c.Reasons[0].State
	}
	if c.State == Proven && c.Proven == nil { // 근거 없는 초록은 없다
		c.State = Unknown
		add(Reason{Unknown, "never_tested", "아직 되살려 보지 않았습니다", nil})
	}
	c.Color, c.Word = c.State.Color(), cellWord(c)
	return c
}

// newer 는 사본 x가 사본 y보다 나중에 떴는지다. 기록장의 차례로 보고, 모르면 시각으로 본다. 같은 사본이면 거짓이다.
func (b *book) newer(item string, x, y From) bool {
	if x.Snapshot == y.Snapshot {
		return false
	}
	if p, q := b.made(item, x.Snapshot), b.made(item, y.Snapshot); p != nil && q != nil {
		return p.Seq > q.Seq
	}
	return x.AsOf.After(y.AsOf)
}

func sourceFault(r Run) bool {
	return len(r.Problems) > 0 && (r.Problems[0].Code == ProbSourceChanged || r.Problems[0].Code == ProbSourceMissing)
}

func (b *book) officeOf(s Store) string {
	if s.Place == PlaceOffice {
		return s.ID
	}
	for _, o := range b.t.Stores {
		if o.Place == PlaceOffice {
			return o.ID
		}
	}
	return ""
}

// held 는 이 저장소에 있다고 확인된 사본들이다. 다른 장소는 마지막 복사가 확인한 것까지만 센다.
func (b *book) held(it Item, s Store, backups []Run) (out []SnapRef) {
	if s.Place == PlaceOffice {
		logs := b.jobs("log", it.ID, s.ID)
		for i := len(logs) - 1; i >= 0; i-- { // 새 변경 기록 사본은 앞의 것을 모두 품는다. 옛것은 정리되므로 마지막 하나만 본다
			if logs[i].Snapshot != "" {
				logs = logs[i : i+1]
				break
			}
		}
		for _, job := range [][]Run{backups, logs} {
			for _, r := range job {
				if r.Snapshot != "" && !b.gone[s.ID][r.Snapshot] && !r.AsOf.IsZero() && (r.Result == ResOK || r.Result == ResPartial) {
					out = append(out, SnapRef{it.ID, r.Snapshot, r.AsOf, r.Job})
				}
			}
		}
		return
	}
	for _, r := range b.jobs("copy", "", s.ID) {
		if r.Result != ResOK {
			continue
		}
		for _, h := range r.Holds {
			if h.Item == it.ID && !b.gone[s.ID][h.Snapshot] && !h.AsOf.IsZero() && !slices.ContainsFunc(out, func(o SnapRef) bool { return o.Snapshot == h.Snapshot }) {
				out = append(out, h)
			}
		}
	}
	return
}

func lastHeld(backups []Run, held []SnapRef) *Run {
	for i := len(backups) - 1; i >= 0; i-- {
		if slices.ContainsFunc(held, func(h SnapRef) bool { return h.Snapshot == backups[i].Snapshot }) {
			return &backups[i]
		}
	}
	return nil
}

func (b *book) acked(run string) bool {
	return slices.ContainsFunc(b.checks, func(c Check) bool { return c.What == "ack" && c.Value.Run == run && c.Value.Reason != "" })
}

// readPart 는 깨진 조각 묶음이 있는지 본다. 같은 묶음을 다시 읽어 멀쩡해야 풀린다.
func (b *book) readPart(s Store) []Reason {
	bad := map[[2]int]int{}
	for _, c := range b.checks {
		if c.What == "read_part" && c.Store == s.ID && c.Value.Reason == "" {
			bad[[2]int{c.Value.Part, c.Value.Of}] = c.Value.Bad
		}
	}
	n := 0
	for _, v := range bad {
		n += max(v, 0)
	}
	if n > 0 {
		return []Reason{{Fail, "corrupt", fmt.Sprintf("보관한 자료를 읽어 보니 깨진 것이 %d개 있습니다", n), nil}}
	}
	// 읽어 보지도 못했으면 그 까닭을 말한다. 그 뒤에 백업이나 시험이 됐으면 풀린다
	c := b.lastCheck("read_part", s.ID)
	if c == nil || c.Value.Reason == "" ||
		slices.ContainsFunc(b.runs, func(r Run) bool {
			return r.Store == s.ID && r.Seq > c.Seq && (r.Result == ResOK || r.Result == ResPartial)
		}) ||
		slices.ContainsFunc(b.drills, func(d Drill) bool { return d.From.Store == s.ID && d.Seq > c.Seq && d.Result == ResOK }) {
		return nil
	}
	if c.Value.Reason == ProbUnreachable {
		return []Reason{unreached}
	}
	return []Reason{{Fail, c.Value.Reason, "보관한 자료를 읽지 못했습니다: " + ProblemText([]Problem{{Code: c.Value.Reason}}), nil}}
}

// made 는 그 사본을 만든 백업 기록이다.
func (b *book) made(item, snapshot string) *Run {
	for i := range b.runs {
		if r := &b.runs[i]; r.Job == "backup" && r.Item == item && r.Snapshot == snapshot && snapshot != "" {
			return r
		}
	}
	return nil
}

// since 는 이 사본이 이 저장소에 있다고 처음 적힌 자리다.
func (b *book) since(s Store, h SnapRef) int64 {
	for _, r := range b.runs {
		if r.Store == s.ID && (r.Snapshot == h.Snapshot || slices.ContainsFunc(r.Holds, func(o SnapRef) bool { return o.Snapshot == h.Snapshot })) {
			return r.Seq
		}
	}
	return 0
}

func (b *book) drillsOf(item, store string) (full []Drill, others []Drill) {
	for _, d := range b.drills {
		if d.Item != item || d.From.Store != store {
			continue
		}
		if d.Scope == "full" || d.Scope == "rank1" { // "1순위만" 훈련은 받은 항목마다 전체를 되살린 것이다
			full = append(full, d)
		} else {
			others = append(others, d)
		}
	}
	return
}

// knowing 은 누가 건드린 것을 안 뒤에 시작한 시험인지다. 시계가 앞서 있던 때의 시험은 시각만 뒤이므로, 적힌 차례도 뒤여야 한다.
func (b *book) knowing(s Store, d Drill) bool {
	t, seq := b.tampered(s.ID)
	return !t.IsZero() && d.Start.After(t) && d.Seq > seq
}

// asInDisaster 는 누가 건드린 것을 안 뒤에, 재해 때와 같은 길(종이의 값만, 그 앞의 모습)로 되살려 본 것인지다.
func (b *book) asInDisaster(s Store, d Drill) bool {
	return d.By == "disaster" && !d.From.OpenedAt.IsZero() && b.knowing(s, d)
}

// fromPast 는 그 모습이 아직 잠겨 있기까지 한지다. 그래야 "살릴 수 있나"의 답이 된다.
func (b *book) fromPast(s Store, d Drill) bool {
	return b.asInDisaster(s, d) && b.lock(s).State == "ok"
}

// pastWreck 은 건드려진 저장소의 앞 모습을 되살려 증명한 뒤에, 지금 모습이 아예 열리지 않은 시험을 뺀다. 일정표가 저절로 하는 시험이다.
// 그 뒤에 지금 모습이 한 번이라도 열렸으면(고쳤으면) 다시 안 열리는 것은 새 사실이다.
// 열리지 않았으니 어느 사본도 시험하지 못했고, 망가진 것은 이미 알고 경보로 보인다. 열쇠가 거절됐거나, 닿지 않거나, 열려서 내용이 다른 것은 새 사실이므로 그대로 센다.
func (b *book) pastWreck(s Store, full []Drill) (out []Drill) {
	proved, at := false, int64(0)
	for _, d := range full {
		if proved && b.openedNow(s, at, d.Seq) {
			proved = false
		}
		switch {
		case d.Result == ResInterrupted || d.Result == ResNotRun: // 아무것도 알게 된 것이 없다
		case b.asInDisaster(s, d):
			proved, at = len(Truth(d)) == 0 && d.From.Where == s.Where(), d.Seq
		case d.From.OpenedAt.IsZero() && d.From.Snapshot != "":
			proved = false
		}
		if proved && d.From.OpenedAt.IsZero() && d.From.Snapshot == "" && len(d.Problems) > 0 && slices.Contains([]string{"no_repo", "corrupt"}, d.Problems[0].Code) {
			continue
		}
		out = append(out, d)
	}
	return
}

// openedNow 는 두 기록 사이에 이 저장소의 지금 모습이 열린 적이 있는지다. 복사가 됐거나, 다른 항목의 시험이 지금 모습을 열었으면 그렇다.
func (b *book) openedNow(s Store, after, before int64) bool {
	in := func(seq int64) bool { return seq > after && seq < before }
	return slices.ContainsFunc(b.runs, func(r Run) bool {
		return r.Job == "copy" && r.Store == s.ID && r.Result == ResOK && in(r.Seq)
	}) || slices.ContainsFunc(b.drills, func(d Drill) bool {
		return d.From.Store == s.ID && d.From.Where == s.Where() && d.From.OpenedAt.IsZero() && d.From.Snapshot != "" && in(d.Seq)
	})
}

func (b *book) judgeDrills(it Item, s Store, full, others []Drill, c *Cell) (out []Reason) {
	n := 0
	for i := len(full) - 1; i >= 0 && full[i].Result == ResInterrupted; i-- {
		n++
	}
	if n >= strikes {
		out = append(out, Reason{Fail, "interrupted", fmt.Sprintf("되살려 보기가 %d번 이어서 도중에 끊겼습니다", n), nil})
	}
	full = full[:len(full)-n]
	if len(full) == 0 {
		// 작은 시험은 초록을 주지 못한다. 나빠진 것만 찾는다
		text := "백업은 있습니다. 아직 되살려 보지 않았습니다"
		if len(others) > 0 {
			text = "파일 몇 개만 되살려 봤습니다. 전체는 아직입니다"
		}
		if c.Newest == nil {
			text = "아직 사본이 없습니다"
		}
		out = append(out, Reason{Unknown, "never_tested", text, nil})
	}
	for _, o := range others { // 마지막 전체 시험보다 뒤의 작은 시험이 나쁘면 빨강
		if len(full) > 0 && o.Seq < full[len(full)-1].Seq {
			continue
		}
		if r := Truth(o); len(r) > 0 && r[0].State == Fail {
			out = append(out, r[0])
		}
	}
	if len(full) == 0 {
		return
	}
	d := full[len(full)-1]
	truth := Truth(d)
	// 새 사본의 실패는 그 사본이나 더 새 사본이 되살아나야 풀린다. 옛 사본을 되살려 봤다고 풀리지 않는다
	var bad []Drill
	best, stale := d, max(b.future, b.extra[s.ID]) // 이 앞의 시험은 근거가 되지 못한다
	latest := map[string]string{}                  // 사본마다 마지막 시험. 같은 사본이 그 뒤에 실패했으면 앞의 성공은 근거가 아니다
	for _, e := range full {
		latest[e.From.Snapshot] = e.ID
	}
	for _, e := range full {
		t := Truth(e)
		if len(t) > 0 && t[0].State == Fail {
			bad = append(bad, e)
		} else if len(t) == 0 || t[0].State != Unknown {
			bad = slices.DeleteFunc(bad, func(x Drill) bool { return !b.newer(it.ID, x.From, e.From) })
		}
		// 옛 사본을 나중에 되살려 봤어도, 근거로는 더 새 사본의 시험을 쓴다
		if len(truth) == 0 && len(t) == 0 && latest[e.From.Snapshot] == e.ID && e.Seq > b.gap && !b.gone[s.ID][e.From.Snapshot] && e.From.AsOf.After(best.From.AsOf) &&
			(e.From.Where == s.Where() || best.From.Where != s.Where()) && (!b.knowing(s, best) || b.knowing(s, e)) && (e.Seq > stale || best.Seq <= stale) { // 옮기기 전이나 건드려지기 전의 시험이, 그 뒤에 한 시험을 밀어내지 않는다
			best = e
		}
	}
	out = append(out, truth...)
	if len(bad) > 0 && (len(truth) == 0 || truth[0].State != Fail) {
		x := bad[len(bad)-1]
		out = append(out, Reason{Fail, "newer_failed", fmt.Sprintf("%s 사본은 되살아나지 않았습니다. 새로 백업하고 다시 되살려 보세요", Stamp(x.From.AsOf)[5:16]), append(slices.Clone(names(x)), x.Missing...)})
	}
	d = best
	if d.Seq <= b.gap && b.gap > 0 {
		out = append(out, Reason{Unknown, "record_gap", "기록이 빠진 적이 있습니다. 그 뒤로는 되살려 보지 않았습니다", nil})
	} else if x := b.extra[s.ID]; d.Seq <= x && x > 0 {
		out = append(out, Reason{Unknown, "record_gap", "우리 기록에 없는 사본이 저장소에 있습니다. 기록이 빠졌을 수 있고, 그 뒤로는 되살려 보지 않았습니다", nil})
	}
	if d.Seq <= b.future && b.future > 0 {
		out = append(out, Reason{Unknown, "clock", "지금보다 뒤의 시각이 적힌 기록이 있습니다. 이 컴퓨터의 시계를 확인하고, 다시 되살려 보세요", nil})
	}
	if d.From.Where != s.Where() {
		out = append(out, Reason{Unknown, "store_moved", "보관하는 곳의 자리가 바뀌었습니다. 새 자리에서는 되살려 보지 않았습니다", nil})
	}
	if len(truth) == 0 && b.gone[s.ID][d.From.Snapshot] {
		out = append(out, Reason{Unknown, "copy_gone", "되살려 봤던 사본이 지금 보관하는 곳에 없습니다", nil})
	}
	// 그 사본을 뜰 때 빠뜨린 것이 있으면, 있는 것끼리 같아도 일부만이다
	if r := b.made(it.ID, d.From.Snapshot); r != nil && len(truth) == 0 {
		out = append(out, problems(r.Problems, "되살려 본 사본")...)
	}
	if s.Place == PlaceFar && !d.From.OfficeHidden && d.Result != ResNotRun {
		out = append(out, Reason{Unknown, "office_not_hidden", "사무실 사본을 쓰지 않았다는 것을 확인하지 못했습니다", nil})
	}
	c.Declared = declared(d)
	if !d.From.OpenedAt.IsZero() {
		// 누가 건드린 것을 안 뒤에, 재해 때와 같은 길(종이의 값만, 그 앞의 모습)로 되살려 봤고 그 모습이 아직 잠겨 있으면 "살릴 수 있나"의 답은 예다. 할 일은 늘 함께 보인다.
		// 그 밖에 지난 모습으로 연 것은 지금의 저장소를 되살려 본 것이 아니다
		text := fmt.Sprintf("저장소의 지금 모습이 아니라 %s의 모습으로 열어 되살렸습니다. 저장소의 열쇠를 바꾸고, 새 자리로 다시 복사하세요", Stamp(d.From.OpenedAt))
		if b.fromPast(s, d) {
			c.Declared = append(c.Declared, text)
		} else {
			out = append(out, Reason{Due, "opened_past", text, nil})
		}
	}
	for _, h := range b.held(it, s, b.jobs("backup", it.ID, b.officeOf(s))) {
		if h.Snapshot != d.From.Snapshot && (h.AsOf.After(d.From.AsOf) || b.since(s, h) > d.Seq && d.Seq > 0) { // 시계가 뒤로 갔어도 센다
			c.Untested++
		}
	}
	if len(truth) == 0 {
		c.Proven = &ProvenBy{d.ID, s.ID, d.From.Snapshot, d.From.AsOf, d.End, d.Seconds.Total}
	}
	if !d.Range.Same(it.Scope) {
		out = append(out, Reason{Due, "scope_changed", "지킬 범위를 바꾼 뒤로 되살려 보지 않았습니다", nil})
	}
	days := it.Tests.OfficeDays
	if s.Place == PlaceFar {
		days = it.Tests.FarDays
	}
	seen := d.End
	if d.From.AsOf.Before(seen) && !d.From.AsOf.IsZero() { // 오래된 사본을 오늘 되살려 본 것은 오늘의 자료를 되살린 것이 아니다
		seen = d.From.AsOf
	}
	if age := b.now.Sub(seen); days <= 0 || age > time.Duration(days)*24*time.Hour {
		out = append(out, Reason{Due, "test_old", fmt.Sprintf("되살려 본 사본이 %d일 전 것입니다", int(age.Hours()/24)), nil})
	}
	if t, _ := b.tampered(s.ID); !t.IsZero() && !b.knowing(s, d) {
		out = append(out, Reason{Unknown, "tampered", "저장소가 건드려진 뒤로는 되살려 보지 않았습니다", nil})
	}
	return
}

// Truth 는 시험 기록의 수만 보고 모자란 것을 모두 말한다. 비어 있으면 모두 맞은 것이다. 적힌 result가 ok여도 수가 다르면 믿지 않는다.
func Truth(d Drill) (out []Reason) {
	add := func(s State, code, text string, names ...string) { out = append(out, Reason{s, code, text, names}) }
	defer func() {
		slices.SortStableFunc(out, func(x, y Reason) int { return rank[x.State] - rank[y.State] })
	}()
	switch d.Result {
	case ResOK, ResPartial:
	case ResMismatch, ResCorrupt, ResFailed:
		add(Fail, first(d.Problems, d.Result), "되살려 보기가 실패했습니다: "+drillFailText(d), append(names(d), d.Missing...)...)
	case ResNotRun:
		add(Unknown, first(d.Problems, "not_run"), "되살려 보기를 시작하지 못했습니다: "+ProblemText(d.Problems))
		return
	case ResInterrupted:
		add(Unknown, "interrupted", "되살려 보기가 도중에 끊겼습니다")
		return
	default:
		add(Unknown, "bad_record", "모르는 결과가 적혀 있습니다: "+d.Result)
	}
	if len(d.Missing) > 0 && d.Result != ResFailed {
		add(Fail, ProbMustMissing, fmt.Sprintf("꼭 있어야 하는 것 %d개가 되살린 자료에 없습니다", len(d.Missing)), d.Missing...)
	}
	if d.From.Snapshot == "" || d.From.AsOf.IsZero() || d.From.Store == "" || d.End.Before(d.Start) || d.End.IsZero() || d.Start.IsZero() {
		add(Unknown, "bad_record", "어느 사본을 언제 되살렸는지 적혀 있지 않습니다")
	}
	if s := d.Seconds.Total; !(s >= 0 && s < 1e8) {
		add(Unknown, "bad_record", "걸린 시간이 있을 수 없는 값입니다")
	}
	if !d.Isolation.Proved || d.Isolation.ProdWrite != "denied" ||
		(d.Isolation.Network != "none" && !(d.Kind == "folder" && d.Isolation.Network == "not_needed")) {
		add(Unknown, ProbNoIsolation, "시험 칸이 운영 자료와 떨어져 있었는지 확인하지 못했습니다")
	}
	switch {
	case d.Kind == "folder" && d.Files != nil && d.DB == nil:
		filesTruth(d, *d.Files, add)
	case d.Kind == "db" && d.DB != nil && d.Files == nil:
		dbTruth(d, *d.DB, add)
	default:
		add(Unknown, "bad_record", "무엇을 비교했는지 적혀 있지 않습니다")
	}
	if d.Result == ResOK || d.Result == ResPartial { // 견준 것이 모두 같아도, 이것이 적혀 있으면 같다고 할 수 없다
		for _, p := range d.Problems {
			if p.Code == ProbStatement || p.Code == ProbClockMixed {
				add(Partial, p.Code, ProblemText([]Problem{p}))
			}
		}
	}
	if len(out) == 0 && d.Result != ResOK {
		add(Partial, "partial", "일부만 확인했습니다")
	}
	return
}

func filesTruth(d Drill, f FileCompare, add func(State, string, string, ...string)) {
	if f.Missing > 0 || f.Mismatch > 0 {
		add(Fail, ResMismatch, fmt.Sprintf("원본과 다릅니다: 내용이 다른 파일 %d개, 없는 파일 %d개", f.Mismatch, f.Missing), f.Names...)
	}
	sum := f.HashEqual + f.SizeOnly + f.Changing + f.Unreadable + f.Special + f.Volatile + f.Missing + f.Mismatch
	if min(f.Total, f.HashEqual, f.SizeOnly, f.Changing, f.Unreadable, f.Special, f.Volatile, f.Missing, f.Mismatch, f.Extra, f.SkippedDB, f.LinksOut) < 0 || sum != f.Total {
		add(Unknown, "bad_record", "비교한 수가 서로 맞지 않습니다")
	}
	if f.HashEqual == 0 {
		add(Unknown, "nothing_compared", "내용까지 비교한 파일이 하나도 없습니다")
	}
	// 예상치 못하게 비교하지 못한 파일은 한 개라도 있으면 일부만이다. 비율로 봐주지 않는다
	if n := f.SizeOnly + f.Changing + f.Unreadable + f.Special + f.Extra; n > 0 {
		add(Partial, "not_compared", fmt.Sprintf("파일 %d개를 비교하지 못했습니다", n), f.Names...)
	}
	if f.SkippedDB > 0 {
		add(Partial, ProbSkippedDB, fmt.Sprintf("켜진 DB의 폴더 %d개는 사본에 없습니다", f.SkippedDB), f.Names...)
	}
}

// CopyState 는 사본 하나의 판정이다. 시험의 결과와, 그 사본을 뜰 때 알게 된 문제를 함께 본다.
func CopyState(d Drill, made *Run) State {
	rs := Truth(d)
	if made != nil {
		rs = append(rs, problems(made.Problems, "")...)
	}
	s := Proven
	for _, r := range rs {
		if rank[r.State] < rank[s] {
			s = r.State
		}
	}
	return s
}

func dbTruth(d Drill, m DBCompare, add func(State, string, string, ...string)) {
	if m.Mismatch > 0 {
		add(Fail, ResMismatch, fmt.Sprintf("내용이 다른 표가 %d개 있습니다", m.Mismatch), m.Names...)
	}
	if m.IndexCheck == "failed" {
		add(Fail, "index_broken", "되살린 DB의 색인이 틀어졌습니다", m.Names...)
	}
	if !m.Reached {
		add(Fail, ProbNotReached, "부탁한 지점까지 되살아나지 않고 더 이른 곳에서 멈췄습니다")
	}
	if min(m.Tables, m.ContentEqual, m.CountOnly, m.Skipped, m.Volatile, m.Mismatch, m.MarksTried, m.MarksGot) < 0 ||
		(m.Mark == "exact" && m.ContentEqual+m.CountOnly+m.Skipped+m.Volatile+m.Mismatch != m.Tables) || m.MarksGot > m.MarksTried {
		add(Unknown, "bad_record", "비교한 수가 서로 맞지 않습니다")
	}
	switch m.Mark {
	case "exact":
		if m.ContentEqual == 0 && m.Mismatch == 0 {
			add(Unknown, "nothing_compared", "내용까지 비교한 표가 하나도 없습니다")
		}
		if m.MarksGot <= 0 {
			add(Unknown, "bad_record", "기준점을 얻지 못했다고 적혀 있는데 비교한 것으로 되어 있습니다")
		}
	case "not_comparable", "none":
		add(Partial, ProbNoMark, "DB가 켜졌고 표를 읽었습니다. 비교할 수 있는 기준점을 얻지 못해 내용은 비교하지 못했습니다")
	default:
		add(Unknown, "bad_record", "모르는 기준점입니다: "+m.Mark)
	}
	if n := m.CountOnly + m.Skipped; n > 0 {
		add(Partial, "not_compared", fmt.Sprintf("표 %d개는 내용을 비교하지 못했습니다", n), m.Names...)
	}
	if m.Mark == "exact" && !m.SchemaEqual {
		add(Fail, "schema_mismatch", "표의 구조가 원본과 다릅니다")
	}
	if m.IndexCheck != "not_needed" && m.IndexCheck != "ok" && m.IndexCheck != "failed" {
		add(Partial, "index_not_checked", "다른 컴퓨터에서 되살렸는데 색인을 확인하지 못했습니다")
	}
}

// problems 는 백업할 때 알게 된 문제를 까닭으로 바꾼다.
func problems(ps []Problem, where string) (out []Reason) {
	for _, p := range ps {
		switch p.Code {
		case ProbMustMissing:
			out = append(out, Reason{Fail, p.Code, where + ": " + ProblemText([]Problem{p}), p.Sample})
		default:
			out = append(out, Reason{Partial, p.Code, where + ": " + ProblemText([]Problem{p}), p.Sample})
		}
	}
	return
}

// FilesText 는 되살린 폴더의 결과를 한 줄로 말한다. 모두 같을 때만 ok다. 사본에 없는 것은 ok여도 함께 말한다.
func FilesText(f FileCompare, missing []string, scope Scope) (ok bool, text string) {
	switch n := f.SizeOnly + f.Changing + f.Unreadable + f.Special + f.Extra; {
	case f.Mismatch+f.Missing > 0 || len(missing) > 0:
		text = fmt.Sprintf("원본 기록과 다릅니다: 내용이 다른 파일 %d개, 없는 파일 %d개, 꼭 있어야 하는데 없거나 빈 것 %d개", f.Mismatch, f.Missing, len(missing))
	case f.HashEqual == 0:
		text = "내용까지 비교한 파일이 하나도 없습니다"
	case n > 0:
		text = fmt.Sprintf("파일 %d개는 내용이 같습니다. %d개는 비교하지 못했습니다", f.HashEqual, n)
	default:
		ok, text = f.SkippedDB == 0, fmt.Sprintf("파일 %d개의 내용이 백업할 때와 모두 같습니다", f.HashEqual)
	}
	if f.SkippedDB > 0 {
		text += fmt.Sprintf(". 켜진 DB의 폴더 %d개는 사본에 없습니다", f.SkippedDB)
	}
	for _, s := range declared(Drill{Files: &f, Range: scope}) {
		text += ". " + s
	}
	return
}

// DrillText 는 되살려 본 결과를 한 줄로 말한다.
func DrillText(d Drill) string {
	switch {
	case d.Result != ResOK && d.Result != ResPartial && d.Result != ResMismatch:
		if d.Result == ResInterrupted {
			return "도중에 끊겼습니다"
		}
		return "되살리지 못했습니다: " + drillFailText(d)
	case d.Files != nil:
		_, s := FilesText(*d.Files, d.Missing, d.Range)
		return s
	case d.DB != nil:
		_, s := DBText(*d.DB, d.Data.Rows, d.From.AsOf, d.Missing, d.Range)
		return s
	}
	return "견준 기록이 없습니다"
}

// DBText 는 되살린 DB의 결과를 한 줄로 말한다. 모든 표의 내용이 같을 때만 ok다.
func DBText(m DBCompare, rows int64, asOf time.Time, missing []string, scope Scope) (ok bool, text string) {
	var rs []Reason
	dbTruth(Drill{}, m, func(s State, code, text string, names ...string) { rs = append(rs, Reason{s, code, text, names}) })
	if len(missing) > 0 {
		rs = append(rs, Reason{Fail, ProbMustMissing, fmt.Sprintf("꼭 있어야 하는데 없거나 빈 표 %d개", len(missing)), missing})
	}
	slices.SortStableFunc(rs, func(x, y Reason) int { return rank[x.State] - rank[y.State] })
	text = Stamp(asOf) + "까지 되살렸습니다. "
	for i, r := range rs {
		if i > 0 {
			text += ". "
		}
		text += r.Text
	}
	if ok = len(rs) == 0; ok {
		text += fmt.Sprintf("비교할 순간에 멈춰 표 %d개(%d건)의 내용이 원본과 모두 같은 것을 확인했습니다", m.ContentEqual, rows)
	}
	if s := after(m, asOf); s != "" {
		text += ". " + s
	}
	for _, s := range declared(Drill{DB: &m, Range: scope}) {
		text += ". " + s
	}
	return
}

// after 는 내용을 견준 때와 되살린 끝이 다르면 그것을 말한다. 끝의 시각만 적으면 거기까지 다 견준 것으로 읽힌다.
func after(m DBCompare, asOf time.Time) string {
	if m.Mark != "exact" || m.MarkAt.IsZero() || asOf.Sub(m.MarkAt) < time.Minute {
		return ""
	}
	return fmt.Sprintf("내용은 %s의 것으로 견줌. 그 뒤 %s까지 바뀐 것은 이어 돌리기만 함", Stamp(m.MarkAt), Stamp(asOf))
}

func declared(d Drill) (out []string) {
	if d.DB != nil && !d.From.AsOf.IsZero() {
		if s := after(*d.DB, d.From.AsOf); s != "" {
			out = append(out, s)
		}
	}
	if f := d.Files; f != nil && f.Volatile > 0 {
		out = append(out, fmt.Sprintf("미리 정해 둔 늘 바뀌는 파일 %d개는 내용을 비교하지 않음", f.Volatile))
	}
	if m := d.DB; m != nil && m.Volatile > 0 {
		out = append(out, fmt.Sprintf("미리 정해 둔 늘 바뀌는 표 %d개는 내용을 비교하지 않음", m.Volatile))
	}
	if n := len(d.Range.Exclude); n > 0 {
		out = append(out, fmt.Sprintf("백업하지 않기로 정한 것 %d개", n))
	}
	if f := d.Files; f != nil && f.LinksOut > 0 {
		out = append(out, fmt.Sprintf("폴더 밖을 가리키는 링크 %d개는 링크만 보관함. 가리키는 내용은 사본에 없음", f.LinksOut))
	}
	if f := d.Files; f != nil && f.MetaDiff > 0 {
		out = append(out, fmt.Sprintf("권한이나 주인 정보 %d개는 옮기지 못함(내용은 같음)", f.MetaDiff))
	}
	return
}

// onTime 은 목표와 상관없이 예정한 백업이 제때 돌았는지만 본다.
func (b *book) onTime(it Item, s Store, backups []Run, newest *SnapRef) Axis {
	last := time.Time{}
	if newest != nil {
		last = newest.AsOf
	}
	if last.IsZero() {
		return Axis{"none", "아직 사본이 없습니다", ""}
	}
	every, plan := it.Schedule.interval()
	if plan == "manual" {
		return Axis{"ok", "정해 둔 시각 없이 사람이 누를 때만 백업합니다", ""}
	}
	if every <= 0 {
		return Axis{"unknown", "백업 일정을 읽을 수 없습니다", ""}
	}
	due := it.Schedule.nextFrom(last, it.Kind != "folder")
	allow := max(b.took(b.often(it, s, backups), s), minAllowance) // 끝나는 데 걸리는 시간만큼은 기다려 준다
	if b.now.After(due.Add(allow)) {
		return Axis{"late", fmt.Sprintf("예정한 백업이 제때 돌지 않았습니다. 새 사본이 %s 전 것입니다", Span(b.now.Sub(last))), "노아가 켜져 있는지 확인하세요"}
	}
	return Axis{"ok", "예정한 대로 돌고 있습니다", ""}
}

// often 은 새 사본을 만드는 일이다. 변경 기록을 따로 담는 DB는 전체를 뜨는 시간이 아니라 변경 기록을 담는 시간을 본다.
func (b *book) often(it Item, s Store, backups []Run) []Run {
	if it.Kind != "folder" && it.Schedule.LogEveryMin > 0 {
		return b.jobs("log", it.ID, b.officeOf(s))
	}
	return backups
}

// took 은 백업(다른 장소면 복사까지)이 최근 다섯 번 가운데 가장 오래 걸린 시간이다. 잰 값 그대로다.
func (b *book) took(backups []Run, s Store) time.Duration {
	longest := func(rs []Run) (m time.Duration) {
		for _, r := range rs[max(0, len(rs)-5):] {
			m = max(m, r.End.Sub(r.Start))
		}
		return
	}
	d := longest(backups)
	if s.Place == PlaceFar {
		d += longest(b.jobs("copy", "", s.ID))
	}
	return d
}

func (b *book) rpo(it Item, s Store, backups []Run, newest *SnapRef, note, fix string) Axis {
	now := "아직 사본이 없습니다"
	var age time.Duration
	if newest != nil {
		age = b.now.Sub(newest.AsOf)
		now = fmt.Sprintf("지금 사고가 나면 약 %s 치를 잃습니다", Span(age)) + note
	}
	if it.Goal.RPOMin <= 0 {
		return Axis{"unset", "목표 미설정. " + now, "자료를 몇 시간 치까지 잃어도 되는지 정해 주세요"}
	}
	goal := time.Duration(it.Goal.RPOMin) * time.Minute
	if newest == nil {
		return Axis{"unknown", now, ""}
	}
	if every, plan := it.Schedule.interval(); plan != "manual" && every > 0 {
		took := b.took(b.often(it, s, backups), s)
		if every+took > goal {
			return Axis{"cannot", fmt.Sprintf("이 설정으로는 목표를 지킬 수 없음: 목표는 %s인데 백업은 %s마다입니다. %s", Span(goal), Span(every), now), fixInterval(goal-took, it)}
		}
	}
	if age > goal {
		return Axis{"over", fmt.Sprintf("목표 넘김(%s): 목표는 %s, %s", Span(age-goal), Span(goal), now), fix}
	}
	return Axis{"met", fmt.Sprintf("목표 %s 안. %s", Span(goal), now), ""}
}

func fixInterval(room time.Duration, it Item) string {
	for _, m := range []int{720, 360, 240, 180, 120, 60, 30, 15, 10, 5} {
		if time.Duration(m)*time.Minute <= room {
			if it.Kind != "folder" {
				return fmt.Sprintf("변경 기록을 %s마다 저장하도록 바꾸세요", Span(time.Duration(m)*time.Minute))
			}
			return fmt.Sprintf("백업을 %s마다 하도록 바꾸세요", Span(time.Duration(m)*time.Minute))
		}
	}
	return "백업과 복사에 걸리는 시간이 목표보다 깁니다. 지킬 것을 나누거나 목표를 다시 정하세요"
}

func (b *book) rto(it Item, s Store, full []Drill) Axis {
	var d *Drill
	for i := len(full) - 1; i >= 0; i-- {
		if full[i].Result == ResOK || full[i].Result == ResPartial {
			d = &full[i]
			break
		}
	}
	if d == nil {
		if it.Goal.RTOMin <= 0 {
			return Axis{"unset", "목표 미설정. 되살려 본 적이 없어 걸리는 시간을 모릅니다", "몇 시간 안에 다시 열어야 하는지 정해 주세요"}
		}
		return Axis{"unknown", "되살려 본 적이 없어 걸리는 시간을 모릅니다", ""}
	}
	a := RTOAxis(it.Goal, time.Duration(d.Seconds.Total*float64(time.Second)))
	// 기계만 잰 시간은 목표 안이어도, 사람까지 한 훈련이 넘겼으면 넘긴 것이다. 이 항목을 끝까지 되살린 훈련을 다시 해야 풀린다. 도중에 그만둔 훈련으로는 안 풀린다
	for i := len(b.checks) - 1; i >= 0 && a.State == "met"; i-- {
		c := &b.checks[i]
		if c.What != "exercise" || c.Store != s.ID {
			continue
		}
		if n := slices.IndexFunc(c.Value.Took, func(k Taken) bool { return k.Item == it.ID }); n >= 0 {
			if e := RTOAxis(it.Goal, time.Duration(c.Value.Took[n].Seconds*float64(time.Second))); e.State == "over" {
				e.Text = "지난 훈련에서 " + e.Text
				return e
			} else if e.State == "unknown" { // 시계가 뒤집혀 잰 것이 없다. 앞의 훈련을 본다
				continue
			}
			break
		}
	}
	return a
}

// RTOAxis 는 걸린 시간을 목표와 견준다. 보고서도 이것을 쓴다.
func RTOAxis(g Goal, took time.Duration) Axis {
	if took <= 0 {
		return Axis{"unknown", "걸린 시간이 적혀 있지 않습니다", ""}
	}
	if g.RTOMin <= 0 {
		return Axis{"unset", fmt.Sprintf("목표 미설정. 되살리는 데 %s 걸렸습니다", Span(took)), "몇 시간 안에 다시 열어야 하는지 정해 주세요"}
	}
	goal := time.Duration(g.RTOMin) * time.Minute
	if took > goal {
		return Axis{"over", fmt.Sprintf("되살리기 성공, 목표 넘김(%s): 목표 %s, 걸린 시간 %s", Span(took-goal), Span(goal), Span(took)), "빠른 회선이나 사무실 사본을 쓰거나, 자료를 나누세요"}
	}
	return Axis{"met", fmt.Sprintf("목표 %s 안에 되살아남: %s 걸렸습니다", Span(goal), Span(took)), ""}
}

func (b *book) lock(s Store) Axis {
	var fit, floor *Check // 자리가 다른 확인은 쓰지 않는다
	for i := range b.checks {
		if c := &b.checks[i]; c.Store == s.ID && c.Where == s.Where() && c.What == "store_fit" {
			fit = c
		} else if c.Store == s.ID && c.Where == s.Where() && c.What == "lock_floor" {
			floor = c
		}
	}
	switch {
	case fit == nil && floor == nil:
		return Axis{"unknown", "잠금을 확인하지 않았습니다", "보관하는 곳을 검사하세요"}
	case fit != nil && fit.Value.Lock == "none":
		return Axis{"none", "잠기지 않은 저장소입니다. 저장소 열쇠를 빼앗기면 사본도 지워집니다", "잠금을 켠 저장소를 쓰세요"}
	case fit == nil || (fit.Value.Lock != "direct" && fit.Value.Lock != "indirect"):
		return Axis{"unknown", "지울 수 없는지 확인하지 못했습니다", "보관하는 곳을 다시 검사하세요"}
	case fit.Value.Days < LockAtLeast:
		return Axis{"bad", fmt.Sprintf("올릴 때 저절로 붙는 잠금이 %d일뿐입니다", fit.Value.Days), "저장소의 기본 잠금을 30일로 바꾸세요"}
	case b.now.Sub(fit.At) > fitDays*24*time.Hour:
		return Axis{"unknown", fmt.Sprintf("지울 수 없는지 확인한 지 %d일 됐습니다", int(b.now.Sub(fit.At).Hours()/24)), "보관하는 곳을 다시 검사하세요"}
	}
	how := Day(fit.At) + "에 잠근 시험 파일을 지워 봤고 거절됐습니다"
	if fit.Value.Lock == "indirect" {
		how = "간접 확인: " + Day(fit.At) + "에 잠금 상태와 끝나는 날을 읽었습니다"
	}
	// 확인이 돌지 못한 것은 사흘까지 봐준다. 돌았는데 안 좋았던 것은 바로 말한다
	if floor == nil || b.now.Sub(floor.At) > 72*time.Hour {
		return Axis{"bad", "잠금 늘리기가 사흘 넘게 되지 않았습니다. " + how, "보관하는 곳을 확인하세요"}
	}
	v := floor.Value
	if v.Objects == 0 {
		return Axis{"bad", "다른 장소에 조각이 하나도 없습니다", "보관하는 곳을 확인하세요"}
	}
	if v.Unlocked > 0 {
		return Axis{"bad", fmt.Sprintf("잠기지 않은 조각이 %d개 있습니다", v.Unlocked), "잠금 늘리기를 다시 하세요"}
	}
	if v.Unextended > 0 || !v.OK {
		return Axis{"bad", fmt.Sprintf("잠금을 늘리지 못한 조각이 %d개 있습니다", v.Unextended), "잠금 늘리기를 다시 하세요"}
	}
	left := v.Floor.Sub(b.now)
	if v.Floor.IsZero() || left <= lockFloorDays*24*time.Hour {
		return Axis{"bad", fmt.Sprintf("가장 먼저 풀리는 잠금이 %s 남았습니다", Span(max(left, 0))), "잠금 늘리기를 하세요"}
	}
	return Axis{"ok", fmt.Sprintf("가장 먼저 풀리는 잠금까지 %d일. %s", int(min(left, time.Duration(fit.Value.Days)*24*time.Hour).Hours()/24), how), ""}
}

// tampered 는 누가 다른 장소의 조각을 숨기거나 덮거나, 낯선 조각을 올리거나, 사본을 지우거나, 열리지 않게 한 것을 마지막으로 안 시각이다.
// 사람이 확인해도 사실은 사라지지 않으므로, 그 뒤에 되살려 봐야 풀린다. 개수가 아니라 때를 본다. 같은 조각을 또 덮으면 개수는 그대로다.
func (b *book) tampered(store string) (at time.Time, seq int64) {
	var touched time.Time
	gone, shut := map[string]bool{}, false
	for _, c := range b.checks {
		if c.What != "lock_floor" || c.Store != store {
			continue
		}
		fresh := c.Value.Touched.After(touched) || c.Value.Shut != "" && !shut
		for _, id := range c.Value.Gone {
			fresh = fresh || !gone[id]
			gone[id] = true
		}
		if shut = c.Value.Shut != ""; fresh {
			touched, at, seq = later(touched, c.Value.Touched), c.At, c.Seq
		}
	}
	return
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func (b *book) paper() Axis {
	var opened, confirmed time.Time
	for _, c := range b.checks {
		if c.What == "paper" && b.t.PaperID != "" && c.Value.PaperID == b.t.PaperID {
			if c.Value.Opened {
				opened = c.At
			}
			if c.Value.Confirmed {
				confirmed = c.At
			}
		}
	}
	switch {
	case b.t.PaperID == "":
		return Axis{"none", "복구 종이가 없습니다", "복구 종이를 만드세요"}
	case opened.IsZero() && confirmed.IsZero():
		return Axis{"unknown", "복구 종이를 확인하지 않았습니다", "인쇄한 종이를 보고 확인 글자를 넣으세요"}
	case opened.IsZero():
		return Axis{"unknown", "복구 종이의 글자는 확인했지만 종이로 저장소를 열어 본 적이 없습니다", "종이만 보고 열어 보세요"}
	case b.now.Sub(opened) > paperDays*24*time.Hour:
		return Axis{"late", fmt.Sprintf("복구 종이로 열어 본 지 %d일 됐습니다", int(b.now.Sub(opened).Hours()/24)), "종이만 보고 다시 열어 보세요"}
	}
	return Axis{"ok", fmt.Sprintf("%s에 복구 종이로 열어 봤습니다", Day(opened)), ""}
}

func (b *book) stuck() bool {
	return slices.ContainsFunc(b.broken, func(r Reason) bool { return r.Code == "bad_record" })
}

// answer 는 첫 화면의 질문 하나에 답한다. 다른 장소의 사본만 본다.
func (b *book) answer(v Verdict) Answer {
	var far []Cell
	for _, c := range v.Cells {
		if c.Place == PlaceFar {
			far = append(far, c)
		}
	}
	name := func(c Cell) string {
		for _, it := range b.t.Items {
			if it.ID == c.Item {
				return it.Label()
			}
		}
		return c.Item
	}
	if len(b.t.Items) == 0 {
		return Answer{"gray", "nothing", "아직 지킬 것을 고르지 않았습니다", nil, Action{"add_item", "지킬 것을 고르세요", "", ""}}
	}
	if len(far) == 0 {
		return Answer{"red", "no_far", "아니요", []string{"다른 장소에 보관한 사본이 없습니다. 사무실이 사라지면 사본도 함께 사라집니다"}, Action{"add_far", "다른 장소에도 보관하기", "", ""}}
	}
	for _, step := range []struct {
		state             State
		color, code, word string
		next, text        string
	}{
		{Fail, "red", "fail", "아니요", "see", "무엇이 잘못됐는지 보기"},
		{Unknown, "gray", "unknown", "모릅니다", "drill", "지금 되살려 보기"},
		{Partial, "yellow", "partial", "일부만 확인했습니다", "see", "비교하지 못한 것 보기"},
		{Due, "yellow", "due", "다시 되살려 볼 때입니다", "drill", "지금 되살려 보기"},
	} {
		if step.state == Partial && v.Paper.State != "ok" && v.Paper.State != "late" {
			return Answer{"gray", "paper", "모릅니다", []string{v.Paper.Text}, Action{"paper", v.Paper.Fix, "", ""}}
		}
		var why []string
		var at *Cell
		for i, c := range far {
			if c.State == step.state {
				if at == nil {
					at = &far[i]
				}
				why = append(why, name(c)+": "+c.Reasons[0].Text)
			}
		}
		if at != nil {
			next := Action{step.next, step.text, at.Item, at.Store}
			if at.Reasons[0].Code == "late" {
				next.Code, next.Text = "backup", "지금 백업하기"
			} else if at.Reasons[0].Code == "sudden_change" {
				next.Code, next.Text = "see", "무엇이 바뀌었는지 보기"
			} else if b.stuck() {
				next = Action{"reset_records", "기록장을 새로 시작하기", "", ""}
			}
			return Answer{step.color, step.code, step.word, why, next}
		}
	}
	if v.Paper.State == "late" {
		return Answer{"yellow", "paper_old", "다시 되살려 볼 때입니다", []string{v.Paper.Text}, Action{"paper", v.Paper.Fix, "", ""}}
	}
	var over, lost []string
	var overAt, lostAt Cell
	for _, c := range far {
		if c.RTO.State != "met" && c.RTO.State != "unset" {
			over, overAt = append(over, name(c)+": "+c.RTO.Text), c
		}
		if c.RPO.State != "met" && c.RPO.State != "unset" {
			lost, lostAt = append(lost, name(c)+": "+c.RPO.Text), c
		}
	}
	if len(over) > 0 {
		return Answer{"yellow", "rto_over", "살릴 수 있지만 목표 시간을 넘깁니다", append(over, lost...), Action{"goal", overAt.RTO.Fix, overAt.Item, overAt.Store}}
	}
	if len(lost) > 0 {
		return Answer{"yellow", "rpo_over", "살릴 수 있지만 잃는 자료가 목표를 넘깁니다", lost, Action{"goal", lostAt.RPO.Fix, lostAt.Item, lostAt.Store}}
	}
	for _, s := range b.t.Stores {
		if l := v.Locks[s.ID]; s.Place == PlaceFar && l.State != "ok" {
			return Answer{"yellow", "lock", "살릴 수 있습니다. 다만 저장소 열쇠를 빼앗기면 백업도 지워질 수 있습니다", []string{l.Text}, Action{"lock", l.Fix, "", s.ID}}
		}
	}
	a := Answer{"green", "yes", "예", nil, Action{"none", "지금 할 일이 없습니다", "", ""}}
	for _, s := range b.t.Stores {
		if t, _ := b.tampered(s.ID); s.Place == PlaceFar && !t.IsZero() {
			a.Next = Action{"see", "저장소의 열쇠를 바꾸고, 새 자리로 다시 복사하기", "", s.ID}
		}
	}
	for _, c := range far {
		a.Reasons = append(a.Reasons, fmt.Sprintf("%s: %s", name(c), c.Word))
		for _, d := range c.Declared {
			a.Reasons = append(a.Reasons, name(c)+": "+d)
		}
		if c.RPO.State == "unset" || c.RTO.State == "unset" {
			a.Reasons = append(a.Reasons, name(c)+": 목표 미설정")
		}
	}
	return a
}

// Label 은 화면에 보일 이름이다.
func (it Item) Label() string {
	return strings.Map(func(r rune) rune { // 이름에 줄바꿈을 넣어 결과 한 줄을 지어낼 수 있다
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) { // 글 방향을 뒤집는 글자로도 이름을 속일 수 있다
			return ' '
		}
		return r
	}, it.label())
}

func (it Item) label() string {
	switch {
	case it.Name != "":
		return it.Name
	case it.Scope.Path != "":
		return it.Scope.Path
	}
	return it.ID
}

func abs(n int64) int64 { return max(n, -n) }
