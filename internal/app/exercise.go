package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/drill"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/paper"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/report"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/rescue"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/third_party"
)

// 재해 훈련. 훈련과 진짜 재해가 같은 순서표를 쓴다. 다른 것은 되살리는 자리뿐이다: 훈련은 시험 칸에서 견주고 지우고, 진짜는 새 폴더에 남긴다.
// 저장소는 사람이 종이를 보고 친 값으로만 연다. 그 값은 적어 두지 않으므로 일꾼이 꺼지면 다시 쳐야 한다.
// 저장소를 여는 동안에는 엔진의 임시 설정(0600)에 열쇠가 들어 있고, 닫으면 지운다. 평소의 열쇠와 같다.

var errNoExercise = errors.New("지금 하고 있는 훈련이 없습니다")

func (a *App) exercisePath(id string) string { return a.path("exercises", id+".json") }

// loadExercise 는 하다 만 훈련이 있으면 이어서 할 수 있게 읽는다.
func (a *App) loadExercise() {
	l, _ := os.ReadDir(a.path("exercises"))
	for i := len(l) - 1; i >= 0; i-- {
		id, ok := strings.CutSuffix(l[i].Name(), ".json")
		if e, _, err := a.readExercise(id); ok && err == nil && e.End.IsZero() && e.Whole() && (a.ex == nil || e.Start.After(a.ex.Start)) {
			a.ex = &e
		}
	}
	if a.ex == nil {
		return
	}
	for i := range a.ex.Steps {
		if s := &a.ex.Steps[i]; s.State == "doing" && a.ex.Plan.Steps[i].Action == core.ActRestore {
			s.State, s.End, s.Note = "failed", a.now(), "되살리는 도중에 노아가 꺼졌습니다"
		}
	}
}

func (a *App) readExercise(id string) (e core.Exercise, digest string, err error) {
	if !core.ValidID(id) {
		return e, "", errors.New("그런 훈련 기록이 없습니다")
	}
	b, err := os.ReadFile(a.exercisePath(id))
	if err != nil {
		return e, "", errors.New("그런 훈련 기록이 없습니다")
	}
	if err = core.Strict(b, core.FormatExercise, &e); err == nil && (e.ID != id || len(e.Steps) != len(e.Plan.Steps)) {
		err = core.ErrBadData
	}
	h := sha256.Sum256(b)
	return e, hex.EncodeToString(h[:]), err
}

func (a *App) saveExercise(e *core.Exercise) (digest string, err error) {
	if err = os.MkdirAll(a.path("exercises"), 0o700); err != nil {
		return
	}
	b, err := json.MarshalIndent(e, "", " ")
	if err != nil {
		return
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:]), writeFile(a.exercisePath(e.ID), b)
}

// Plan 은 지금 쓰는 순서표와, 거기에 없는 항목이다. 고친 적이 없으면 기본 순서표다.
func (a *App) Plan() (p core.Plan, lacks []string) {
	t := a.Target()
	b, err := os.ReadFile(a.path("plan.json"))
	if err != nil || core.Strict(b, core.FormatPlan, &p) != nil || p.Check(t) != nil { // 없앤 항목이 남아 있어도 기본으로 돌아간다
		return core.DefaultPlan(t), nil
	}
	return p, p.Lacks(t)
}

