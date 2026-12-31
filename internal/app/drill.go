package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/drill"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform"
)

// Drill 은 사본 하나를 시험 칸에 되살려 원본 기록과 견준다. snap을 비우면 가장 새 사본이다.
func (a *App) Drill(item, store, snap string) *Job { return a.DrillAt(item, store, snap, time.Time{}) }

// DrillAt 은 다른 장소를 지난 시각의 모습으로 열어 되살려 본다. 공격을 받은 뒤에 쓴다.
func (a *App) DrillAt(item, store, snap string, at time.Time) *Job {
	return a.enqueue(&Job{Kind: "drill", Item: item, Store: store, Snap: snap, do: func(ctx context.Context, j *Job) (any, error) {
		it, err := a.item(item)
		if err != nil {
			return nil, err
		}
		s, err := a.store(store)
		if err != nil {
			return nil, err
		}
		sec, err := a.secrets(s)
		if err != nil {
			return nil, err
		}
		return a.drillOnce(ctx, j, it, s, snap, at, "person", sec)
	}})
}

// drillOnce 는 한 번 되살려 견주고, 어떻게 끝났든 기록장에 적는다.
func (a *App) drillOnce(ctx context.Context, j *Job, it core.Item, s core.Store, snap string, at time.Time, by string, sec engine.Secrets) (core.Drill, error) {
	h := a.plat.Describe()
	kind := "folder"
	if it.Kind != "folder" {
		kind = "db"
	}
	d := core.Drill{Target: a.Target().ID, Item: it.ID, Kind: kind, Scope: "full", Start: a.now(), By: by, Goal: it.Goal,
		From:      core.From{Store: s.ID, Place: s.Place, Snapshot: snap, OpenedAt: at},
		Machine:   core.Machine{CPUs: h.CPUs, MemoryMB: h.MemoryMB, OS: h.OS, Link: link(s)},
		Isolation: core.Isolation{Network: "open", ProdWrite: "unknown"}, Range: it.Scope}
	d.From.Where = s.Where()
	t0 := time.Now()
	run, done := a.spare(ctx, "", a.path("work"))
	err := done(a.drill(run, j, it, s, sec, &d))
	if d.Seconds.Total == 0 {
		d.Seconds.Total = time.Since(t0).Seconds()
	}
	d.End = a.now()
	if err != nil {
		code := problemCode(err)
		switch {
		case ctx.Err() != nil:
			d.Result = core.ResInterrupted
		case code == core.ProbNoIsolation || code == core.ProbNoSpace || code == "engine_changed":
			d.Result = core.ResNotRun
		case code == "corrupt":
			d.Result = core.ResCorrupt
		default:
			d.Result = core.ResFailed
		}
		if d.Result != core.ResInterrupted {
			d.Problems = append([]core.Problem{{Code: code}}, d.Problems...)
		}
	} else {
		d.Result = summary(d)
	}
	if werr := a.record(core.Evidence{Drill: &d}); err == nil {
		err = werr
	}
	return d, err
}

// summary 는 사람이 읽을 한 낱말이다. 판정은 이것이 아니라 수를 보고 다시 계산한다.
func summary(d core.Drill) string {
	d.Result = core.ResOK
	for _, r := range core.Truth(d) {
		if r.State == core.Fail {
			return core.ResMismatch
		}
		return core.ResPartial
	}
	return core.ResOK
}

func link(s core.Store) string {
	if s.Kind == "folder" || s.Insecure {
		return "same_machine"
	}
	return "network"
}

