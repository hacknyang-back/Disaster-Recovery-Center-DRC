package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/workload"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/drill"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine/kopia"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/manifest"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform/windows"
)

// 이 파일의 RunWindows, backupWindows는 공통의 Run, Backup, backupFolder와 같은 순서로 일한다. 다른 것은 셋이다.
//
//  1. 원본을 바로 읽지 않고, 한 순간을 붙잡은 것(VSS)에서 읽는다. 다른 프로그램이 열어 둔 파일도 읽힌다
//  2. Windows가 다르게 읽는 이름(CON, 끝의 점)은 담지 않고 "담지 못한 이름"으로 센다. 사본에 하나라도 있으면 되살릴 때 전체를 거절하기 때문이다
//  3. 되살린 폴더의 권한을 노아의 주인에게 넘긴다
//
// DB는 Windows에서 아직 받지 않는다(접수대가 거절한다). 그래서 변경 기록을 담는 일과, 운영 DB의 디스크를 지키는 일(spare)이 여기에는 없다.
// 0.4부터 공통의 backupFolder도 원본에 다시 묻는 일(App.again)을 건네주면 붙잡아서 읽는다. 그래도 위의 셋과 원본에 다시 묻는 일(trueSizes)이 여기에만 있어서 이 파일은 남아 있다(docs/windows/REQUESTS.md의 1번). 그때까지 공통이 바뀌면 TestCopiedFromCommon이 떨어져 알려 준다.

// RunWindows 는 복사와 잠금 관리를 별도로 돌린다. VSS와 되살리기는 한 번에 하나씩 한다.
func (a *App) RunWindows(ctx context.Context, schedule bool) {
	var remote sync.WaitGroup
	remote.Go(func() { a.windowsLane(ctx, true, schedule, a.wakeFar, a.planFar) })
	a.windowsLane(ctx, false, schedule, a.wake, a.plan)
	remote.Wait()
}