// SetPlan 은 순서표를 고쳐 둔다. 다음 훈련부터 쓴다. 비우면 기본으로 돌아간다.
func (a *App) SetPlan(p core.Plan) error {
	if len(p.Steps) == 0 {
		if err := os.Remove(a.path("plan.json")); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	p.Format = core.FormatPlan
	if err := p.Check(a.Target()); err != nil {
		return err
	}
	b, err := json.MarshalIndent(p, "", " ")
	if err != nil {
		return err
	}
	return writeFile(a.path("plan.json"), b)
}

func who() string {
	if u := os.Getenv("USER"); u != "" {
		return u
	}
	return "이 컴퓨터의 사용자"
}

// StartExercise 는 순서표의 첫 단계다. 재해가 난 때를 비우면 지금이다.
func (a *App) StartExercise(realOne bool, since time.Time) (core.Exercise, error) {
	a.exMu.Lock()
	defer a.exMu.Unlock()
	if a.ex != nil {
		return *a.ex, errors.New("하고 있는 훈련이 있습니다. 그것을 끝내거나 그만둔 다음 시작하세요")
	}
	t := a.Target()
	if len(t.Items) == 0 || len(t.Stores) == 0 {
		return core.Exercise{}, errors.New("지킬 것과 보관하는 곳을 먼저 정하세요")
	}
	now := a.now()
	if since.After(now) {
		return core.Exercise{}, errors.New("재해가 난 때가 지금보다 뒤입니다")
	}
	if since.IsZero() {
		since = now
	}
	p, _ := a.Plan()
	h := a.plat.Describe()
	e := &core.Exercise{Format: core.FormatExercise, ID: core.NewID("e"), Target: t.ID, Name: t.Name, Real: realOne, Since: since.UTC(), Start: now.UTC(), By: who(),
		Machine: core.Machine{CPUs: h.CPUs, MemoryMB: h.MemoryMB, OS: h.OS, Link: "unknown"}, Plan: p, Items: []core.ItemLog{}}
	for i, s := range p.Steps {
		e.Steps = append(e.Steps, core.StepLog{ID: s.ID, State: "waiting"})
		if s.Action == core.ActTell {
			e.Steps[i] = core.StepLog{ID: s.ID, State: "done", Start: since.UTC(), End: now.UTC(), By: e.By}
		}
	}
	for _, planned := range []bool{true, false} { // 지키는 것은 모두 적어 둔다. 순서표에 없거나 되살리지 못한 것이 보고서에서 빠지면, 모두 된 것으로 읽힌다
		for _, s := range p.Steps {
			if i := slices.IndexFunc(t.Items, func(it core.Item) bool { return it.ID == s.Item }); planned && s.Action == core.ActRestore && i >= 0 {
				e.Items = append(e.Items, core.ItemLog{Item: s.Item, Name: t.Items[i].Label(), Goal: t.Items[i].Goal, Text: core.NotYet})
			}
		}
		for _, it := range t.Items {
			if !planned && !slices.ContainsFunc(e.Items, func(l core.ItemLog) bool { return l.Item == it.ID }) {
				e.Items = append(e.Items, core.ItemLog{Item: it.ID, Name: it.Label(), Goal: it.Goal, Text: core.NotInPlan})
			}
		}
	}
	a.ex, a.exPaper = e, nil
	return *e, a.advance()
}

// Exercise 는 지금 하고 있는 훈련과, 종이로 연 채인지다.
func (a *App) Exercise() (e *core.Exercise, open bool) {
	a.exMu.Lock()
	defer a.exMu.Unlock()
	if a.ex == nil {
		return nil, false
	}
	return clone(a.ex), a.exPaper != nil
}

func clone(e *core.Exercise) *core.Exercise {
	c := *e
	c.Steps, c.Items = slices.Clone(e.Steps), slices.Clone(e.Items)
	return &c
}

// advance 는 기다리던 것이 다 끝난 단계를 시작한다. a.exMu를 잡고 부른다.
func (a *App) advance() error {
	e := a.ex
	over := func(id string) bool {
		return slices.ContainsFunc(e.Steps, func(l core.StepLog) bool {
			return l.ID == id && (l.State == "done" || l.State == "failed" || l.State == "skipped")
		})
	}
	for i, s := range e.Plan.Steps {
		l := &e.Steps[i]
		if l.State != "waiting" || slices.ContainsFunc(s.After, func(id string) bool { return !over(id) }) {
			continue
		}
		switch s.Action {
		case core.ActRestore:
			if !e.Allowed() || a.exPaper == nil {
				continue // 승인받은 내용과 달라졌거나, 노아가 꺼졌다 켜져 종이의 값을 잊었다
			}
			l.State, l.Start, l.End, l.Note, l.By = "doing", a.now().UTC(), time.Time{}, "", "노아"
			a.enqueue(a.restoreStep(*clone(e), *a.exPaper, s))
		case core.ActReport:
			l.State, l.Start, l.End, l.By = "done", a.now().UTC(), a.now().UTC(), "노아"
			return a.seal("")
		default:
			l.State, l.Start = "doing", a.now().UTC()
		}
	}
	_, err := a.saveExercise(e)
	return err
}

// seal 은 훈련을 끝내고, 기록의 해시를 기록장에 적는다. 뒤에 파일을 고치면 드러난다. a.exMu를 잡고 부른다.
func (a *App) seal(result string) error {
	e := a.ex
	e.End = a.now().UTC()
	for i, s := range e.Plan.Steps {
		k := slices.IndexFunc(e.Items, func(l core.ItemLog) bool { return l.Item == s.Item && l.Text == core.NotYet })
		if s.Action != core.ActRestore || k < 0 {
			continue
		}
		if e.Items[k].Text = "되살리지 않았습니다"; e.Steps[i].State == "failed" {
			e.Items[k].Text = "되살리지 못했습니다"
		}
		if n := e.Steps[i].Note; n != "" {
			e.Items[k].Text += ": " + n
		}
	}
	if e.Result = result; result == "" {
		e.Result = e.Summary()
	}
	sum, err := a.saveExercise(e)
	if err != nil {
		return err
	}
	c := core.Check{Target: e.Target, Store: e.Store, What: "exercise", At: a.now(), Value: core.CheckValue{Run: e.ID, Digest: sum, OK: e.Result == core.ResOK, By: e.By, Reason: e.Result}}
	for _, l := range e.Items {
		if !l.Ready.IsZero() {
			c.Value.Took = append(c.Value.Took, core.Taken{Item: l.Item, Seconds: e.Took(l).Seconds()})
		}
	}
	a.ex, a.exPaper = nil, nil
	return a.record(core.Evidence{Check: &c})
}

// lookFor 는 지난 모습을 찾아보는 데 쓰는 시간이다. 사람이 화면 앞에서 기다린다.
const lookFor = 5 * time.Minute

// OpenExercise 는 사람이 종이를 보고 친 값만으로 저장소를 연다. 이 컴퓨터에 저장된 암호와 열쇠는 쓰지 않는다.
func (a *App) OpenExercise(ctx context.Context, id, password, access, secret string) error {
	a.exMu.Lock()
	defer a.exMu.Unlock()
	if a.ex == nil {
		return errNoExercise
	}
	if err := a.thisPaper(id); err != nil {
		return err
	}
	pw, err := paper.Read(password)
	if err != nil {
		return err
	}
	t := a.Target()
	s, err := a.store("")
	for _, o := range t.Stores {
		if o.Place == core.PlaceFar {
			s, err = o, nil
		}
	}
	if err != nil {
		return err
	}
	pin := third_party.PinnedEngine()
	p := paper.Paper{Format: core.FormatPaper, ID: t.PaperID, Name: t.Name, Target: t.ID, Store: paper.PlaceOf(s), Password: pw, AccessKey: strings.TrimSpace(access), SecretKey: strings.Join(strings.Fields(secret), ""),
		Engine: paper.Engine{Name: pin.Name, Version: pin.Version, URL: pin.File.URL, Archive: pin.File.ArchiveSHA256, SHA256: pin.File.SHA256}}
	for _, it := range t.Items {
		p.Items = append(p.Items, paper.Item{ID: it.ID, Name: it.Label(), Kind: it.Kind, Rank: it.Rank})
	}
	was := a.ex.ID
	moved := errors.New("이 훈련을 시작한 뒤로 보관하는 곳이 바뀌었습니다. 그만두고 새로 시작하세요")
	other := func(e *core.Exercise) bool { return e.Store != "" && (e.Store != s.ID || e.Where != s.Where()) } // 앞에서 연 곳에 승인이 묶여 있다
	if other(a.ex) {
		return moved
	}
	m, late, err := a.lookAt(ctx, p)
	e := a.ex
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case e == nil || e.ID != was:
		return errNoExercise
	case other(e): // 찾는 사이에 다른 창에서 새 종이로 먼저 열었다
		return moved
	case late:
		return errors.New("저장소의 지난 모습이 너무 많아 다 보지 못했습니다. 새 컴퓨터에서 하듯 종이의 drc rescue로 되살리세요")
	case err != nil:
		return err
	case len(m.Found) == 0:
		return errors.New("열렸지만 되살릴 사본이 없습니다")
	}
	hints := m.Hints
	if m.Touched {
		a.exLock = a.KeepLocks(s.ID).ID // 알았으면 잠금부터 늘리고, 언제 알았는지 적는다. 저장된 열쇠를 쓰지만 되살리는 데는 쓰지 않는다
	}
	if s.Kind == "s3" {
		for _, r := range a.sudden() { // 자료 쪽이 이상한 날. 되살려서 같아도 이미 망가진 자료일 수 있다
			hints = append(hints, core.Hint{At: r.Start.UTC(), Why: fmt.Sprintf("%s의 백업이 갑자기 많이 바뀌었고 아무도 확인하지 않았습니다. 그 바로 앞입니다", core.Stamp(r.Start))})
		}
	}
	i := slices.IndexFunc(e.Plan.Steps, func(s core.Step) bool { return s.Action == core.ActOpen })
	l := &e.Steps[i]
	if a.exPaper = &p; l.State != "doing" { // 노아가 꺼졌다 켜져서 다시 연 것이다
		if !m.Best.Equal(e.Best) || !slices.EqualFunc(m.Found, e.Found, func(x, y core.Seen) bool { return x.Item == y.Item && x.At.Equal(y.At) }) {
			// 그사이 누가 저장소를 건드렸다. 앞에서 승인한 것은 그 전의 모습이므로 다시 고르고 승인한다
			left := false // 다 되살렸으면 앞의 승인이 그 일의 승인이다. 그대로 둔다
			for i, s := range e.Plan.Steps {
				left = left || s.Action == core.ActRestore && (e.Steps[i].State == "waiting" || e.Steps[i].State == "failed")
			}
			if left {
				c := &e.Steps[slices.IndexFunc(e.Plan.Steps, func(s core.Step) bool { return s.Action == core.ActChoose })]
				if p := e.Approved; p != nil && len(c.Stuck) < 50 {
					c.Stuck = append(c.Stuck, core.Hint{At: a.now().UTC(), Why: fmt.Sprintf("%s이(가) %s에 한 승인(%.12s…)을 풀었습니다. 그 뒤에 저장소가 건드려졌습니다", p.By, core.Stamp(p.At), p.Hash)})
				}
				e.Hints, e.Best, e.Found, e.Choice.At, e.Choice.Auto, e.Approved = hints, m.Best, m.Found, m.Best, true, nil
				c.State, c.End = "doing", time.Time{}
			}
		}
		return a.advance()
	}
	e.Store, e.Place, e.Where, e.PaperID, e.Hints, e.Choice.At = s.ID, s.Place, s.Where(), t.PaperID, hints, m.Best
	e.Machine.Link, e.Best, e.Found, e.Choice.Auto = link(s), m.Best, m.Found, true
	l.State, l.End, l.By = "done", a.now().UTC(), who()
	c := core.Check{Target: t.ID, What: "paper", At: a.now(), Value: core.CheckValue{PaperID: t.PaperID, Opened: true, Confirmed: true}}
	return errors.Join(a.advance(), a.record(core.Evidence{Check: &c}))
}

