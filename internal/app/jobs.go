package app

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
)

func (a *App) enqueue(j *Job) *Job {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, o := range a.jobs { // 같은 일이 이미 줄에 있으면 또 넣지 않는다. 아직 시작하지 않은 백업은 시작할 때의 자리에 담으므로 자리를 견주지 않는다
		if o.Kind == j.Kind && o.Item == j.Item && (o.Store == j.Store || j.Kind == "backup" && o.Start.IsZero()) && o.Snap == j.Snap && j.Kind != "restore" && !(j.anew && !o.Start.IsZero()) {
			return o
		}
	}
	j.ID, j.Step, j.fin = core.NewID("j"), "차례를 기다립니다", make(chan struct{})
	a.jobs = append(a.jobs, j)
	wake := a.wake
	if j.far {
		wake = a.wakeFar
	}
	select {
	case wake <- struct{}{}:
	default:
	}
	return j
}

func (a *App) step(j *Job, s string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	j.Step, j.Done, j.Total = s, 0, 0
}

// note 는 일에 덧붙이는 말이다. 화면이 함께 읽으므로 잠그고 쓴다.
func (a *App) note(j *Job, s string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	j.Detail = s
}

func (a *App) progress(j *Job, total int64) engine.Progress {
	return func(done, t int64) {
		a.mu.Lock()
		defer a.mu.Unlock()
		if j.Done = done; t > 0 {
			total = t
		}
		j.Total = total
	}
}

// Wait 는 일이 끝날 때까지 기다린다.
func (a *App) Wait(ctx context.Context, id string) (Job, error) {
	a.mu.Lock()
	var j *Job
	for _, o := range append(slices.Clone(a.jobs), a.done...) {
		if o.ID == id {
			j = o
		}
	}
	a.mu.Unlock()
	if j == nil {
		return Job{}, errors.New("그런 일이 없습니다")
	}
	select {
	case <-j.fin:
	case <-ctx.Done():
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return *j, nil
}

func (a *App) Cancel(id string) error {
	j, err := a.cancel(id)
	if j != nil && j.Kind == "exercise" {
		a.dropped(j)
	}
	return err
}

// cancel 은 시작하기 전에 뺀 일이면 그 일을 준다.
func (a *App) cancel(id string) (*Job, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for i, j := range a.jobs {
		if j.ID != id {
			continue
		}
		if j.cancel != nil {
			j.cancel()
			return nil, nil
		}
		a.jobs = slices.Delete(a.jobs, i, i+1)
		j.Error, j.End = "시작하기 전에 멈췄습니다", a.now()
		a.finish(j)
		return j, nil
	}
	return nil, errors.New("그런 일이 없습니다")
}

func (a *App) finish(j *Job) {
	if a.done = append(a.done, j); len(a.done) > 50 {
		a.done = a.done[1:]
	}
	close(j.fin)
}

// Run 은 일을 하나씩 한다. schedule이 켜져 있으면 때가 된 일을 스스로 넣는다.
// 다른 장소로 보내는 일은 따로 줄을 선다. 첫 복사가 며칠 걸려도 가까운 곳의 백업은 제때 돈다.
func (a *App) Run(ctx context.Context, schedule bool) {
	var over sync.WaitGroup
	defer over.Wait()
	if schedule {
		over.Go(func() { a.logLoop(ctx) })
		over.Go(func() { a.brakeLoop(ctx) })
	}
	over.Go(func() { a.lane(ctx, true, schedule, a.wakeFar, a.planFar) })
	a.lane(ctx, false, schedule, a.wake, a.plan)
}

func (a *App) lane(ctx context.Context, far, schedule bool, wake <-chan struct{}, plan func()) {
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		if schedule {
			plan()
		}
		for ctx.Err() == nil {
			a.mu.Lock()
			i := slices.IndexFunc(a.jobs, func(j *Job) bool { return j.far == far })
			if i < 0 {
				a.mu.Unlock()
				break
			}
			j := a.jobs[i]
			jctx, cancel := context.WithCancel(ctx)
			j.cancel, j.Start = cancel, a.now()
			a.mu.Unlock()
			res, err := j.do(jctx, j)
			cancel()
			a.mu.Lock()
			j.Result, j.End, j.cancel = res, a.now(), nil
			if err != nil {
				j.Error, j.Detail = explain(err)
			}
			j.Step = "끝났습니다"
			a.jobs = slices.DeleteFunc(a.jobs, func(o *Job) bool { return o == j })
			a.finish(j)
			a.mu.Unlock()
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-tick.C:
		}
	}
}

const (
	readRounds = 30 // 자료 읽기 검사는 30번에 한 바퀴
	retryAfter = 10 * time.Minute
	redoAfter  = 6 * time.Hour // 시험이 끊겼거나 시작하지 못했으면 이만큼 뒤에 다시 해 본다
	clockSlack = 5 * time.Minute
)

// try 는 결과를 기록장에 적을 수 없을 때 쓴다. 기록만 보고 정하면 "아직 안 했다"로 보여 같은 일을 끝없이 되풀이하게 된다.
func (a *App) try(item string) time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.mute() {
		return time.Time{}
	}
	return a.tried[item]
}

func (a *App) backupDue(it core.Item) {
	a.mu.Lock()
	if a.tried == nil {
		a.tried = map[string]time.Time{}
	}
	a.tried[it.ID] = a.now()
	a.mu.Unlock()
	a.Backup(it.ID)
}

