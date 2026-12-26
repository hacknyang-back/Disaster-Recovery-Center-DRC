package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/drill"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/manifest"
)

// Backup 은 백업을 줄에 넣는다.
func (a *App) Backup(item string) *Job {
	return a.enqueue(&Job{Kind: "backup", Item: item, do: func(ctx context.Context, j *Job) (any, error) {
		it, err := a.item(item)
		if err != nil {
			return nil, err
		}
		s, err := a.store("")
		if err != nil {
			return nil, err
		}
		r := core.Run{Target: a.Target().ID, Item: it.ID, Job: "backup", Store: s.ID, Start: a.now(), Scope: &it.Scope}
		err = a.backupFolder(ctx, j, it, s, &r)
		r.End = a.now()
		if err != nil {
			r.Problems = append([]core.Problem{{Code: problemCode(err)}}, r.Problems...)
			if r.Result = core.ResFailed; ctx.Err() != nil {
				r.Result, r.Problems = core.ResInterrupted, nil
			}
			r.Snapshot = "" // 기록표까지 다 저장하지 못한 사본은 사본으로 세지 않는다
		}
		if werr := a.record(core.Evidence{Run: &r}); err == nil {
			err = werr
		}
		return r, err
	}})
}

// problemCode 는 오류를 기록에 적을 이름으로 바꾼다. 원문은 적지 않는다.
func problemCode(err error) string {
	var p problem
	switch {
	case errors.As(err, &p):
		return string(p)
	case errors.Is(err, manifest.ErrIsDB):
		return core.ProbSkippedDB
	case errors.Is(err, os.ErrNotExist):
		return core.ProbMustMissing
	case errors.Is(err, os.ErrPermission):
		return core.ProbUnreadable
	}
	return engine.Code(err)
}

type problem string

func (p problem) Error() string { return core.ProblemText([]core.Problem{{Code: string(p)}}) }

func (a *App) runs(item string) (out []core.Run) {
	for _, e := range a.Evidence() {
		if e.Run != nil && e.Run.Item == item && e.Run.Job == "backup" {
			out = append(out, *e.Run)
		}
	}
	return
}

func (a *App) backupFolder(ctx context.Context, j *Job, it core.Item, s core.Store, r *core.Run) error {
	root := it.Scope.Path
	past := a.runs(it.ID)
	if st, err := os.Stat(root); err != nil || !st.IsDir() {
		return fmt.Errorf("%w: 지킬 폴더가 없습니다: %s", os.ErrNotExist, root)
	}
	missing := manifest.Missing(root, it.Scope.Must)
	sec, err := a.secrets(s)
	if err != nil {
		return err
	}
	x, err := a.eng.Open(ctx, repoOf(s), sec, engine.OpenOpts{})
	if err != nil {
		return err
	}
	defer x.Close()

	a.step(j, "원본을 읽어 기록표를 만듭니다")
	var live []string
	for _, p := range a.plat.LiveDBPaths(ctx) {
		if q, err := filepath.EvalSymlinks(p.Path); err == nil {
			live = append(live, q)
		}
	}
	o := manifest.Options{Round: len(past), LiveDBs: live}
	for i := len(past) - 1; i >= 0 && o.Prev == nil; i-- {
		if past[i].Snapshot != "" {
			o.Prev, _ = manifest.Read(a.manifest(past[i].Snapshot)) // 읽지 못하면 모두 다시 읽는다
		}
	}
	h := a.plat.Describe()
	r.AsOf = a.now()
	t, notes, err := manifest.Build(ctx, root, core.ManifestHead{Item: it.ID, AsOf: r.AsOf.UTC(), Scope: it.Scope, Host: h.Name, OS: h.OS}, o)
	if err != nil {
		return err
	}

	a.step(j, "저장합니다")
	snap, err := x.Backup(ctx, engine.BackupSpec{ReadFrom: root, RecordAs: "/" + it.ID, Exclude: slices.Concat(it.Scope.Exclude, t.Head.Skipped),
		Tags: map[string]string{"item": it.ID, "kind": "folder"}, Rehash: len(notes.Silent) > 0}, a.progress(j, t.Head.Bytes))
	if err != nil && !errors.Is(err, engine.ErrPartial) {
		return err
	}
	a.step(j, "그사이 바뀐 것이 있는지 다시 봅니다")
	if err := t.Settle(root, live); err != nil {
		return err
	}
	r.Snapshot, r.Files, r.Bytes, r.Changed = snap.ID, t.Files(), t.Head.Bytes, notes.Changed
	r.Problems = t.Problems(notes, missing)
	if snap.Failed > 0 && !slices.ContainsFunc(r.Problems, func(p core.Problem) bool { return p.Code == core.ProbUnreadable }) {
		r.Problems = append(r.Problems, core.Problem{Code: core.ProbUnreadable, Count: int(snap.Failed)}) // 우리는 읽었는데 엔진이 못 읽었다
	}
	r.SuddenChange = sudden(past, *r)
	if r.Result = core.ResOK; len(r.Problems) > 0 {
		r.Result = core.ResPartial
	}

	a.step(j, "기록표와 설정을 함께 저장합니다")
	if err := t.Write(a.manifest(snap.ID)); err != nil {
		return err
	}
	if err := a.saveRecords(ctx, x, it.ID, snap.ID); err != nil {
		return err
	}
	if a.mayPrune(past, *r) {
		a.step(j, "오래된 사본을 정리합니다")
		k := a.Target().Keep
		if _, err := x.Prune(ctx, engine.KeepRule{Daily: k.Daily, Weekly: k.Weekly, Monthly: k.Monthly}); err != nil && ctx.Err() == nil {
			j.Detail = "오래된 사본을 정리하지 못했습니다: " + engine.Code(err) // 백업은 됐다
		}
	}
	return nil
}