// prod 는 시험 칸에서 보이면 안 되는 자리와 쓸 수 있으면 안 되는 자리다.
// /etc나 /usr처럼 프로그램이 켜지는 데 필요한 곳을 지키고 있으면, 보이는 것은 막지 못하고 쓰는 것만 막는다.
func (a *App) prod(keep string) (hidden, noWrite []string) {
	t := a.Target()
	defer func() { noWrite = append(noWrite, hidden...) }()
	for _, it := range t.Items {
		p := it.Scope.Path
		if it.DB != nil {
			if p = it.DB.DataDir; p != "" {
				if q, err := filepath.EvalSymlinks(p); err == nil {
					p = q
				}
			}
		}
		if p == "" {
			continue
		}
		if slices.ContainsFunc([]string{"/etc", "/usr", "/bin", "/sbin", "/lib", "/dev", "/proc", "/tmp"}, func(sys string) bool { return sys == p || sys != "/tmp" && inside(p, sys) || p == "/" }) {
			noWrite = append(noWrite, p)
		} else {
			hidden = append(hidden, p)
		}
	}
	for _, s := range t.Stores {
		if s.Kind == "folder" && s.ID != keep {
			hidden = append(hidden, s.Path)
		}
	}
	for _, n := range []string{"secrets", "target.json", "ledger.jsonl", "manifests", "agent.sock", "db"} {
		if _, err := os.Lstat(a.path(n)); err == nil {
			hidden = append(hidden, a.path(n))
		}
	}
	return
}

func (a *App) drill(ctx context.Context, j *Job, it core.Item, s core.Store, sec engine.Secrets, d *core.Drill) error {
	a.step(j, "시험할 사본을 고릅니다")
	size, log, err := a.pick(ctx, it, s, sec, d)
	if err != nil {
		return err
	}
	room, err := os.MkdirTemp(a.path("work"), "room-"+a.tempTag)
	if err != nil {
		return err
	}
	defer func() {
		if err := removeAll(room); err != nil {
			d.Problems = append(d.Problems, core.Problem{Code: "cleanup"})
		}
	}()
	// 같은 PC의 S3처럼 시험 전에 저장소까지 따로 받아야 하는 곳이 있다.
	if p, ok := a.plat.(interface {
		DrillSpace(context.Context, engine.Repo, engine.Secrets, time.Time, int64) (string, error)
	}); ok {
		note, e := p.DrillSpace(ctx, repoOf(s), sec, d.From.OpenedAt, size)
		if e != nil {
			return e
		}
		if note != "" {
			a.note(j, note)
		}
	}
	if free, err := a.plat.FreeBytes(room); err != nil || free < size+size/10+logRoom(it)+256<<20 || a.tight(room, size+size/10, false) {
		return problem(core.ProbNoSpace)
	}
	t0 := time.Now()

	a.step(j, "저장소에서 받아 시험 폴더에 되살립니다")
	keep, repo := "", repoOf(s)
	ro := []platform.Bind{{Host: a.o.Engine, In: drill.InEngine}}
	if s.Kind == "folder" {
		a.plat.Forget(ctx, s.Path) // 방금 백업한 것은 메모리에 남아 있다. 디스크에 정말 있는지 보려면 디스크에서 읽어야 한다
		keep, repo.Path = s.ID, drill.InStore
		ro = append(ro, platform.Bind{Host: s.Path, In: drill.InStore})
	}
	hidden, noWrite := a.prod(keep)
	d.From.OfficeHidden = s.Place == core.PlaceFar // 아래에서 정말 못 읽는지 해 본 결과로 다시 정한다
	needNet := s.Kind == "s3"
	pr := platform.Probe{Hidden: hidden, DenyWrite: noWrite}
	if keep != "" {
		pr.DenyWrite = append(pr.DenyWrite, drill.InStore)
	}
	fj := drill.FetchJob{EnginePath: drill.InEngine, Repo: repo, Password: sec.Password.Reveal(), AccessKey: sec.AccessKey, SecretKey: sec.SecretKey.Reveal(),
		At: d.From.OpenedAt, Snapshot: d.From.Snapshot, Log: log, Room: drill.InRoom, NoNetwork: !needNet}
	var fr drill.FetchResult
	stop := watchSize(ctx, filepath.Join(room, drill.DataDir), a.progress(j, size))
	err = a.room(ctx, "drc-fetch", room, ro, needNet, &pr, func() any { fj.Probe = pr; return fj }, &fr)
	stop()
	d.Seconds.Fetch = time.Since(t0).Seconds()
	if err != nil {
		return err
	}
	d.From.OfficeHidden = s.Place == core.PlaceFar && fr.Proof.OK(false) && fr.Proof.Hidden
	if fr.Problem != "" {
		return named(fr.Problem, fr.Detail)
	}

	if it.Kind != "folder" {
		err := a.drillDB(ctx, j, it, room, fr, needNet, d)
		d.Data.Bytes = size
		d.Seconds.Total = time.Since(t0).Seconds()
		return err
	}
	a.step(j, "원본 기록과 하나씩 견줍니다")
	t1 := time.Now()
	hidden, noWrite = a.prod("")
	pr = platform.Probe{Hidden: append(hidden, a.o.Engine), DenyWrite: noWrite}
	var cr drill.CompareResult
	if err := a.room(ctx, "drc-drill", room, nil, false, &pr, func() any { return drill.CompareJob{Room: drill.InRoom, Item: it.ID, Probe: pr} }, &cr); err != nil {
		return err
	}
	d.Seconds.Compare = time.Since(t1).Seconds()
	d.Seconds.Total = time.Since(t0).Seconds()
	d.Isolation = core.Isolation{Network: cr.Proof.Network, ProdWrite: cr.Proof.ProdWrite, Proved: cr.Proof.OK(true) && fr.Proof.OK(!needNet)}
	if cr.Problem != "" {
		return named(cr.Problem, cr.Detail)
	}
	d.Files, d.Missing, d.Range = &cr.Files, cr.Missing, cr.Scope
	d.Data = core.DataSize{Files: cr.Files.Total, Bytes: cr.Bytes}
	d.From.AsOf = cr.AsOf
	return nil
}

