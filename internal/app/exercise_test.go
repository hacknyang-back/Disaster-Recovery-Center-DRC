//go:build linux

package app

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/paper"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/s3/s3test"
)

func (w *world) words(p paper.Paper) (id, pw string) {
	for _, l := range paper.Lines(p.Password) {
		pw += strings.Join(l, " ") + "\n"
	}
	return p.ID[len(p.ID)-4:], pw
}

func (w *world) restored() core.Exercise {
	w.t.Helper()
	for end := time.Now().Add(3 * time.Minute); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		e, _ := w.a.Exercise()
		if e == nil {
			w.t.Fatal("훈련이 사라졌다")
		}
		if l := e.Steps[3]; l.State == "done" || l.State == "failed" {
			return *e
		}
	}
	w.t.Fatal("되살리기가 끝나지 않는다")
	return core.Exercise{}
}

// 훈련 한 번: 종이의 값만으로 열고, 승인한 내용대로만 되살리고, 끝나면 고칠 수 없게 적는다.
func TestExercise(t *testing.T) {
	w := newWorld(t)
	w.now = time.Now()
	srv := s3test.New(t, 30, farPrefix)
	w.ok(w.a.Backup(w.item))
	far, _ := w.far(srv, true)
	w.ok(w.a.Copy(far))
	_, p, err := w.a.MakePaper("")
	must(t, err)
	id, pw := w.words(p)
	must(t, w.a.change(func(q *core.Target) error { q.Items[0].Goal = core.Goal{RPOMin: 60, RTOMin: 30}; return nil }))

	// 이 컴퓨터에 저장된 읽기 열쇠가 없어도 되어야 한다. 종이의 값만 쓴다
	must(t, w.a.plat.DeleteSecret(far+keyRead+".access"))
	must(t, w.a.plat.DeleteSecret(far+keyRead+".secret"))

	since := time.Now().Add(-10 * time.Minute)
	_, err = w.a.StartExercise(false, since)
	must(t, err)
	if _, err := w.a.StartExercise(false, since); err == nil {
		t.Error("훈련을 겹쳐 시작한다")
	}
	if _, err := w.a.ChooseExercise(core.Choice{}); err == nil {
		t.Error("열지 않고 고른다")
	}
	for name, v := range map[string][4]string{"종이 번호": {"zzzz", pw, p.AccessKey, p.SecretKey}, "암호": {id, strings.Repeat("a", 32), p.AccessKey, p.SecretKey}, "열쇠": {id, pw, p.AccessKey, "wrong"}} {
		if w.a.OpenExercise(ctx, v[0], v[1], v[2], v[3]) == nil {
			t.Errorf("틀린 %s로 열린다", name)
		}
	}
	must(t, w.a.OpenExercise(ctx, id, pw, p.AccessKey, p.SecretKey))
	e, _ := w.a.Exercise()
	old := e.Hash()
	if len(e.Hints) != 0 || !e.Choice.At.IsZero() {
		t.Errorf("멀쩡한 저장소인데: %+v", e.Hints)
	}
	if _, err := w.a.ChooseExercise(core.Choice{Into: t.TempDir()}); err == nil {
		t.Error("훈련인데 되살릴 자리를 받는다")
	}
	time.Sleep(1100 * time.Millisecond)
	w.now = time.Now()
	hash, err := w.a.ChooseExercise(core.Choice{At: time.Now().Add(-time.Second)})
	must(t, err)
	if hash == old || w.a.ApproveExercise(old) == nil {
		t.Fatal("바뀌기 전의 것을 승인할 수 있다")
	}
	if e, _ := w.a.Exercise(); e.Steps[3].State != "waiting" {
		t.Fatal("승인하기 전에 되살린다")
	}
	must(t, w.a.ApproveExercise(hash))
	got := w.restored()
	if l := got.Items; len(l) != 1 || !l[0].OK || l[0].Drill.By != "disaster" || l[0].Drill.From.Place != core.PlaceFar {
		t.Fatalf("%+v", got.Items)
	}
	if b, _ := os.ReadFile(w.a.exercisePath(got.ID)); strings.Contains(string(b), p.SecretKey) || strings.Contains(string(b), p.Password) {
		t.Fatal("종이의 값이 훈련 기록에 남는다")
	}
	if w.a.StepExercise("look", "done", "") == nil {
		t.Error("앞 단계가 끝나기 전에 넘긴다")
	}
	if w.a.StepExercise("forget", "skip", " ") == nil {
		t.Error("까닭 없이 건너뛴다")
	}
	must(t, w.a.StepExercise("forget", "stuck", "목록을 가진 사람이 없다"))
	must(t, w.a.StepExercise("forget", "done", "0명"))
	must(t, w.a.StepExercise("look", "done", "주문 화면을 봤다"))
	if e, _ := w.a.Exercise(); e != nil {
		t.Fatalf("끝나지 않았다: %+v", e.Steps)
	}
	past := w.a.Exercises()
	if len(past) != 1 || past[0].Result != core.ResOK || !past[0].Sealed {
		t.Fatalf("%+v", past)
	}
	html, csv, err := w.a.Report(got.ID)
	must(t, err)
	for _, want := range []string{"모두 되살아났고 모두 같음", "목록을 가진 사람이 없다", "잃은 시간", "다른 장소"} {
		if !strings.Contains(html, want) || want == "잃은 시간" && !strings.Contains(csv, want) {
			t.Errorf("보고서에 %q가 없다", want)
		}
	}
	// 사람까지 넣은 시간이 목표를 넘었으면, 기계만 잰 시간이 짧아도 지킨 것이 아니다
	if c := w.farCell(); c.RTO.State != "met" {
		t.Errorf("%+v", c.RTO)
	}
	must(t, w.a.change(func(q *core.Target) error { q.Items[0].Goal.RTOMin = 5; return nil }))
	if c := w.farCell(); c.RTO.State != "over" || !strings.Contains(c.RTO.Text, "지난 훈련") {
		t.Errorf("%+v", c.RTO)
	}
	// 뒤에 고치면 드러난다
	b, err := os.ReadFile(w.a.exercisePath(got.ID))
	must(t, err)
	must(t, os.WriteFile(w.a.exercisePath(got.ID), []byte(strings.Replace(string(b), "주문 화면을 봤다", "주문 화면을 봤음", 1)), 0o600))
	if html, _, _ := w.a.Report(got.ID); !strings.Contains(html, "뒤에 바뀌었습니다") || w.a.Exercises()[0].Sealed {
		t.Error("고친 기록을 그대로 믿는다")
	}
}