// plan 은 때가 된 일을 줄에 넣는다. 지난 결과만 보고 정하므로 다시 켜도 이어진다.
func (a *App) plan() {
	t, evs, now := a.Target(), a.Evidence(), a.now()
	office, err := a.store("")
	if err != nil {
		return
	}
	var redrill []string // 근거가 사라져 다시 되살려 봐야 하는 항목
	for _, c := range a.Verdict().Cells {
		if c.Store == office.ID && slices.ContainsFunc(c.Reasons, func(r core.Reason) bool {
			return slices.Contains([]string{"record_gap", "copy_gone", "clock", "store_moved"}, r.Code)
		}) {
			redrill = append(redrill, c.Item)
		}
	}
	a.mu.Lock()
	mute := a.mute()
	a.mu.Unlock()
	for _, it := range t.Items {
		if at := a.try(it.ID); !at.IsZero() && now.Before(it.Schedule.NextFull(at)) && !at.After(now) {
			continue
		}
		var last, okRun *core.Run
		var drill *core.Drill
		for _, e := range evs {
			if r := e.Run; r != nil && r.Item == it.ID && r.Job == "backup" && r.Store == office.ID { // 옮기기 전의 백업은 새 곳에 없다
				last = r
				if r.Snapshot != "" {
					okRun = r
				}
			}
			if d := e.Drill; d != nil && d.Item == it.ID && d.From.Store == office.ID && d.Scope == "full" {
				drill = d
			}
		}
		switch {
		case last == nil && it.Schedule.Full != "manual":
			a.backupDue(it)
			continue
		case last != nil && last.Snapshot == "" && now.After(last.End.Add(retryAfter)) && it.Schedule.Full != "manual",
			last != nil && !now.Before(it.Schedule.NextFull(last.Start)),
			last != nil && it.DB != nil && now.After(last.End.Add(retryAfter)) && a.cut(evs, it.ID, last.Seq),
			last != nil && last.Start.After(now.Add(clockSlack)) && it.Schedule.Full != "manual": // 시계가 앞으로 갔을 때 적은 기록이다. 그때까지 기다리면 몇 년을 쉰다
			a.backupDue(it)
			continue
		}
		if mute { // 되살려 봐도 적을 곳이 없다
			continue
		}
		a.farDrills(it, evs, now)
		// 처음 백업했거나, 범위를 바꿨거나, 되살려 본 지 오래됐으면 다시 되살려 본다
		if okRun != nil {
			old := time.Duration(max(it.Tests.OfficeDays-3, 1)) * 24 * time.Hour
			need := drill == nil || slices.Contains(redrill, it.ID) || now.Sub(drill.End) > old || okRun.Seq > drill.Seq && okRun.Scope != nil && !drill.Range.Same(*okRun.Scope)
			wait := time.Hour
			if drill != nil {
				switch t := core.Truth(*drill); {
				case drill.End.After(now.Add(clockSlack)):
					need, wait = true, -1<<62
				case drill.Result == core.ResInterrupted || drill.Result == core.ResNotRun:
					need, wait = true, redoAfter
				case len(t) > 0 && t[0].State == core.Fail && okRun.Seq > drill.Seq: // 실패한 뒤에 새로 백업했다. 나았는지 본다
					need = true
				case len(t) > 0 && drill.Result == core.ResPartial && okRun.Seq > drill.Seq && okRun.Result == core.ResOK: // 못 읽던 파일을 이제 읽었다
					need, wait = true, 20*time.Hour
				}
			}
			if need && (drill == nil || now.Sub(drill.End) > wait) {
				a.Drill(it.ID, office.ID, "")
			}
		}
	}
	var read *core.Check
	backed := false
	for _, e := range evs {
		if c := e.Check; c != nil && c.What == "read_part" && c.Store == office.ID {
			read = c
		}
		backed = backed || e.Run != nil && e.Run.Store == office.ID && e.Run.Snapshot != ""
	}
	again := 24 * time.Hour
	if read != nil && read.Value.Reason != "" { // 읽지도 못했다. 외장 디스크를 다시 꽂았는지 곧 다시 본다
		again = time.Hour
	}
	if backed && !mute && (read == nil || now.Sub(read.At) > again || read.At.After(now.Add(clockSlack))) {
		a.ReadPart(office.ID)
	}
}

// explain 은 오류를 사람이 읽을 한 줄과 "자세히"로 나눈다.
func explain(err error) (text, detail string) {
	if errors.Is(err, context.Canceled) {
		return "도중에 멈췄습니다", ""
	}
	s := err.Error()
	for i := range len(s) {
		if s[i] == '\n' {
			return s[:i], s[i+1:]
		}
	}
	return s, ""
}

// cut 은 마지막 전체 백업 뒤에 변경 기록이 끊겼는지다. 끊긴 채로는 새로 바뀐 것을 되살릴 수 없으므로 일정을 기다리지 않고 전체를 다시 뜬다.
func (a *App) cut(evs []core.Evidence, item string, after int64) (yes bool) {
	for _, e := range evs {
		if r := e.Run; r != nil && r.Item == item && r.Job == engine.KindLog && r.Seq > after {
			yes = slices.ContainsFunc(r.Problems, func(p core.Problem) bool { return p.Code == core.ProbLogBroken || p.Code == "new_tablespace" })
		}
	}
	return
}