// logRoom 은 변경 기록을 다시 돌리는 동안 더 필요한 자리다. 돌린 만큼 새 조각이 잠깐 생긴다.
func logRoom(it core.Item) int64 {
	if it.Kind == "folder" {
		return 0
	}
	return 2 << 30
}

// drillDB 는 받은 DB를 네트워크 없는 칸에서 켜서 원본의 기록과 견준다.
func (a *App) drillDB(ctx context.Context, j *Job, it core.Item, room string, fr drill.FetchResult, needNet bool, d *core.Drill) error {
	a.step(j, "받은 DB를 떼어 놓은 칸에서 켜서 원본의 기록과 견줍니다")
	bin, tool, ro, err := drill.BindDB(it.DB.BinDir, it.DB.ToolDir)
	if err != nil {
		return notReady(err.Error())
	}
	hidden, noWrite := a.prod("")
	pr := platform.Probe{Hidden: append(hidden, a.o.Engine), DenyWrite: noWrite}
	var r drill.DBResult
	if err := a.room(ctx, "drc-drill", room, ro, false, &pr, func() any {
		return drill.DBJob{DB: true, Room: drill.InRoom, Item: it.ID, Bin: bin, Tool: tool, Libc: a.plat.Describe().Libc, Probe: pr}
	}, &r); err != nil {
		return err
	}
	d.Seconds.Start, d.Seconds.Replay, d.Seconds.Compare = r.Start, r.Replay, r.Compare
	d.Isolation = core.Isolation{Network: r.Proof.Network, ProdWrite: r.Proof.ProdWrite, Proved: r.Proof.OK(true) && fr.Proof.OK(!needNet)}
	if !r.AsOf.IsZero() {
		d.From.AsOf = r.AsOf
	}
	d.DB, d.Range, d.Missing, d.Data.Rows = &r.DB, r.Scope, r.Missing, r.Rows
	if r.Problem != "" {
		return named(r.Problem, r.Detail)
	}
	for _, p := range r.Doubts {
		d.Problems = append(d.Problems, core.Problem{Code: p})
	}
	a.note(j, strings.Join(r.Notes, "\n"))
	return nil
}