// lookAt 은 a.exMu를 놓고 찾는다. 찾는 동안에도 화면은 움직인다. 남이 건드린 저장소를 읽다 패닉이 나도 자물쇠의 짝은 맞는다.
func (a *App) lookAt(ctx context.Context, p paper.Paper) (m rescue.Moment, late bool, err error) {
	a.exMu.Unlock()
	defer a.exMu.Lock()
	look, stop := context.WithTimeout(ctx, lookFor)
	defer stop()
	m, err = rescue.Look(look, rescue.Options{Paper: p, Engine: a.eng})
	return m, look.Err() != nil && ctx.Err() == nil, err
}

// sudden 은 갑자기 바뀌었는데 사람이 확인하지 않은 백업들이다.
func (a *App) sudden() (out []core.Run) {
	acked := map[string]bool{}
	evs := a.Evidence()
	for _, e := range evs {
		if e.Check != nil && e.Check.What == "ack" {
			acked[e.Check.Value.Run] = true
		}
	}
	for _, e := range evs {
		if e.Run != nil && e.Run.Job == "backup" && e.Run.SuddenChange && !acked[e.Run.ID] {
			out = append(out, *e.Run)
		}
	}
	return tail(out, 3)
}

// ChooseExercise 는 되살릴 때와 자리를 고른다. 고르면 전의 승인은 효력이 없다. 화면에 보일 해시를 준다.
func (a *App) ChooseExercise(q core.Choice) (hash string, err error) {
	a.exMu.Lock()
	defer a.exMu.Unlock()
	e := a.ex
	if e == nil {
		return "", errNoExercise
	}
	if e.Store == "" {
		return "", errors.New("먼저 종이로 저장소를 여세요")
	}
	i := slices.IndexFunc(e.Plan.Steps, func(s core.Step) bool { return s.Action == core.ActChoose })
	for k, s := range e.Plan.Steps {
		if s.Action == core.ActRestore && (e.Steps[k].State == "doing" || e.Steps[k].State != "waiting" && e.Steps[i].State != "doing") { // 다시 열어 승인이 풀렸으면 남은 것을 다시 고른다
			return "", errors.New("되살리기를 이미 시작했습니다. 다른 때로 하려면 그만두고 새로 시작하세요")
		}
	}
	now := a.now()
	if q.At.After(now) || q.DBAt.After(now) {
		return "", errors.New("지금보다 뒤의 시각입니다")
	}
	if !q.At.IsZero() && e.Place != core.PlaceFar {
		return "", errors.New("지난 시각의 모습으로 여는 것은 다른 장소에서만 됩니다")
	}
	if !e.Real && (!q.DBAt.IsZero() || q.Into != "") {
		return "", errors.New("훈련은 사본 전체를 시험 칸에서 견주고 지웁니다. DB를 되돌릴 시각과 되살릴 자리는 진짜 재해에서만 정합니다")
	}
	if e.Real {
		if q.Into, err = real(q.Into); err != nil {
			return "", errors.New("되살릴 폴더를 넣을 자리를 정하세요")
		}
		if st, err := os.Stat(q.Into); err != nil || !st.IsDir() {
			return "", errors.New("되살릴 폴더를 넣을 자리가 없습니다")
		}
	}
	q.At, q.DBAt = utc(q.At), utc(q.DBAt)
	q.Auto = q.At.Equal(e.Best)
	e.Choice, e.Approved = q, nil
	e.Steps[i].State, e.Steps[i].End = "doing", time.Time{}
	_, err = a.saveExercise(e)
	return e.Hash(), err
}

