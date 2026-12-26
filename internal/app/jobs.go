package app

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
)

func (a *App) enqueue(j *Job) *Job {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, o := range a.jobs { // 같은 일이 이미 줄에 있으면 또 넣지 않는다
		if o.Kind == j.Kind && o.Item == j.Item && o.Store == j.Store && o.Snap == j.Snap && j.Kind != "restore" {
			return o
		}
	}
	j.ID, j.Step, j.fin = core.NewID("j"), "차례를 기다립니다", make(chan struct{})
	a.jobs = append(a.jobs, j)
	select {
	case a.wake <- struct{}{}:
	default:
	}
	return j
}

func (a *App) step(j *Job, s string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	j.Step, j.Done, j.Total = s, 0, 0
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
	a.mu.Lock()
	defer a.mu.Unlock()
	for i, j := range a.jobs {
		if j.ID != id {
			continue
		}
		if j.cancel != nil {
			j.cancel()
			return nil
		}
		a.jobs = slices.Delete(a.jobs, i, i+1)
		j.Error, j.End = "시작하기 전에 멈췄습니다", a.now()
		a.finish(j)
		return nil
	}
	return errors.New("그런 일이 없습니다")
}

func (a *App) finish(j *Job) {
	if a.done = append(a.done, j); len(a.done) > 50 {
		a.done = a.done[1:]
	}
	close(j.fin)
}

// Run 은 일을 하나씩 한다. schedule이 켜져 있으면 때가 된 일을 스스로 넣는다.
func (a *App) Run(ctx context.Context, schedule bool) {
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		if schedule {
			a.plan()
		}
		for {
			a.mu.Lock()
			if len(a.jobs) == 0 || ctx.Err() != nil {
				a.mu.Unlock()
				break
			}
			j := a.jobs[0]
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
			a.jobs = a.jobs[1:]
			a.finish(j)
			a.mu.Unlock()
		}
		select {
		case <-ctx.Done():
			return
		case <-a.wake:
		case <-tick.C:
		}
	}
}

const (
	readRounds = 30 // 자료 읽기 검사는 30번에 한 바퀴
	retryAfter = 10 * time.Minute
)

// plan 은 때가 된 일을 줄에 넣는다. 지난 결과만 보고 정하므로 다시 켜도 이어진다.
func (a *App) plan() {
	t, evs, now := a.Target(), a.Evidence(), a.now()
	office, err := a.store("")
	if err != nil {
		return
	}
	var redrill []string // 근거가 사라져 다시 되살려 봐야 하는 항목
	for _, c := range a.Verdict().Cells {
		if c.Store == office.ID && slices.ContainsFunc(c.Reasons, func(r core.Reason) bool { return r.Code == "record_gap" || r.Code == "copy_gone" }) {
			redrill = append(redrill, c.Item)
		}
	}
	for _, it := range t.Items {
		var last, okRun *core.Run
		var drill *core.Drill
		for _, e := range evs {
			if r := e.Run; r != nil && r.Item == it.ID && r.Job == "backup" {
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
			a.Backup(it.ID)
			continue
		case last != nil && last.Snapshot == "" && now.After(last.End.Add(retryAfter)) && it.Schedule.Full != "manual",
			last != nil && !now.Before(it.Schedule.NextFull(last.Start)):
			a.Backup(it.ID)
			continue
		}
		// 처음 백업했거나, 범위를 바꿨거나, 되살려 본 지 오래됐으면 다시 되살려 본다
		if okRun != nil && it.Kind == "folder" {
			old := time.Duration(max(it.Tests.OfficeDays-3, 1)) * 24 * time.Hour
			need := drill == nil || slices.Contains(redrill, it.ID) || now.Sub(drill.End) > old || okRun.Scope != nil && !drill.Range.Same(*okRun.Scope)
			if need && (drill == nil || now.Sub(drill.End) > time.Hour) {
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
		backed = backed || e.Run != nil && e.Run.Snapshot != ""
	}
	again := 24 * time.Hour
	if read != nil && read.Value.Reason != "" { // 읽지도 못했다. 외장 디스크를 다시 꽂았는지 곧 다시 본다
		again = time.Hour
	}
	if backed && (read == nil || now.Sub(read.At) > again) {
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