// 누가 저장소를 건드렸으면 그 바로 앞을 권하고, 그대로 하면 되살아난다. 도중에 노아가 꺼지면 종이의 값을 다시 물어야 한다.
func TestExerciseAfterAnAttack(t *testing.T) {
	w := newWorld(t)
	w.now = time.Now()
	srv := s3test.New(t, 30, farPrefix)
	w.ok(w.a.Backup(w.item))
	far, _ := w.far(srv, true)
	w.ok(w.a.Copy(far))
	_, p, err := w.a.MakePaper("")
	must(t, err)
	id, pw := w.words(p)
	time.Sleep(2100 * time.Millisecond)
	srv.Wreck(farPrefix)
	w.now = time.Now()
	_, err = w.a.StartExercise(true, time.Time{})
	must(t, err)
	must(t, w.a.OpenExercise(ctx, id, pw, p.AccessKey, p.SecretKey))
	e, _ := w.a.Exercise()
	if len(e.Hints) != 1 || e.Choice.At.IsZero() || !strings.Contains(e.Hints[0].Why, "건드렸습니다") {
		t.Fatalf("건드린 것을 말하지 않는다: %+v", e.Hints)
	}
	if !e.Choice.Auto || len(e.Found) != 1 || !e.Opens(w.item).Equal(e.Best) {
		t.Fatalf("항목마다 어느 때로 열지 정하지 않았다: %+v", e.Found)
	}
	if err := w.a.ApproveExercise(e.Hash()); err == nil {
		t.Fatal("되살릴 자리를 정하지 않았는데 승인된다")
	}
	w.stop()
	w.open()
	e, open := w.a.Exercise()
	if e == nil || open {
		t.Fatal("이어서 할 수 없거나, 종이의 값이 어딘가 남아 있다")
	}
	into := t.TempDir()
	hash, err := w.a.ChooseExercise(core.Choice{At: e.Choice.At, Into: into})
	must(t, err)
	must(t, w.a.ApproveExercise(hash))
	if e, _ := w.a.Exercise(); e.Steps[3].State != "waiting" {
		t.Fatal("종이의 값이 없는데 시작한다")
	}
	must(t, w.a.OpenExercise(ctx, id, pw, p.AccessKey, p.SecretKey))
	got := w.restored()
	if l := got.Items[0]; !l.OK || l.Path == "" || !strings.HasPrefix(l.Path, into) || !l.Drill.From.OpenedAt.Equal(e.Best) {
		t.Fatalf("%+v", l)
	}
	if n, _ := filepath.Glob(filepath.Join(got.Items[0].Path, "*")); len(n) == 0 {
		t.Error("되살린 폴더가 비었다")
	}
	must(t, w.a.StopExercise("여기까지만 한다"))
	if l := w.a.Exercises(); len(l) != 1 || l[0].Result != core.ResInterrupted || !l[0].Sealed {
		t.Fatalf("%+v", l)
	}
}