func utc(t time.Time) time.Time {
	if t.IsZero() {
		return time.Time{}
	}
	return t.UTC()
}

// ApproveExercise 는 화면에 보인 그 내용만 승인한다. 그사이 하나라도 바뀌었으면 해시가 달라 거절된다.
func (a *App) ApproveExercise(hash string) error {
	a.exMu.Lock()
	defer a.exMu.Unlock()
	e := a.ex
	if e == nil {
		return errNoExercise
	}
	i := slices.IndexFunc(e.Plan.Steps, func(s core.Step) bool { return s.Action == core.ActChoose })
	if e.Steps[i].State != "doing" {
		return errors.New("지금은 승인할 차례가 아닙니다")
	}
	if e.Real && e.Choice.Into == "" {
		return errors.New("되살릴 폴더를 넣을 자리를 먼저 정하세요")
	}
	if hash != e.Hash() {
		return errors.New("화면에 보인 것과 지금 내용이 다릅니다. 다시 읽고 승인하세요")
	}
	now := a.now().UTC()
	e.Approved = &core.Approval{Hash: hash, At: now, By: who()}
	e.Steps[i].State, e.Steps[i].End, e.Steps[i].By = "done", now, who()
	return a.advance()
}

// StepExercise 는 사람이 단계를 넘기는 일이다: done, skip, stuck, retry. 건너뛰거나 막히면 까닭을 적는다.
func (a *App) StepExercise(id, do, note string) error {
	a.exMu.Lock()
	defer a.exMu.Unlock()
	e := a.ex
	if e == nil {
		return errNoExercise
	}
	i := slices.IndexFunc(e.Steps, func(l core.StepLog) bool { return l.ID == id })
	if i < 0 {
		return errors.New("그런 단계가 없습니다")
	}
	if note = strings.TrimSpace(note); utf8.RuneCountInString(note) > 500 {
		return errors.New("까닭은 500글자 안으로 적으세요")
	}
	s, l, now := e.Plan.Steps[i], &e.Steps[i], a.now().UTC()
	switch do {
	case "done":
		if s.Action != core.ActPerson || l.State != "doing" {
			return errors.New("지금 사람이 끝낼 수 있는 단계가 아닙니다")
		}
		l.State, l.End, l.Note, l.By = "done", now, note, who()
	case "stuck":
		if note == "" {
			return errors.New("어디서 막혔는지 적으세요")
		}
		if l.State != "doing" || len(l.Stuck) >= 50 {
			return errors.New("하고 있는 단계가 아닙니다")
		}
		l.Stuck = append(l.Stuck, core.Hint{At: now, Why: note})
	case "skip":
		if note == "" {
			return errors.New("왜 건너뛰는지 적으세요. 보고서에 남습니다")
		}
		if s.Action != core.ActPerson && s.Action != core.ActRestore || l.State == "done" || l.State == "skipped" || s.Action == core.ActRestore && l.State == "doing" {
			return errors.New("건너뛸 수 없는 단계입니다")
		}
		if l.Start.IsZero() {
			l.Start = now
		}
		l.State, l.End, l.Note, l.By = "skipped", now, note, who()
	case "retry":
		if s.Action != core.ActRestore || l.State != "failed" {
			return errors.New("다시 할 수 있는 단계가 아닙니다")
		}
		if a.exPaper == nil {
			return errors.New("노아가 다시 켜졌습니다. 종이의 값을 다시 넣은 다음 하세요")
		}
		if len(l.Stuck) < 50 { // 다시 해서 되더라도, 앞에서 안 된 것은 보고서에 남는다
			l.Stuck = append(l.Stuck, core.Hint{At: l.End, Why: "앞에서 안 됐습니다: " + l.Note})
		}
		l.State = "waiting"
	default:
		return errors.New("모르는 부탁입니다")
	}
	return a.advance()
}

