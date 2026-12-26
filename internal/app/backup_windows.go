package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine/kopia"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/manifest"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform/windows"
)

// 이 파일의 RunWindows, backupWindows는 공통의 Run, Backup, backupFolder와 같은 순서로 일한다. 다른 것은 셋이다.
//  1. 원본을 바로 읽지 않고, 한 순간을 붙잡은 것(VSS)에서 읽는다. 다른 프로그램이 열어 둔 파일도 읽힌다
//  2. Windows가 다르게 읽는 이름(CON, 끝의 점)은 담지 않고 "담지 못한 이름"으로 센다. 사본에 하나라도 있으면 되살릴 때 전체를 거절하기 때문이다
//  3. 되살린 폴더의 권한을 노아의 주인에게 넘긴다
// 공통의 backupFolder가 Freeze를 부르게 되면 이 파일은 없어진다(docs/windows/REQUESTS.md). 그때까지 공통이 바뀌면 TestCopiedFromCommon이 떨어져 알려 준다.

// RunWindows 는 일을 하나씩 한다. schedule이 켜져 있으면 때가 된 일을 스스로 넣는다.
func (a *App) RunWindows(ctx context.Context, schedule bool) {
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
			res, err := a.doWindows(jctx, j)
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

func (a *App) doWindows(ctx context.Context, j *Job) (any, error) {
	s, err := a.store(j.Store)
	if err == nil && s.Kind == "folder" {
		if err = a.reach(s.Path); err == nil { // 되살려 보다가 꺼졌으면 칸의 허락이 남아 있다
			err = windows.LeaveRoom(s.Path)
		}
	}
	if j.Kind == "backup" {
		if it, e := a.item(j.Item); e == nil && err != nil && s.ID != "" { // 쓰는 일은 여기서 멈춘다. 적지 않으면 어제의 초록이 그대로 보인다
			r := core.Run{Target: a.Target().ID, Item: it.ID, Job: "backup", Store: s.ID, Start: a.now(), End: a.now(), Scope: &it.Scope, Result: core.ResFailed, Problems: []core.Problem{{Code: problemCode(err)}}}
			return r, errors.Join(err, a.record(core.Evidence{Run: &r}))
		}
		return a.backupJob(ctx, j)
	}
	res, err := j.do(ctx, j) // 읽기만 하는 일은 닿지 못하면 스스로 그렇게 적는다
	if r, ok := res.(Restored); ok && r.Path != "" {
		if e := a.handOver(r.Path); e != nil && err == nil {
			err = fmt.Errorf("되살렸지만 폴더의 권한을 넘기지 못했습니다. 관리자로 열어 보세요: %s\n%w", r.Path, e)
		}
	}
	return res, err
}

// fileRestorer 는 파일 하나를 되살릴 줄 아는 엔진이다.
type fileRestorer interface {
	RestoreFile(ctx context.Context, id, sub string, into engine.EmptyDir, p engine.Progress) error
}

// RestoreWindows 는 공통의 Restore와 같다. 고른 것이 파일 하나면 엔진에게 그렇다고 말해 주는 것만 다르다.
func (a *App) RestoreWindows(item, store, snap, sub, parent string) *Job {
	sub = strings.Trim(filepath.ToSlash(sub), "/")
	if sub == "" {
		return a.Restore(item, store, snap, sub, parent)
	}
	return a.enqueue(&Job{Kind: "restore", Item: item, Store: store, do: func(ctx context.Context, j *Job) (any, error) {
		it, err := a.item(item)
		if err != nil {
			return nil, err
		}
		t, err := a.table(ctx, item, store, snap)
		if err != nil {
			return nil, err
		}
		t, one, err := t.Under(sub)
		if err != nil {
			return nil, err
		}
		into, err := a.freshDir(parent, it.Label(), t.Head.AsOf)
		if err != nil {
			return nil, err
		}
		t0 := time.Now()
		x, _, err := a.open(ctx, store)
		if err != nil {
			return nil, err
		}
		defer x.Close()
		a.step(j, "새 폴더에 되살립니다")
		if f, ok := x.(fileRestorer); ok && one {
			err = f.RestoreFile(ctx, snap, sub, into, a.progress(j, t.Head.Bytes))
		} else {
			_, err = x.Restore(ctx, snap, sub, into, a.progress(j, t.Head.Bytes))
		}
		if err != nil {
			return Restored{Path: into.Path()}, err
		}
		a.step(j, "원본 기록과 견줍니다")
		c, miss, _, err := t.Compare(ctx, into.Path())
		if err != nil {
			return Restored{Path: into.Path()}, err
		}
		r := Restored{Path: into.Path(), Snapshot: snap, AsOf: t.Head.AsOf, Files: c, Missing: miss, Seconds: time.Since(t0).Seconds()}
		r.OK, r.Text = core.FilesText(c, miss, t.Head.Scope)
		if c.Missing+c.Mismatch > 0 || len(miss) > 0 {
			return r, errors.New("되살렸지만 " + r.Text)
		}
		return r, nil
	}})
}

// handOver 는 되살린 폴더를 노아의 주인에게 넘긴다. 되살린 것은 시스템, 관리자, 주인만 볼 수 있다. 원래 폴더의 권한은 사본에 들어 있지 않다.
func (a *App) handOver(dir string) error {
	if ok, err := windows.HasRights(dir); err != nil || !ok {
		return err
	}
	var more []string
	if o := windows.Owner(a.o.Dir); o != "" {
		more = append(more, o)
	}
	return windows.Private(dir, more...)
}

// reach 는 보관하는 곳에 쓰기 전에 본다. 공유 폴더면 저장해 둔 계정으로 먼저 잇는다. 보관하는 폴더가 링크로 바뀌어 있으면 쓰지 않는다.
func (a *App) reach(p string) error {
	if err := a.joinShare(p); err != nil {
		return err
	}
	if _, err := os.Lstat(p); err != nil {
		return nil // 없는 까닭은 엔진이 가려서 말한다
	}
	if at := windows.Final(p); !strings.EqualFold(at, p) {
		return fmt.Errorf("%w\n보관하는 폴더가 이제 다른 곳(%s)을 가리킵니다", engine.ErrUnreachable, at)
	}
	return nil
}

func (a *App) backupJob(ctx context.Context, j *Job) (any, error) {
	it, err := a.item(j.Item)
	if err != nil {
		return nil, err
	}
	s, err := a.store("")
	if err != nil {
		return nil, err
	}
	r := core.Run{Target: a.Target().ID, Item: it.ID, Job: "backup", Store: s.ID, Start: a.now(), Scope: &it.Scope}
	there, err := a.backupWindows(ctx, j, it, s, &r)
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
	if there != nil {
		if werr := a.present(s.ID, there); err == nil {
			err = werr
		}
	}
	return r, err
}

func (a *App) backupWindows(ctx context.Context, j *Job, it core.Item, s core.Store, r *core.Run) ([]engine.Snapshot, error) {
	root := it.Scope.Path
	past := a.runs(it.ID)
	if err := a.joinShare(root); err != nil {
		return nil, err
	}
	if st, err := os.Stat(root); err != nil || !st.IsDir() {
		return nil, fmt.Errorf("%w: 지킬 폴더가 없습니다: %s", os.ErrNotExist, root)
	}
	if at := windows.Final(root); !strings.EqualFold(at, root) { // 정션까지 푼다. Go의 EvalSymlinks는 정션을 풀지 않는다
		return nil, fmt.Errorf("%w\n%s 는 지금 %s 를 가리킵니다", problem("root_is_link"), root, at)
	}
	sec, err := a.secrets(s)
	if err != nil {
		return nil, err
	}
	x, err := a.eng.Open(ctx, repoOf(s), sec, engine.OpenOpts{})
	if err != nil {
		return nil, err
	}
	defer x.Close()

	o := manifest.Options{Round: len(past)}
	reread := len(past) > 0 && past[len(past)-1].Snapshot == ""
	for i := len(past) - 1; i >= 0 && o.Prev == nil; i-- {
		if past[i].Snapshot != "" {
			o.Prev, _ = manifest.Read(a.manifest(past[i].Snapshot))
			trueNames(o.Prev)
		}
	}
	reread = reread || len(past) > 0 && o.Prev == nil || a.lastFailed(it.ID, s.ID)
	if all, err := x.List(ctx); err != nil {
		return nil, err
	} else if !reread {
		known, there := "", ""
		if len(past) > 0 {
			known = past[len(past)-1].Snapshot
		}
		for _, q := range all {
			if q.Tags["kind"] == "folder" && q.Tags["item"] == it.ID {
				there = q.ID
			}
		}
		reread = known != there
	}

	a.step(j, "한 순간의 모습을 붙잡습니다")
	r.AsOf = a.now() // 붙잡기 바로 앞이다. 이 뒤에 바뀐 것은 들었을 수도 있고 아닐 수도 있다
	from := root
	switch f, err := a.plat.Freeze(ctx, root); {
	case err == nil:
		defer f.Release()
		from = f.Path
	case ctx.Err() != nil:
		return nil, ctx.Err()
	default: // 공유 폴더와 exFAT에는 붙잡는 기능이 없다. 있는 그대로 읽고, 다른 프로그램이 잠근 것은 "못 읽음", 도중에 바뀐 것은 "바뀌는 중"으로 센다
		if !errors.Is(err, windows.ErrNoFreeze) {
			return nil, err
		}
		a.mu.Lock()
		j.Detail = "한 순간의 모습을 붙잡지 못해 파일을 하나씩 읽었습니다. 다른 프로그램이 잠근 파일은 담지 못했을 수 있습니다\n" + err.Error()
		a.mu.Unlock()
	}
	if stop, err := manifest.WatchChangeTime(from); err == nil {
		defer stop()
	}
	missing := manifest.Missing(from, it.Scope.Must)

	a.step(j, "원본을 읽어 기록표를 만듭니다")
	h := a.plat.Describe()
	t, notes, err := manifest.Build(ctx, from, core.ManifestHead{Item: it.ID, AsOf: r.AsOf.UTC(), Scope: it.Scope, Host: h.Name, OS: h.OS}, o)
	if err != nil {
		return nil, err
	}
	bad := setAside(t)

	a.step(j, "저장합니다")
	snap, err := x.Backup(ctx, engine.BackupSpec{ReadFrom: from, RecordAs: "/" + it.ID, Exclude: slices.Concat(it.Scope.Exclude, t.Head.Skipped, bad),
		Tags: map[string]string{"item": it.ID, "kind": "folder"}, Rehash: reread || notes.Unsure || len(notes.Silent) > 0}, a.progress(j, t.Head.Bytes))
	if err != nil && !errors.Is(err, engine.ErrPartial) {
		return nil, err
	}
	a.step(j, "그사이 바뀐 것이 있는지 다시 봅니다")
	if err := t.Settle(ctx, from, nil); err != nil {
		return nil, err
	}
	setAside(t) // 그사이 새로 생긴 것 가운데에도 있을 수 있다
	r.Snapshot, r.Files, r.Bytes, r.Changed = snap.ID, t.Files(), t.Head.Bytes, notes.Changed
	r.Problems = t.Problems(notes, missing)
	if snap.Failed > 0 && !slices.ContainsFunc(r.Problems, func(p core.Problem) bool { return p.Code == core.ProbUnreadable }) {
		r.Problems = append(r.Problems, core.Problem{Code: core.ProbUnreadable, Count: int(snap.Failed)})
	}
	r.SuddenChange = sudden(past, *r)
	if r.Result = core.ResOK; len(r.Problems) > 0 {
		r.Result = core.ResPartial
	}

	a.step(j, "기록표와 설정을 함께 저장합니다")
	safeNames(t)
	if err := t.Write(a.manifest(snap.ID)); err != nil {
		return nil, err
	}
	if err := a.saveRecords(ctx, x, it.ID, snap.ID); err != nil {
		return nil, err
	}
	all, err := x.List(ctx)
	if err != nil {
		return nil, nil
	}
	if k, ok := a.keep(*r, all); ok {
		a.step(j, "오래된 사본을 정리합니다")
		if _, err := x.Prune(ctx, k); err != nil && ctx.Err() == nil {
			a.mu.Lock()
			j.Detail = "오래된 사본을 정리하지 못했습니다: " + engine.Code(err)
			a.mu.Unlock()
		}
		if all, err = x.List(ctx); err != nil {
			return nil, nil
		}
	}
	return all, nil
}

// setAside 는 Windows가 다르게 읽는 이름을 "담지 못한 이름"으로 적고, 엔진에게 뺄 것(맨 위의 것만)을 준다.
// 크기만 다른 글자로 된 같은 이름(A.txt와 a.txt)은 앞의 것만 담는다. 되살릴 때 하나가 다른 하나를 덮기 때문이다.
func setAside(t *manifest.Table) (top []string) {
	bad, seen := map[string]bool{}, map[string]bool{}
	for i := range t.Entries {
		e := &t.Entries[i]
		n, up := manifest.Name(*e), path.Dir(e.Path)
		k := kopia.Fold(n)
		switch {
		case bad[up]:
			bad[n] = true
		case kopia.BadOnWindows(n) || seen[k]:
			bad[n] = true
			top = append(top, n)
		}
		seen[k] = true
		if bad[n] {
			e.Hash, e.Why, e.Vol = "", manifest.WhyBadName, false
		}
	}
	return
}

// 기록표를 읽는 쪽은 "CON" 같은 이름을 폴더 밖으로 보고 표 전체를 거절한다. 그래서 담지 않은 이름은 앞에 말을 붙여 적는다. 사람이 보는 문제 목록에는 진짜 이름이 남는다.
const setAsideMark = "(담지 않은 이름) "

func safeNames(t *manifest.Table) {
	for i := range t.Entries {
		if e := &t.Entries[i]; e.Why == manifest.WhyBadName {
			parts := strings.Split(e.Path, "/")
			for k, p := range parts {
				parts[k] = p
				if kopia.BadOnWindows(p) || k == len(parts)-1 {
					parts[k] = setAsideMark + p
				}
			}
			e.Path, e.Raw = strings.Join(parts, "/"), nil
		}
	}
	slices.SortStableFunc(t.Entries, func(a, b manifest.Entry) int { return strings.Compare(manifest.Name(a), manifest.Name(b)) })
}

// trueNames 는 지난 기록표에서 붙인 말을 뗀다. 떼지 않으면 담지 않은 이름이 백업할 때마다 새로 생기고 없어진 것으로 센다.
func trueNames(t *manifest.Table) {
	if t == nil {
		return
	}
	for i := range t.Entries {
		if e := &t.Entries[i]; e.Why == manifest.WhyBadName {
			e.Path = strings.ReplaceAll(e.Path, setAsideMark, "")
		}
	}
}