// 일정표는 다른 장소의 지금 모습도 저절로 되살려 본다. 건드려진 저장소라 열리지 않는데, 그것이 훈련에서 증명한 것을 덮으면 안 된다.
// 시연을 세 번 잇다가 찾았다. 일정표가 15초마다 돌아서, 훈련이 끝난 바로 뒤에 걸리면 "예"가 "아니요"로 바뀌었다.
func TestDrillOfTheWreckAfterExercise(t *testing.T) {
	w := newWorld(t)
	w.now = time.Now()
	srv := s3test.New(t, 30, farPrefix)
	w.ok(w.a.Backup(w.item))
	far, _ := w.far(srv, true)
	w.ok(w.a.Copy(far))
	_, p, err := w.a.MakePaper("")
	must(t, err)
	id, pw := w.words(p)
	time.Sleep(2100 * time.Millisecond)
	srv.Wreck(farPrefix)
	w.now = time.Now()
	_, err = w.a.StartExercise(false, time.Time{})
	must(t, err)
	must(t, w.a.OpenExercise(ctx, id, pw, p.AccessKey, p.SecretKey))
	w.ok(w.a.KeepLocks(far)) // 건드린 것을 기록장에 적는다. 돌고 있으면 그것을 기다린다
	time.Sleep(1100 * time.Millisecond)
	w.now = time.Now()
	e, _ := w.a.Exercise()
	must(t, w.a.ApproveExercise(e.Hash()))
	if l := w.restored().Items[0]; !l.OK {
		t.Fatalf("%+v", l)
	}
	if c := w.farCell(); c.State != core.Proven {
		t.Fatalf("훈련이 됐는데 %s: %+v", c.State, c.Reasons)
	}
	w.now = time.Now()
	j, _ := w.a.Wait(ctx, w.a.Drill(w.item, far, "").ID)
	d, _ := j.Result.(core.Drill)
	if j.Error == "" || d.From.Snapshot != "" || len(d.Problems) == 0 {
		t.Fatalf("망가진 저장소의 지금 모습이 열린다: %+v", j)
	}
	t.Log(d.Problems)
	if c := w.farCell(); c.State != core.Proven {
		t.Fatalf("지금 모습이 열리지 않는다고 답이 뒤집혔다: %s %+v", c.State, c.Reasons)
	}
}

// 0.5의 점검이 찾은 길들이다.