// StopExercise 는 도중에 그만둔다. 그만둔 것도 기록에 남는다.
func (a *App) StopExercise(note string) error {
	a.exMu.Lock()
	defer a.exMu.Unlock()
	if a.ex == nil {
		return errNoExercise
	}
	if note = strings.TrimSpace(note); note == "" || utf8.RuneCountInString(note) > 500 {
		return errors.New("왜 그만두는지 적으세요. 보고서에 남습니다")
	}
	a.mu.Lock()
	for _, j := range a.jobs {
		if j.Kind == "exercise" && j.cancel != nil {
			j.cancel()
		}
	}
	a.jobs = slices.DeleteFunc(a.jobs, func(j *Job) bool {
		if j.Kind != "exercise" || !j.Start.IsZero() {
			return false
		}
		j.Error, j.End = "그만두었습니다", a.now()
		a.finish(j)
		return true
	})
	a.mu.Unlock()
	for i := range a.ex.Steps {
		if l := &a.ex.Steps[i]; l.State == "doing" || l.State == "waiting" {
			if l.State, l.End = "skipped", a.now().UTC(); l.Start.IsZero() {
				l.Start = l.End
			}
			l.Note = "그만둠: " + note
		}
	}
	return a.seal(core.ResInterrupted)
}

// dropped 는 줄에 서 있던 되살리기를 사람이 멈췄을 때 그 단계를 실패로 돌린다. 그대로 두면 "하는 중"에 갇혀 다시 할 수도 건너뛸 수도 없다.
func (a *App) dropped(j *Job) {
	a.exMu.Lock()
	defer a.exMu.Unlock()
	if a.ex == nil || a.ex.ID != j.Snap {
		return
	}
	for i, s := range a.ex.Plan.Steps {
		if l := &a.ex.Steps[i]; s.Action == core.ActRestore && s.Item == j.Item && l.State == "doing" {
			l.State, l.End, l.Note = "failed", a.now().UTC(), j.Error
			_ = a.advance()
		}
	}
}