func (a *App) windowsLane(ctx context.Context, far, schedule bool, wake <-chan struct{}, plan func()) {
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		if schedule {
			plan()
		}
		for {
			a.mu.Lock()
			paused := a.now().Before(a.pauseUntil)
			i := slices.IndexFunc(a.jobs, func(j *Job) bool { return j.far == far && !(paused && heldJob(j)) })
			if i < 0 || ctx.Err() != nil {
				a.mu.Unlock()
				break
			}
			j := a.jobs[i]
			jctx, cancel := context.WithCancel(ctx)
			if heldJob(j) {
				jctx = workload.With(jctx, a.loadMode)
			}
			j.cancel, j.Start = cancel, a.now()
			a.mu.Unlock()
			run := j.do
			if !far {
				run = a.doWindows
			}
			res, err := run(jctx, j)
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

func (a *App) doWindows(ctx context.Context, j *Job) (any, error) {
	s, err := a.store(j.Store)
	if j.Kind == "backup" { // 줄에 서 있는 동안 보관할 곳이 바뀌었을 수 있다. 백업은 시작할 때의 자리에 담는다
		if s, err = a.store(""); err == nil {
			a.mu.Lock()
			j.Store = s.ID
			a.mu.Unlock()
		}
	}
	if err == nil && s.Kind == "folder" {
		if err = a.reach(s.Path); err == nil && !gone(s.Path) { // 없는 까닭은 엔진이 가려서 말한다. 되살려 보다가 꺼졌으면 칸의 허락이 남아 있다
			if err = kopia.CheckMarker(s.Path); err != nil {
				err = fmt.Errorf("%w. 보관하던 저장소 표시가 없습니다. 연결한 디스크와 폴더를 확인하세요", err)
			} else if err = a.guardStore(s.Path); err == nil {
				err = windows.LeaveRoom(s.Path)
			}
		}
	}
	if j.Kind == "backup" {
		if it, e := a.item(j.Item); e == nil && err != nil && s.ID != "" { // 쓰는 일은 여기서 멈춘다. 적지 않으면 어제의 초록이 그대로 보인다
			r := core.Run{Target: a.Target().ID, Item: it.ID, Job: "backup", Store: s.ID, Start: a.now(), End: a.now(), Scope: &it.Scope, Result: core.ResFailed, Problems: []core.Problem{{Code: problemCode(err)}}}
			return r, errors.Join(err, a.record(core.Evidence{Run: &r}))
		}
		return a.backupJob(ctx, j, s, err)
	}
	res, err := j.do(ctx, j) // 읽기만 하는 일은 닿지 못하면 스스로 그렇게 적는다
	if r, ok := res.(Restored); ok && r.Path != "" {
		at := r.Path
		if _, in := nests.Load(filepath.Dir(at)); in {
			at = filepath.Dir(at)
		}
		// 원래 ACL을 그대로 옮기지 않는다. 같은 것으로 확인된 경우에만 범위를 넓힌다.
		r.Quality = "limited"
		if err == nil && r.OK {
			a.restoreCreated(ctx, j.Item, r)
		}
		openDisk, e := a.handOver(at)
		if openDisk {
			r.Text += ". 이 디스크에는 폴더 권한이 없어서, 이 디스크를 여는 사람은 누구나 되살린 자료를 볼 수 있습니다"
		} else if e != nil && err == nil {
			err = fmt.Errorf("되살렸지만 폴더의 권한을 넘기지 못했습니다. 관리자로 열어 보세요: %s\n%w", r.Path, e)
		}
		if err == nil && !openDisk {
			a.checkAttributes(ctx, j.Item, &r)
		}
		describeRestore(&r, err)
		res = r
	}
	return res, err
}

func describeRestore(r *Restored, err error) {
	switch {
	case err != nil || r.Files.Missing+r.Files.Mismatch > 0 || len(r.Missing) > 0:
		r.Quality = "failed"
		r.OK = false
	case !r.OK || r.Files.HashEqual != r.Files.Total || r.Files.HashEqual == 0 || r.Files.Extra+r.Files.SkippedDB > 0:
		r.Quality = "partial"
		r.OK = false
		r.Text = "일부만 확인했습니다. " + r.Text
	case r.Quality == "limited" || r.Files.MetaDiff > 0 || r.Files.LinksOut > 0:
		r.Quality = "limited"
		r.Text = fmt.Sprintf("내용 복원 성공 · 속성 제한. 시각이나 읽기 전용 속성 등이 다른 항목 %d개. ", r.Files.MetaDiff) + r.Text
	default:
		r.Quality = "complete"
		r.Text = "검사한 범위에서 완전 복원. " + r.Text
	}
	if r.Quality != "failed" {
		r.Text += fmt.Sprintf(". SHA-256 일치 %d개, %d바이트. Windows 권한은 새로 설정합니다. 숨김과 추가 스트림은 강제로 옮기지 않습니다. 생성 시각은 이 PC에 기록이 있는 쓰기 가능한 일반 파일만 복원을 시도합니다", r.Files.HashEqual, r.Bytes)
	}
}

// gone 은 보관하는 폴더가 지금 보이지 않는지다.
func gone(p string) bool { _, err := os.Lstat(p); return err != nil }

// handOver 는 되살린 폴더를 노아의 주인에게 넘긴다. 되살린 것은 시스템, 관리자, 주인만 볼 수 있다. 원래 폴더의 권한은 사본에 들어 있지 않다.
// 권한이 없는 디스크(exFAT, 공유 폴더)에서는 가릴 수 없으므로 open으로 알린다.
func (a *App) handOver(dir string) (open bool, err error) {
	if ok, err := windows.HasRights(dir); err != nil || !ok {
		return err == nil, err
	}
	var more []string
	if o := windows.Owner(a.o.Dir); o != "" {
		more = append(more, o)
	}
	return false, windows.Private(dir, more...)
}

// reach 는 보관하는 곳에 쓰기 전에 본다. 공유 폴더면 저장해 둔 계정으로 먼저 잇는다. 보관하는 폴더가 링크로 바뀌어 있으면 쓰지 않는다.
func (a *App) reach(p string) error {
	if err := a.joinStore(p); err != nil {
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

// backupJob 은 doWindows가 확인한 바로 그 자리(s)에 담는다. 여기서 다시 물으면, 그사이 바뀐 자리에 확인 없이 쓰게 된다.
func (a *App) backupJob(ctx context.Context, j *Job, s core.Store, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	it, err := a.item(j.Item)
	if err != nil {
		return nil, err
	}
	r := core.Run{Target: a.Target().ID, Item: it.ID, Job: "backup", Store: s.ID, Start: a.now(), Scope: &it.Scope}
	there, err := a.backupWindows(ctx, j, it, s, &r)
	r.End = a.now()
	if err != nil && ctx.Err() == nil && gone(s.Path) { // 쓰던 디스크가 뽑히면 엔진은 자료가 깨졌다고도 한다. 깨진 것이 아니라 없는 것이다
		err = because(engine.ErrUnreachable, err)
	}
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
	if err := a.joinSource(root); err != nil {
		return nil, err
	}
	if st, err := os.Stat(root); err != nil || !st.IsDir() {
		return nil, fmt.Errorf("%w: 지킬 폴더가 없습니다: %s", os.ErrNotExist, root)
	}
	g, err := windows.Hold(root) // 붙잡을 때까지 쥐고 있는다. 확인한 폴더와 읽는 폴더가 달라질 틈이 없다. 정션도 여기서 걸린다
	if errors.Is(err, windows.ErrMoved) {
		return nil, fmt.Errorf("%w\n%s 는 지금 %s 를 가리킵니다", problem("root_is_link"), root, windows.Final(root))
	}
	if err != nil {
		return nil, err
	}
	defer g.Close()
	may, err := a.readerFor(root)
	if err != nil {
		return nil, err
	}
	if may != nil {
		defer may.Close()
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
			loaded := workload.Time(ctx, "manifest_read_ns")
			o.Prev, _ = manifest.Read(a.manifest(past[i].Snapshot))
			loaded()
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
		if err := g.Same(f.Path); err != nil {
			return nil, err
		}
		from = f.Path
	case ctx.Err() != nil:
		return nil, ctx.Err()
	default: // 공유 폴더와 exFAT에는 붙잡는 기능이 없다. 있는 그대로 읽고, 다른 프로그램이 잠근 것은 "못 읽음", 도중에 바뀐 것은 "바뀌는 중"으로 센다
		if !errors.Is(err, windows.ErrNoFreeze) {
			return nil, err
		}
		if ok, e := windows.HasRights(root); windows.IsSystem() && (e != nil || ok) { // 읽는 도중에 폴더 하나를 링크로 바꿔치면 서비스가 엉뚱한 곳을 읽게 된다. 링크가 없는 디스크와 공유 폴더만 그냥 읽는다
			return nil, fmt.Errorf("한 순간의 모습을 붙잡지 못해 백업하지 않았습니다. Windows의 \"Volume Shadow Copy\" 서비스와 디스크의 빈 자리를 확인해 주세요\n%w", errors.Join(err, e))
		}
		a.mu.Lock()
		j.Detail = "한 순간의 모습을 붙잡지 못해 파일을 하나씩 읽었습니다. 다른 프로그램이 잠근 파일은 담지 못했을 수 있습니다\n" + err.Error()
		a.mu.Unlock()
	}
	if stop, err := manifest.WatchChangeTime(from); err == nil {
		defer stop()
	}
	lack := missing(from, it.Scope.Must, may)

	a.step(j, "원본을 읽어 기록표를 만듭니다")
	h := a.plat.Describe()
	built := workload.Time(ctx, "build_ns")
	t, notes, err := manifest.Build(ctx, from, core.ManifestHead{Item: it.ID, AsOf: r.AsOf.UTC(), Scope: it.Scope, Host: h.Name, OS: h.OS}, o)
	if err != nil {
		return nil, err
	}
	built()
	authorize := workload.Time(ctx, "authorize_ns")
	hidden, err := hideDenied(t, &notes, from, may)
	authorize()
	if err != nil {
		return nil, err
	}
	links := a.canLink()
	dedup := workload.Time(ctx, "names_ns")
	bad := slices.Concat(setAside(t), hidden, setLinks(t, from, links))
	dedup()
	var view coverage
	view.rules(from, it.Scope.Exclude, may)
	access := workload.Time(ctx, "access_ns")
	if err := view.access(ctx, from, t, hidden, from == root); err != nil {
		return nil, err
	}
	access()
	bad = append(bad, unread(t, hidden)...)

	a.step(j, "저장합니다")
	snap, err := x.Backup(ctx, engine.BackupSpec{ReadFrom: from, RecordAs: "/" + it.ID, Exclude: slices.Concat(it.Scope.Exclude, t.Head.Skipped, bad),
		Tags: map[string]string{"item": it.ID, "kind": "folder"}, Rehash: reread || notes.Unsure || len(notes.Silent) > 0}, a.progress(j, t.Head.Bytes))
	if err != nil && !errors.Is(err, engine.ErrPartial) {
		return nil, err
	}
	a.step(j, "그사이 바뀐 것이 있는지 다시 봅니다")
	settled := workload.Time(ctx, "settle_ns")
	if err := t.Settle(ctx, from, nil); err != nil {
		return nil, err
	}
	settled()
	authorize = workload.Time(ctx, "authorize_ns")
	if _, err := hideDenied(t, nil, from, may); err != nil {
		return nil, err
	}
	authorize()
	setLinks(t, from, links)
	sizes := workload.Time(ctx, "size_ns")
	if err := verifySizes(ctx, t, from, root); err != nil {
		return nil, err
	}
	sizes()
	dedup = workload.Time(ctx, "names_ns")
	setAside(t)
	dedup() // 그사이 새로 생긴 것 가운데에도 있을 수 있다
	r.Snapshot, r.Files, r.Bytes, r.Changed = snap.ID, t.Files(), t.Head.Bytes, notes.Changed
	r.Problems = t.Problems(notes, lack)
	checkStoredCount(t, snap, r)
	view.Snapshot = snap.ID
	view.changes(o.Prev, t)
	r.SuddenChange = sudden(past, *r) || shrunk(view.PreviousBytes, r.Bytes) || view.Deleted >= 5 && view.Deleted*5 >= view.Previous
	if r.Result = core.ResOK; len(r.Problems) > 0 {
		r.Result = core.ResPartial
	}

	a.step(j, "기록표와 설정을 함께 저장합니다")
	written := workload.Time(ctx, "manifest_write_ns")
	safeNames(t)
	if err := t.Write(a.manifest(snap.ID)); err != nil {
		return nil, err
	}
	written()
	if err := a.saveRecords(ctx, x, it.ID, snap.ID, a.manifest(snap.ID), drill.ManifestName); err != nil {
		return nil, err
	}
	record := recordedCoverage{coverage: view}
	if r.Result == core.ResOK {
		metadata := workload.Time(ctx, "attributes_ns")
		a.step(j, "파일과 폴더의 속성을 확인합니다")
		record.Attributes = inspectAttributes(ctx, from, t, a.progress(j, int64(len(t.Entries))))
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		metadata()
		if record.Attributes.Created != "" {
			if err := writeFile(a.modifiedPath(it.ID), record.Attributes.modified); err != nil {
				a.note(j, "하위 폴더 수정 시각을 기록하지 못했습니다")
			}
			if err := writeFile(a.creationPath(it.ID), record.Attributes.times); err != nil {
				a.note(j, "파일 생성 시각을 기록하지 못했습니다")
			}
		}
	}
	if b, e := json.Marshal(record); e == nil {
		if err := writeFile(a.coveragePath(it.ID), b); err != nil {
			a.note(j, "파일 증감 요약을 저장하지 못했습니다")
		}
	}
	all, err := x.List(ctx)
	if err != nil {
		return nil, nil
	}
	if k, ok := a.keep(*r, all); ok {
		// 정상 폴더 사본과 그 기록표는 자동 정리에서 제외한다. 보존 설정은 그대로 둔다.
		for _, q := range all {
			if q.Tags["kind"] == "folder" && q.Failed == 0 {
				k.Always = append(k.Always, q.ID)
			}
		}
		if len(engine.Expired(all, k)) == 0 {
			return all, nil
		}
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

// unread 는 우리가 읽지 못한 것을 엔진도 담지 않게 한다. 한 번 담은 파일이면 엔진은 크기와 시각이 같다고 열어 보지도 않고 옛 내용을 이어 담는다(시험에서 드러났다).
// 화면에는 "못 읽음"이라고 나오는데 되살리면 옛 파일이 나온다. 그것이 옛 내용인지 알 길이 없다.
func unread(t *manifest.Table, had []string) (out []string) {
	for _, e := range t.Entries {
		if n := manifest.Name(e); e.Why == manifest.WhyUnreadable && !slices.Contains(had, n) {
			out = append(out, n)
		}
	}
	return
}

// setLinks 는 담아도 되살릴 수 없는 링크를 "담지 않은 것"으로 적고, 엔진에게 뺄 것을 준다. 하나라도 담기면 그것 때문에 되살리기 전체가 멈춘다(시험에서 드러났다).
// 폴더를 가리키는 링크는 엔진이 시각을 적지 못하고, 폴더 밖을 가리키는 링크는 어차피 내용이 사본에 없다. 담는 것은 이 사본 안의 파일을 가리키는 링크뿐이다.
func setLinks(t *manifest.Table, from string, can bool) (out []string) {
	if !slices.ContainsFunc(t.Entries, func(e manifest.Entry) bool { return e.Type == "l" && e.Why == "" }) {
		return nil
	}
	file := map[string]bool{}
	for _, e := range t.Entries {
		file[manifest.Name(e)] = e.Type == "f" && e.Why == ""
	}
	for i := range t.Entries {
		e := &t.Entries[i]
		if e.Type != "l" || e.Why != "" {
			continue
		}
		n := manifest.Name(*e)
		to, err := os.Readlink(from + `\` + filepath.FromSlash(n))
		if err == nil && can && !filepath.IsAbs(to) && !strings.HasPrefix(to, `\`) && file[path.Join(path.Dir(n), filepath.ToSlash(to))] {
			continue
		}
		e.Hash, e.Why, e.Vol = "", manifest.WhySpecial, false
		out = append(out, n)
	}
	return
}

// canLink 는 이 계정이 링크를 만들 수 있는지다. 보통 권한에서는 만들 수 없어서, 링크가 든 사본은 되살려 볼 수 없다.
func (a *App) canLink() bool {
	d, err := os.MkdirTemp(a.o.Dir, "link-")
	if err != nil {
		return false
	}
	defer os.RemoveAll(d)
	return os.Symlink("x", filepath.Join(d, "y")) == nil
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
	if !slices.IsSortedFunc(t.Entries, byName) {
		slices.SortStableFunc(t.Entries, byName)
	}
}
func byName(a, b manifest.Entry) int { return strings.Compare(manifest.Name(a), manifest.Name(b)) }