// 승인한 저장소가 아닌 곳에서 되살리면 안 된다. 노아가 꺼졌다 켜진 사이에 보관할 곳을 바꾸면 새 종이로 다른 곳이 열렸다.
func TestApprovalSticksToTheStore(t *testing.T) {
	w := newWorld(t)
	w.now = time.Now()
	w.ok(w.a.Backup(w.item))
	_, p, err := w.a.MakePaper("")
	must(t, err)
	id, pw := w.words(p)
	_, err = w.a.StartExercise(true, time.Time{})
	must(t, err)
	must(t, w.a.OpenExercise(ctx, id, pw, "", ""))
	w.stop()
	w.open()
	hash, err := w.a.ChooseExercise(core.Choice{Into: t.TempDir()})
	must(t, err)
	must(t, w.a.ApproveExercise(hash))
	_, _, err = w.a.MoveOffice(ctx, filepath.Join(t.TempDir(), "새 자리"))
	must(t, err)
	w.ok(w.a.Backup(w.item))
	_, p, err = w.a.MakePaper("")
	must(t, err)
	id, pw = w.words(p)
	if err := w.a.OpenExercise(ctx, id, pw, "", ""); err == nil || !strings.Contains(err.Error(), "보관하는 곳이 바뀌었습니다") {
		t.Fatalf("승인하지 않은 저장소로 이어 간다: %v", err)
	}
	if e, open := w.a.Exercise(); open || e.Steps[3].State != "waiting" {
		t.Fatalf("되살리기를 시작했다: %+v", e.Steps[3])
	}
}

// 승인한 뒤 다시 열어 보니 누가 저장소를 건드렸으면, 앞의 승인은 통하지 않는다.
func TestTouchedAfterApproval(t *testing.T) {
	w := newWorld(t)
	w.now = time.Now()
	srv := s3test.New(t, 30, farPrefix)
	w.ok(w.a.Backup(w.item))
	far, _ := w.far(srv, true)
	w.ok(w.a.Copy(far))
	_, p, err := w.a.MakePaper("")
	must(t, err)
	id, pw := w.words(p)
	_, err = w.a.StartExercise(false, time.Time{})
	must(t, err)
	must(t, w.a.OpenExercise(ctx, id, pw, p.AccessKey, p.SecretKey))
	w.stop()
	w.open()
	e, _ := w.a.Exercise()
	must(t, w.a.ApproveExercise(e.Hash()))
	time.Sleep(2100 * time.Millisecond)
	srv.Wreck(farPrefix)
	time.Sleep(1100 * time.Millisecond)
	w.now = time.Now()
	must(t, w.a.OpenExercise(ctx, id, pw, p.AccessKey, p.SecretKey))
	e, _ = w.a.Exercise()
	if e.Approved != nil || e.Steps[2].State != "doing" || e.Steps[3].State != "waiting" || e.Best.IsZero() || len(e.Hints) == 0 {
		t.Fatalf("건드려지기 전의 승인으로 되살린다: %+v %+v", e.Approved, e.Steps)
	}
	if len(e.Steps[2].Stuck) != 1 || !strings.Contains(e.Steps[2].Stuck[0].Why, "풀었습니다") {
		t.Errorf("푼 승인이 기록에 없다: %+v", e.Steps[2])
	}
	hash, err := w.a.ChooseExercise(core.Choice{At: e.Best})
	must(t, err)
	must(t, w.a.ApproveExercise(hash))
	if l := w.restored().Items[0]; !l.OK {
		t.Fatalf("%+v", l)
	}
	// 다 되살린 뒤에는 저장소가 또 건드려져도, 그 일을 한 승인이 남는다
	was, _ := w.a.Exercise()
	w.stop()
	w.open()
	w.a.exMu.Lock()
	w.a.ex.Best = w.a.ex.Best.Add(-time.Hour)
	w.a.ex.Approved.Hash = w.a.ex.Hash()
	w.a.exMu.Unlock()
	must(t, w.a.OpenExercise(ctx, id, pw, p.AccessKey, p.SecretKey))
	if e, _ := w.a.Exercise(); e.Approved == nil || !e.Approved.At.Equal(was.Approved.At) || e.Steps[2].State != "done" {
		t.Errorf("되살린 일의 승인이 사라졌다: %+v %+v", e.Approved, e.Steps[2])
	}
}

type slowEng struct {
	engine.Engine
	in, out chan struct{}
	seen    atomic.Bool
}

func (e *slowEng) Open(c context.Context, r engine.Repo, s engine.Secrets, o engine.OpenOpts) (engine.Session, error) {
	x, err := e.Engine.Open(c, r, s, o)
	if e.seen.CompareAndSwap(false, true) { // 처음 여는 것만 붙잡는다
		close(e.in)
		<-e.out
	}
	return x, err
}