// restoreStep 은 항목 하나를 되살려 견주는 일이다. 종이의 값만 쓴다.
func (a *App) restoreStep(e core.Exercise, p paper.Paper, s core.Step) *Job {
	return &Job{Kind: "exercise", Item: s.Item, Store: e.Store, Snap: e.ID, anew: true, do: func(ctx context.Context, j *Job) (any, error) {
		a.exMu.Lock()
		first := a.exLock
		a.exMu.Unlock()
		if first != "" { // 건드려진 것을 적은 뒤에 되살려야 근거가 된다. 다른 큰 복사가 돌고 있으면 오래 기다리지 않는다
			a.step(j, "저장소의 잠금부터 늘립니다")
			w, stop := context.WithTimeout(ctx, 2*time.Minute)
			got, err := a.Wait(w, first)
			stop()
			if !e.Real && err == nil && !got.Start.IsZero() && got.End.IsZero() { // 늘리고 있으면 끝을 기다린다. 먼저 시작하면 되살려도 근거가 되지 않는다. 진짜 재해에서는 되살리기가 먼저다
				w, stop := context.WithTimeout(ctx, 30*time.Minute)
				_, _ = a.Wait(w, first)
				stop()
			}
		}
		it, err := a.item(s.Item)
		l := core.ItemLog{Item: s.Item, Name: s.Item}
		if err == nil {
			l.Name, l.Goal = it.Label(), it.Goal
			if e.Real {
				l, err = a.realRestore(ctx, j, e, p, it)
			} else {
				var d core.Drill
				d, err = a.exerciseDrill(ctx, j, it, e, p.Secrets())
				l.Drill, l.OK, l.Text = &d, d.Result == core.ResOK, core.DrillText(d)
				if d.Result == core.ResOK || d.Result == core.ResPartial {
					l.Ready = a.now().UTC()
				}
			}
		}
		if err != nil {
			text, _ := explain(err)
			l.OK, l.Ready, l.Text = false, time.Time{}, "되살리지 못했습니다: "+text
		}
		a.exMu.Lock()
		defer a.exMu.Unlock()
		if a.ex == nil || a.ex.ID != e.ID { // 그사이 그만두었다
			return l, err
		}
		if k := slices.IndexFunc(a.ex.Items, func(x core.ItemLog) bool { return x.Item == l.Item }); k >= 0 {
			a.ex.Items[k] = l
		} else {
			a.ex.Items = append(a.ex.Items, l)
		}
		i := slices.IndexFunc(a.ex.Steps, func(x core.StepLog) bool { return x.ID == s.ID })
		x := &a.ex.Steps[i]
		x.End, x.State, x.Note = a.now().UTC(), "done", l.Text
		if l.Ready.IsZero() {
			x.State = "failed"
		}
		return l, errors.Join(err, a.advance())
	}}
}