func (a *App) manifest(snap string) string { return a.path("manifests", snap+".gz") }

// saveRecords 는 노아의 설정과 기록과 이 사본의 기록표를 같은 저장소에 넣는다. 비밀은 넣지 않는다.
func (a *App) saveRecords(ctx context.Context, x engine.Session, item, snap string) error {
	d, err := os.MkdirTemp(a.path("tmp"), "records-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(d)
	b, err := json.MarshalIndent(a.Target(), "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(d, drill.TargetName), b, 0o600); err != nil {
		return err
	}
	if err := copyFile(a.path("ledger.jsonl"), filepath.Join(d, drill.LedgerName)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := copyFile(a.manifest(snap), filepath.Join(d, drill.ManifestName)); err != nil {
		return err
	}
	_, err = x.Backup(ctx, engine.BackupSpec{ReadFrom: d, RecordAs: "/drc-records", Tags: map[string]string{"item": item, "kind": "records", "for": snap}}, nil)
	return err
}

func copyFile(from, to string) error {
	f, err := os.Open(from)
	if err != nil {
		return err
	}
	defer f.Close()
	w, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(w, f)
	if e := w.Close(); err == nil {
		err = e
	}
	return err
}

// sudden 은 갑자기 많이 바뀐 날인지 본다: 지난 14일 가운데값의 다섯 배를 넘고 20%도 넘을 때. 감염이라고 단정하지 않는다.
func sudden(past []core.Run, r core.Run) bool {
	var rates []float64
	var prev *core.Run
	n := 0
	for i := range past {
		p := &past[i]
		if p.Snapshot == "" || p.Files == 0 {
			continue
		}
		if n++; n > 1 && r.Start.Sub(p.Start) <= 14*24*time.Hour { // 첫 백업은 모두 새 파일이라 세지 않는다
			rates = append(rates, float64(p.Changed)/float64(p.Files))
		}
		prev = p
	}
	if prev == nil {
		return false
	}
	if r.Files*2 < prev.Files { // 갑자기 절반 밑으로 줄었다
		return true
	}
	if r.Changed < 5 || r.Files == 0 {
		return false
	}
	mid := 0.0
	if slices.Sort(rates); len(rates) > 0 {
		mid = rates[len(rates)/2]
	}
	rate := float64(r.Changed) / float64(r.Files)
	return rate > 0.2 && rate > 5*mid
}

// mayPrune 은 옛 사본을 정리해도 되는지다. 이상한 날에는 멈춘다: 나쁜 새 사본이 멀쩡한 옛 사본을 밀어내면 안 된다.
func (a *App) mayPrune(past []core.Run, r core.Run) bool {
	acked := map[string]bool{}
	for _, e := range a.Evidence() {
		if e.Check != nil && e.Check.What == "ack" {
			acked[e.Check.Value.Run] = true
		}
	}
	for _, p := range append(slices.Clone(past), r) {
		if p.SuddenChange && !acked[p.ID] {
			return false
		}
	}
	return r.Result == core.ResOK
}

// ReadPart 는 저장한 자료의 1/30을 실제로 읽어 본다. 깨진 묶음이 있었으면 그 묶음을 먼저 다시 읽는다.
func (a *App) ReadPart(store string) *Job {
	return a.enqueue(&Job{Kind: "read_part", Store: store, do: func(ctx context.Context, j *Job) (any, error) {
		s, err := a.store(store)
		if err != nil {
			return nil, err
		}
		last, bad := -1, -1
		state := map[int]int{}
		for _, e := range a.Evidence() {
			if c := e.Check; c != nil && c.What == "read_part" && c.Store == s.ID && c.Value.Of == readRounds {
				last = c.Value.Part
				state[c.Value.Part] = c.Value.Bad
			}
		}
		for p, n := range state {
			if n > 0 {
				bad = p
			}
		}
		part := (last + 1) % readRounds
		if bad >= 0 && bad != last {
			part = bad
		}
		sec, err := a.secrets(s)
		if err != nil {
			return nil, err
		}
		a.step(j, fmt.Sprintf("저장한 자료를 읽어 봅니다(%d/%d)", part+1, readRounds))
		x, err := a.eng.Open(ctx, repoOf(s), sec, engine.OpenOpts{ReadOnly: true})
		if err != nil {
			return nil, err
		}
		defer x.Close()
		v, err := x.VerifyPart(ctx, part, readRounds)
		if err != nil && !errors.Is(err, engine.ErrCorrupt) {
			return nil, err
		}
		if err != nil && v.Bad == 0 {
			v.Bad = 1
		}
		c := core.Check{Target: a.Target().ID, Store: s.ID, What: "read_part", At: a.now(), Value: core.CheckValue{Part: part, Of: readRounds, Bad: int(v.Bad), OK: v.Bad == 0}}
		return v, a.record(core.Evidence{Check: &c})
	}})
}