// 옛 종이로 여는 동안 보관할 곳을 옮기고 새 종이로 먼저 열었으면, 뒤늦게 끝난 옛 것이 여는 곳을 바꿔치지 못한다.
func TestTwoOpensAtOnce(t *testing.T) {
	w := newWorld(t)
	w.ok(w.a.Backup(w.item))
	_, p, err := w.a.MakePaper("")
	must(t, err)
	id, pw := w.words(p)
	_, err = w.a.StartExercise(true, time.Time{})
	must(t, err)
	good := w.a.eng
	slow := &slowEng{Engine: good, in: make(chan struct{}), out: make(chan struct{})}
	w.a.eng = slow
	first := make(chan error, 1)
	go func() { first <- w.a.OpenExercise(ctx, id, pw, "", "") }()
	<-slow.in
	_, _, err = w.a.MoveOffice(ctx, filepath.Join(t.TempDir(), "새 자리"))
	must(t, err)
	w.ok(w.a.Backup(w.item))
	_, p, err = w.a.MakePaper("")
	must(t, err)
	id, pw = w.words(p)
	must(t, w.a.OpenExercise(ctx, id, pw, "", ""))
	close(slow.out)
	if err := <-first; err == nil || !strings.Contains(err.Error(), "보관하는 곳이 바뀌었습니다") {
		t.Fatalf("뒤늦게 연 옛 저장소로 바뀐다: %v", err)
	}
	if e, _ := w.a.Exercise(); w.a.exPaper.Store.Path != e.Where {
		t.Errorf("보이는 곳 %s, 여는 곳 %s", e.Where, w.a.exPaper.Store.Path)
	}
}

// 상해서 이어 할 수 없는 훈련도 말없이 사라지지 않는다.
func TestBrokenExerciseIsShown(t *testing.T) {
	w := newWorld(t)
	e, err := w.a.StartExercise(true, time.Time{})
	must(t, err)
	if l := w.a.Exercises(); len(l) != 0 {
		t.Fatalf("하고 있는 훈련이 지난 훈련에 있다: %+v", l)
	}
	w.stop()
	e.Steps = slices.Clone(e.Steps)
	e.Steps[3].ID = "elsewhere"
	_, err = w.a.saveExercise(&e)
	must(t, err)
	w.open()
	if x, _ := w.a.Exercise(); x != nil {
		t.Fatal("상한 기록을 잇는다")
	}
	if l := w.a.Exercises(); len(l) != 1 || l[0].Result != core.ResInterrupted || !strings.Contains(l[0].Headline, "이어서 할 수 없습니다") {
		t.Fatalf("%+v", l)
	}
}

type panicEng struct{ engine.Engine }

func (panicEng) Open(context.Context, engine.Repo, engine.Secrets, engine.OpenOpts) (engine.Session, error) {
	panic("남이 건드린 저장소")
}

// 여는 도중의 패닉은 그 부탁만 실패시킨다. 자물쇠의 짝이 어긋나면 일꾼이 통째로 죽는다.
func TestPanicWhileOpening(t *testing.T) {
	w := newWorld(t)
	w.ok(w.a.Backup(w.item))
	_, p, err := w.a.MakePaper("")
	must(t, err)
	id, pw := w.words(p)
	_, err = w.a.StartExercise(false, time.Time{})
	must(t, err)
	good := w.a.eng
	w.a.eng = panicEng{good}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("패닉이 나지 않았다")
			}
		}()
		_ = w.a.OpenExercise(ctx, id, pw, "", "")
	}()
	w.a.eng = good
	must(t, w.a.OpenExercise(ctx, id, pw, "", ""))
}