// exerciseDrill 은 종이에서 온 열쇠로 되살려 견준다.
func (a *App) exerciseDrill(ctx context.Context, j *Job, it core.Item, e core.Exercise, sec engine.Secrets) (core.Drill, error) {
	s, err := a.store(e.Store)
	if err == nil && s.Where() != e.Where {
		err = errors.New("승인한 뒤로 보관하는 곳의 자리가 바뀌었습니다. 그만두고 새로 시작하세요")
	}
	if err != nil {
		return core.Drill{}, err
	}
	return a.drillOnce(ctx, j, it, s, "", e.Opens(it.ID), "disaster", sec)
}

// realRestore 는 진짜 재해다. drc rescue와 같은 길로, 새 폴더에 되살려 남긴다. 켜는 것은 사람이 한다.
func (a *App) realRestore(ctx context.Context, j *Job, e core.Exercise, p paper.Paper, it core.Item) (core.ItemLog, error) {
	l := core.ItemLog{Item: it.ID, Name: it.Label(), Goal: it.Goal}
	if at, err := real(e.Choice.Into); err != nil || at != e.Choice.Into { // 승인한 뒤에 링크로 바뀌었다
		return l, errors.New("승인한 자리가 없어졌거나 이제 다른 곳을 가리킵니다")
	}
	into, err := a.freshDir(e.Choice.Into, "재해 복구 "+it.Label(), a.now())
	if err != nil {
		return l, err
	}
	if filepath.Dir(into.Path()) != e.Choice.Into { // 확인하고 만드는 사이에 바뀌었다
		_ = os.Remove(into.Path())
		return l, errors.New("승인한 자리가 이제 다른 곳을 가리킵니다")
	}
	o := rescue.Options{Paper: p, Engine: a.eng, Into: into.Path(), Item: it.ID, Before: e.Choice.At, At: e.Choice.DBAt, Host: drill.Host{Plat: a.plat, Programs: a.o.Programs}, Say: func(t string) { a.step(j, t) }}
	if it.DB != nil {
		if _, err := os.Stat(it.DB.BinDir); err == nil {
			o.Bins = map[string]string{it.Kind: it.DB.BinDir, "xtrabackup": it.DB.ToolDir}
		}
	}
	if e.Choice.Auto { // drc rescue와 똑같이 새 자료부터 찾아 간다
		o.Before = time.Time{}
	}
	run, done := a.spare(ctx, "")
	rs, err := rescue.Run(run, o)
	if err = done(err); err != nil {
		return l, err
	}
	i := slices.IndexFunc(rs, func(r rescue.Result) bool { return r.Item == it.ID })
	if i < 0 {
		return l, errors.New("이 항목의 사본이 없습니다")
	}
	rs[i].Goal, rs[i].Name = it.Goal, it.Label()
	return rs[i].Log(core.From{Store: e.Store, Place: e.Place, Where: e.Where}, e.Machine), nil
}