// pick 은 되살릴 사본을 저장소에 직접 물어 정한다. 우리 기록만 믿지 않는다.
func (a *App) pick(ctx context.Context, it core.Item, s core.Store, sec engine.Secrets, d *core.Drill) (size int64, log string, err error) {
	x, err := a.eng.Open(ctx, repoOf(s), sec, engine.OpenOpts{ReadOnly: true, At: d.From.OpenedAt})
	if err != nil {
		return
	}
	defer x.Close()
	there, err := x.List(ctx)
	if err != nil {
		return
	}
	if d.From.OpenedAt.IsZero() { // 지난 모습에 없는 사본은 사라진 것이 아니다
		if err = a.present(s.ID, there); err != nil {
			return
		}
	}
	all := whole(there, it.ID)
	last, known := "", map[string]bool{}
	for _, r := range a.runs(it.ID) {
		if r.Snapshot != "" {
			last = r.Snapshot
			known[last] = true
		}
	}
	// 시계가 앞으로 갔을 때 뜬 사본은 언제나 가장 새 것처럼 보인다. 우리가 마지막에 뜬 사본이 있으면 그것이 가장 새 것이다.
	// 다만 그 뒤에 우리가 모르는 사본이 있으면 기록이 옛것으로 돌아간 것이다. 그때는 저장소의 말이 맞되, 지금보다 뒤의 사본은 맨 나중에 고른다
	future := func(q engine.Snapshot) bool { return q.Start.After(a.now().Add(clockSlack)) }
	i := slices.IndexFunc(all, func(q engine.Snapshot) bool { return q.ID == last })
	switch lost := func(q engine.Snapshot) bool { return !known[q.ID] && !future(q) }; {
	case d.From.Snapshot != "":
	case i >= 0 && !slices.ContainsFunc(all[i+1:], lost):
		q := all[i]
		all = append(slices.Delete(all, i, i+1), q)
	default:
		var ahead, rest []engine.Snapshot
		for _, q := range all {
			if future(q) {
				ahead = append(ahead, q)
			} else {
				rest = append(rest, q)
			}
		}
		all = append(ahead, rest...)
	}
	for i := len(all) - 1; i >= 0; i-- {
		if q := all[i]; d.From.Snapshot == "" || d.From.Snapshot == q.ID {
			d.From.Snapshot, d.From.AsOf = q.ID, q.Start
			if it.Kind != "folder" {
				l, err := drill.PickLog(there, q, time.Time{})
				if err != nil {
					return 0, "", err
				}
				return q.Bytes + l.Bytes, l.ID, nil
			}
			return q.Bytes, "", nil
		}
	}
	return 0, "", engine.Detail(engine.ErrCorrupt, "저장소에 되살릴 사본이 없습니다")
}

// room 은 시험 칸에서 프로그램 하나를 켜고 답을 읽는다.
func (a *App) room(ctx context.Context, program, room string, ro []platform.Bind, network bool, p *platform.Probe, job func() any, out any) error {
	err := drill.Host{Plat: a.plat, Programs: a.o.Programs}.Run(ctx, program, room, ro, network, p, job, out)
	if errors.Is(err, platform.ErrNoIsolation) {
		return fmt.Errorf("%w\n%s", problem(core.ProbNoIsolation), err)
	}
	return err
}

func named(code, detail string) error {
	return fmt.Errorf("%w\n%s", problem(code), detail)
}

func watchSize(ctx context.Context, dir string, p engine.Progress) func() {
	ctx, cancel := context.WithCancel(ctx)
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		for t := time.NewTicker(time.Second); ; {
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
				var n int64
				_ = filepath.WalkDir(dir, func(_ string, e os.DirEntry, err error) error {
					if err == nil && e.Type().IsRegular() {
						if i, err := e.Info(); err == nil {
							n += i.Size()
						}
					}
					return nil
				})
				p(n, 0)
			}
		}
	}()
	return func() { cancel(); <-gone }
}