// 줄에 서 있던 되살리기를 멈추면 그 단계는 실패다. "하는 중"에 갇히지 않고 다시 할 수 있다.
func TestCancelQueuedRestore(t *testing.T) {
	w := newWorld(t)
	w.ok(w.a.Backup(w.item))
	_, p, err := w.a.MakePaper("")
	must(t, err)
	id, pw := w.words(p)
	_, err = w.a.StartExercise(false, time.Time{})
	must(t, err)
	must(t, w.a.OpenExercise(ctx, id, pw, "", ""))
	free, began := make(chan struct{}), make(chan struct{})
	big := w.a.enqueue(&Job{Kind: "big", do: func(context.Context, *Job) (any, error) { close(began); <-free; return nil, nil }})
	<-began
	e, _ := w.a.Exercise()
	must(t, w.a.ApproveExercise(e.Hash()))
	w.a.mu.Lock()
	n := ""
	for _, j := range w.a.jobs {
		if j.Kind == "exercise" {
			n = j.ID
		}
	}
	w.a.mu.Unlock()
	must(t, w.a.Cancel(n))
	e, _ = w.a.Exercise()
	if l := e.Steps[3]; l.State != "failed" || l.Note == "" {
		t.Fatalf("갇혔다: %+v", l)
	}
	must(t, w.a.StepExercise(e.Steps[3].ID, "retry", ""))
	close(free)
	w.ok(big)
	if l := w.restored().Items[0]; !l.OK {
		t.Fatalf("%+v", l)
	}
}

// 순서표를 저장한 뒤에 더한 항목은 되살리지 않는다. 그런데도 보고서가 "모두 되살아났고 모두 같음"이라고 하면 거짓이다.
func TestReportNamesWhatThePlanLacks(t *testing.T) {
	w := newWorld(t)
	p, _ := w.a.Plan()
	must(t, w.a.SetPlan(p))
	src := filepath.Join(t.TempDir(), "나중에 더한 폴더")
	put(t, src, map[string]string{"a.txt": "하나"})
	_, err := w.a.AddFolder(src, "")
	must(t, err)
	w.ok(w.a.Backup(w.item))
	_, sheet, err := w.a.MakePaper("")
	must(t, err)
	id, pw := w.words(sheet)
	_, err = w.a.StartExercise(false, time.Time{})
	must(t, err)
	must(t, w.a.OpenExercise(ctx, id, pw, "", ""))
	e, _ := w.a.Exercise()
	must(t, w.a.ApproveExercise(e.Hash()))
	if l := w.restored().Items[0]; !l.OK {
		t.Fatalf("%+v", l)
	}
	for _, s := range e.Plan.Steps {
		if s.Action == core.ActPerson {
			must(t, w.a.StepExercise(s.ID, "done", ""))
		}
	}
	past := w.a.Exercises()
	if len(past) != 1 || past[0].Result != core.ResPartial || !strings.Contains(past[0].Headline, "나중에 더한 폴더") {
		t.Fatalf("%+v", past)
	}
	html, csv, err := w.a.Report(past[0].ID)
	must(t, err)
	for _, s := range []string{html, csv} {
		if !strings.Contains(s, "나중에 더한 폴더") {
			t.Error("보고서에 되살리지 않은 항목이 없다")
		}
	}
}

// 다시 해서 되더라도, 앞에서 안 된 것과 그 까닭은 기록에 남는다.
func TestRetryKeepsTheFailure(t *testing.T) {
	w := newWorld(t)
	w.ok(w.a.Backup(w.item))
	_, p, err := w.a.MakePaper("")
	must(t, err)
	id, pw := w.words(p)
	_, err = w.a.StartExercise(false, time.Time{})
	must(t, err)
	must(t, w.a.OpenExercise(ctx, id, pw, "", ""))
	away := w.dst + " 뽑힘"
	must(t, os.Rename(w.dst, away))
	e, _ := w.a.Exercise()
	must(t, w.a.ApproveExercise(e.Hash()))
	if l := w.restored().Steps[3]; l.State != "failed" {
		t.Fatalf("%+v", l)
	}
	must(t, os.Rename(away, w.dst))
	must(t, w.a.StepExercise(e.Steps[3].ID, "retry", ""))
	if e := w.restored(); !e.Items[0].OK || len(e.Steps[3].Stuck) != 1 || !strings.Contains(e.Steps[3].Stuck[0].Why, "앞에서 안 됐습니다") {
		t.Fatalf("%+v", e.Steps[3])
	}
}