// PastExercise 는 목록에 보일 만큼만 담은 훈련 기록이다.
type PastExercise struct {
	ID       string    `json:"id"`
	Real     bool      `json:"real"`
	Start    time.Time `json:"start"`
	End      time.Time `json:"end"`
	Result   string    `json:"result"`
	Headline string    `json:"headline"`
	Sealed   bool      `json:"sealed"` // 기록장에 적은 해시와 같다
}

// Exercises 는 끝난 훈련들과, 끝나지 않았는데 이어서 할 수 없는 것들이다. 가장 새 것이 앞이다.
func (a *App) Exercises() []PastExercise {
	out, now := []PastExercise{}, ""
	if e, _ := a.Exercise(); e != nil {
		now = e.ID
	}
	l, _ := os.ReadDir(a.path("exercises"))
	for _, f := range l {
		id, ok := strings.CutSuffix(f.Name(), ".json")
		if !ok || !core.ValidID(id) {
			continue
		}
		e, sum, err := a.readExercise(id)
		switch {
		case err != nil:
			out = append(out, PastExercise{ID: id, Result: core.ResInterrupted, Headline: "훈련 기록이 상해 읽을 수 없습니다"})
		case !e.End.IsZero():
			out = append(out, PastExercise{e.ID, e.Real, e.Start, e.End, e.Result, e.Headline(), a.sealed(id) == sum})
		case id != now: // 하던 것인데 잇지 못했다. 말없이 사라지면 안 된다
			out = append(out, PastExercise{ID: e.ID, Real: e.Real, Start: e.Start, Result: core.ResInterrupted, Headline: "끝나지 않은 훈련입니다. 기록이 상해 이어서 할 수 없습니다. 새로 시작하세요"})
		}
	}
	slices.SortFunc(out, func(a, b PastExercise) int { return b.Start.Compare(a.Start) })
	return out[:min(len(out), 100)]
}

func (a *App) sealed(id string) (digest string) {
	for _, e := range a.Evidence() {
		if c := e.Check; c != nil && c.What == "exercise" && c.Value.Run == id {
			digest = c.Value.Digest
		}
	}
	return
}

// Report 는 한 장 보고서(HTML)와 표(CSV)다. 실패한 훈련도 똑같이 나온다. 하고 있는 훈련이면 지금까지의 것이다.
func (a *App) Report(id string) (html, csv string, err error) {
	e, sum, err := a.readExercise(id)
	if err != nil {
		return "", "", err
	}
	note := ""
	switch {
	case e.End.IsZero():
		note = "아직 끝나지 않은 훈련입니다."
	case a.sealed(id) == "":
		note = "이 기록의 해시가 기록장에 없습니다. 뒤에 고쳤는지 알 수 없습니다."
	case a.sealed(id) != sum:
		note = "이 기록은 훈련이 끝난 뒤에 바뀌었습니다. 믿지 마세요."
	}
	if html, err = report.HTML(e, Version, note); err != nil {
		return "", "", err
	}
	return html, report.CSV(e, note), nil
}
