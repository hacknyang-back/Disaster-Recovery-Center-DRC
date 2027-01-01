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
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/drill"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/manifest"
)

// Backup 은 백업을 줄에 넣는다.
func (a *App) Backup(item string) *Job {
	at, _ := a.store("") // 어디에 담는 일인지 적어 둔다. 보관할 곳을 바꾼 뒤의 부탁이, 앞의 자리로 이미 돌던 백업의 답을 받으면 안 된다
	return a.enqueue(&Job{Kind: "backup", Item: item, Store: at.ID, do: func(ctx context.Context, j *Job) (any, error) {
		it, err := a.item(item)
		if err != nil {
			return nil, err
		}
		s, err := a.store("")
		if err != nil {
			return nil, err
		}
		a.mu.Lock()
		j.Store = s.ID
		a.mu.Unlock()
		r := core.Run{Target: a.Target().ID, Item: it.ID, Job: "backup", Store: s.ID, Start: a.now(), Scope: &it.Scope}
		var there []engine.Snapshot
		watch, low := []string{s.Path, a.path("work")}, ""
		if it.Kind == "folder" { // DB 전체는 노아의 폴더에 잠깐 뜬다. 폴더는 저장소로 바로 가고 노아의 폴더에는 조금만 쓰므로, 정말 바닥일 때만 멈춘다
			watch, low = watch[:1], watch[1]
		}
		run, done := a.spare(ctx, low, watch...)
		if it.Kind == "folder" {
			there, err = a.backupFolder(run, j, it, s, &r)
		} else {
			there, err = a.backupDB(run, j, it, s, &r)
		}
		err = done(err)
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
	}})
}

// whole 은 기록표까지 다 들어간 사본만 고른다. 백업이 도중에 끊기면 자료만 있는 사본이 남는데, 그것은 견줄 수 없으므로 사본으로 세지 않는다.
func whole(all []engine.Snapshot, item string) (out []engine.Snapshot) {
	truth := map[string]bool{}
	for _, q := range all {
		if f := q.Tags["for"]; f != "" {
			truth[f] = true
		}
	}
	for _, q := range all {
		if (q.Tags["kind"] == "folder" || q.Tags["kind"] == "base") && truth[q.ID] && (item == "" || q.Tags["item"] == item) {
			out = append(out, q)
		}
	}
	return
}

// present 는 우리가 있다고 아는 사본이 저장소에 정말 있는지 견줘, 달라진 것만 적는다.
// 외장 디스크를 바꿔 꽂았거나 누가 지웠으면 여기서 드러난다.
func (a *App) present(store string, all []engine.Snapshot) error {
	now := map[string]bool{}
	for _, q := range whole(all, "") {
		now[q.ID] = true
	}
	known, gone, seen := []string{}, map[string]bool{}, map[string]bool{}
	for _, e := range a.Evidence() {
		if r := e.Run; r != nil && r.Job == "backup" && r.Store == store && r.Snapshot != "" {
			known = append(known, r.Snapshot)
			seen[r.Snapshot] = true
		}
		if r := e.Run; r != nil && r.Job == "copy" && r.Store == store { // 다른 장소에 있다고 적은 것. 사무실에서 정리한 사본은 그 사실이 옮겨 가 여기서도 목록에서 빠진다
			for _, h := range r.Holds {
				known = append(known, h.Snapshot)
				seen[h.Snapshot] = true
			}
		}
		if c := e.Check; c != nil && c.What == "present" && c.Store == store {
			for _, id := range c.Value.Gone {
				gone[id] = true
			}
			for _, id := range c.Value.Back {
				delete(gone, id)
			}
			for _, id := range c.Value.New {
				seen[id] = true
			}
		}
	}
	for _, q := range all {
		now[q.ID] = now[q.ID] || q.Tags["kind"] == engine.KindLog
	}
	for _, id := range a.lastLogs(store) {
		known = append(known, id)
		seen[id] = true
	}
	var v core.CheckValue
	for _, id := range known {
		if !now[id] && !gone[id] && len(v.Gone) < 5000 {
			v.Gone = append(v.Gone, id)
		} else if now[id] && gone[id] && len(v.Back) < 5000 {
			v.Back = append(v.Back, id)
		}
	}
	for _, q := range whole(all, "") { // 상태 폴더를 옛것으로 되돌렸거나 기록이 빠졌으면, 저장소에 우리가 모르는 사본이 있다
		if !seen[q.ID] && len(v.New) < 5000 {
			v.New = append(v.New, q.ID)
		}
	}
	slices.Sort(v.New)
	if len(v.Gone)+len(v.Back)+len(v.New) == 0 {
		return nil
	}
	return a.record(core.Evidence{Check: &core.Check{Target: a.Target().ID, Store: store, What: "present", At: a.now(), Value: v}})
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

// backupFolder 는 백업을 끝까지 하고, 끝난 뒤 저장소에 있는 사본들을 함께 준다.
func (a *App) backupFolder(ctx context.Context, j *Job, it core.Item, s core.Store, r *core.Run) ([]engine.Snapshot, error) {
	root := it.Scope.Path
	past := a.runs(it.ID)
	if st, err := os.Stat(root); err != nil || !st.IsDir() {
		return nil, fmt.Errorf("%w: 지킬 폴더가 없습니다: %s", os.ErrNotExist, root)
	}
	if at, err := real(root); err != nil || at != root {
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

	a.step(j, "원본을 읽어 기록표를 만듭니다")
	var live []string
	for _, p := range a.plat.LiveDBPaths(ctx) {
		if q, err := filepath.EvalSymlinks(p.Path); err == nil {
			live = append(live, q)
		}
	}
	o := manifest.Options{Round: len(past)}
	// 엔진은 크기와 시각만 보고 지난 내용을 이어 쓴다. 지난 내용을 우리가 모르면 엔진도 다시 읽게 한다
	reread := len(past) > 0 && past[len(past)-1].Snapshot == ""
	for i := len(past) - 1; i >= 0 && o.Prev == nil; i-- {
		if past[i].Snapshot != "" {
			o.Prev, _ = manifest.Read(a.manifest(past[i].Snapshot)) // 읽지 못하면 모두 다시 읽는다
		}
	}
	reread = reread || len(past) > 0 && o.Prev == nil || a.lastFailed(it.ID, s.ID)
	// 엔진은 저장소에 있는 가장 새 사본에 견준다. 그것이 우리가 아는 마지막 사본이 아니면(디스크를 바꿔 꽂았거나 기록 전에 꺼졌으면) 우리가 본 변화와 엔진이 보는 변화가 다르다
	if all, err := x.List(ctx); err != nil {
		return nil, err
	} else if !reread { // 기록장을 새로 시작했으면 아는 사본은 없는데 저장소에는 있다. 그때도 다르다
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
	h := a.plat.Describe()
	r.AsOf = a.now() // 붙잡기 바로 앞이다. 이 뒤에 바뀐 것은 들었을 수도 있고 아닐 수도 있다
	from := root
	if a.again != nil { // 원본에 다시 물을 수 있을 때만 붙잡는다. 까닭은 again에 적었다
		f, err := a.plat.Freeze(ctx, root)
		if err != nil {
			return nil, err
		}
		defer f.Release()
		from = f.Path
		for i, p := range live { // 켜진 DB의 폴더도 붙잡은 자리의 이름으로 부른다
			if rel, err := filepath.Rel(root, p); err == nil && filepath.IsLocal(rel) {
				live[i] = filepath.Join(from, rel)
			}
		}
	}
	o.LiveDBs = live
	missing := manifest.Missing(from, it.Scope.Must)
	t, notes, err := manifest.Build(ctx, from, core.ManifestHead{Item: it.ID, AsOf: r.AsOf.UTC(), Scope: it.Scope, Host: h.Name, OS: h.OS}, o)
	if err != nil {
		return nil, err
	}

	a.step(j, "저장합니다")
	unread, all := leaveOut(t.Unread())
	snap, err := x.Backup(ctx, engine.BackupSpec{ReadFrom: from, RecordAs: "/" + it.ID, Exclude: slices.Concat(it.Scope.Exclude, t.Head.Skipped, unread),
		Tags: map[string]string{"item": it.ID, "kind": "folder"}, Rehash: reread || all || notes.Unsure || len(notes.Silent) > 0}, a.progress(j, t.Head.Bytes))
	if err != nil && !errors.Is(err, engine.ErrPartial) {
		return nil, err
	}
	a.step(j, "그사이 바뀐 것이 있는지 다시 봅니다")
	if err := t.Settle(ctx, from, live); err != nil {
		return nil, err
	}
	if from != root {
		if err := a.again(t, from, root); err != nil {
			return nil, err
		}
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
		return nil, err
	}
	if err := a.saveRecords(ctx, x, it.ID, snap.ID, a.manifest(snap.ID), drill.ManifestName); err != nil {
		return nil, err
	}
	return a.tidyUp(ctx, j, x, r), nil
}

// leaveOut 은 우리가 읽지 못한 것 가운데 엔진에게도 빼라고 할 것이다. 한 번 담은 파일이면 엔진은 크기와 시각이 같다고 열어 보지도 않고 옛 내용을 이어 담는다.
// 화면에는 "못 읽음"이라고 나오는데 되살리면 옛 파일이 나오고, 그것이 언제의 내용인지 알 길이 없다.
// 너무 많아 명령줄에 다 적을 수 없거나, 글자가 깨진 이름이라 그대로 넘길 수 없으면(엔진이 다른 이름으로 읽어 멀쩡한 것이 빠진다) all이다. 그때는 엔진이 모든 파일을 열어 보게 한다. 그러면 못 여는 것은 스스로 뺀다. 오래 걸리지만 틀리지 않는다.
func leaveOut(unread []string) (names []string, all bool) {
	n := 0
	broken := false
	for _, s := range unread {
		n += len(s) + 32
		broken = broken || !utf8.ValidString(s) || strings.ContainsRune(s, utf8.RuneError)
	}
	if n > 100_000 || broken {
		return nil, true
	}
	return unread, false
}

// tidyUp 은 백업이 끝난 뒤 저장소에 있는 사본들을 세고, 오래된 것을 정리한다. 백업은 이미 됐으므로 여기서 안 된 것은 백업의 실패가 아니다.
func (a *App) tidyUp(ctx context.Context, j *Job, x engine.Session, r *core.Run) []engine.Snapshot {
	all, err := x.List(ctx)
	if err != nil {
		return nil // 다음 백업이나 읽기 검사가 다시 센다
	}
	if k, ok := a.keep(*r, all); ok {
		a.step(j, "오래된 사본을 정리합니다")
		if _, err := x.Prune(ctx, k); err != nil && ctx.Err() == nil {
			a.note(j, "오래된 사본을 정리하지 못했습니다: "+engine.Code(err)) // 백업은 됐다
		}
		if all, err = x.List(ctx); err != nil {
			return nil
		}
	}
	return all
}

// lastFailed 는 이 항목의 마지막 시험이 원본과 달랐고 그 뒤로 새 사본이 없는지다. 그러면 다음 백업은 모두 다시 읽어 담는다.
// 그 뒤에 끊긴 시험이나 더 옛 사본의 시험은 그 실패를 지우지 못한다.
func (a *App) lastFailed(item, store string) bool {
	var failed *core.Drill
	for _, e := range a.Evidence() {
		if r := e.Run; r != nil && r.Item == item && r.Job == "backup" && r.Snapshot != "" {
			failed = nil
		}
		if d := e.Drill; d != nil && d.Item == item && d.From.Store == store {
			switch t := core.Truth(*d); {
			case len(t) > 0 && t[0].State == core.Fail:
				if failed == nil || !d.From.AsOf.Before(failed.From.AsOf) {
					failed = d
				}
			case len(t) > 0 && t[0].State == core.Unknown, failed != nil && d.From.AsOf.Before(failed.From.AsOf):
			default:
				failed = nil
			}
		}
	}
	return failed != nil
}

// tested 는 정리할 때 언제나 남길 사본이다: 지금 초록의 근거와, 항목마다 끝까지 되살려 봐서 모두 같았던 것 가운데 가장 새 것.
// 뒤의 것은 마지막 시험이 "일부만"이어도 남긴다. 읽지 못하게 된 파일은 그 사본에만 들어 있을 수 있다.
// 못 읽은 파일 없이 뜬 가장 새 사본과, 우리 기록에 없는 온전한 사본도 남긴다. 기록장을 새로 시작한 뒤에는 무엇이 귀한지 모른다.
// 다 읽은 가장 새 사본이 되살려 보니 깨져 있었으면, 깨졌다고 드러나지 않은 가장 새 것도 함께 남긴다.
// 지금 저장소에 있는 것(all)만 본다. 다른 디스크에 있는 사본을 믿고 이 디스크의 것을 지우면 안 된다.
func (a *App) tested(all []engine.Snapshot) (out []string) {
	there, known := map[string]bool{}, map[string]bool{}
	for _, q := range all {
		there[q.ID] = true
	}
	last, read := map[string]core.Drill{}, map[string][]string{}
	for _, e := range a.Evidence() {
		if d := e.Drill; d != nil && d.Scope == "full" {
			if t := core.Truth(*d); len(t) == 0 || t[0].State != core.Unknown { // 끊긴 시험은 앞의 결과를 지우지 않는다
				last[d.From.Snapshot] = *d
			}
		}
		if r := e.Run; r != nil && r.Job == "backup" && r.Snapshot != "" {
			known[r.Snapshot] = true
			if there[r.Snapshot] && !slices.ContainsFunc(r.Problems, func(p core.Problem) bool { return p.Code == core.ProbUnreadable || p.Code == core.ProbMustMissing }) {
				read[r.Item] = append(read[r.Item], r.Snapshot)
			}
		}
	}
	best := map[[2]string]core.From{}
	for _, d := range last {
		if k := [2]string{d.Item, d.From.Store}; there[d.From.Snapshot] && len(core.Truth(d)) == 0 && !d.From.AsOf.Before(best[k].AsOf) {
			best[k] = d.From
		}
	}
	for _, f := range best {
		out = append(out, f.Snapshot)
	}
	for _, ids := range read {
		out = append(out, ids[len(ids)-1])
		for i := len(ids) - 1; i >= 0; i-- {
			if t := core.Truth(last[ids[i]]); last[ids[i]].ID == "" || len(t) == 0 || t[0].State != core.Fail {
				out = append(out, ids[i])
				break
			}
		}
	}
	for _, q := range whole(all, "") {
		if !known[q.ID] {
			out = append(out, q.ID)
		}
	}
	for _, c := range a.Verdict().Cells {
		if c.Proven != nil {
			out = append(out, c.Proven.Snapshot)
		}
	}
	return
}

func (a *App) manifest(snap string) string { return a.path("manifests", snap+".gz") }

// saveRecords 는 노아의 설정과 기록과 이 사본의 기록표를 같은 저장소에 넣는다. 비밀은 넣지 않는다.
func (a *App) saveRecords(ctx context.Context, x engine.Session, item, snap, truth, name string) error {
	d, err := os.MkdirTemp(a.path("tmp"), "records-"+a.tempTag)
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
	if err := copyFile(truth, filepath.Join(d, name)); err != nil {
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
		all := float64(p.Files)
		if prev != nil {
			all = max(all, float64(prev.Files))
		}
		if n++; n > 1 && r.Start.Sub(p.Start) <= 14*24*time.Hour { // 첫 백업은 모두 새 파일이라 세지 않는다
			rates = append(rates, float64(p.Changed)/all)
		}
		prev = p
	}
	if prev == nil {
		return false
	}
	if r.Files*2 < prev.Files { // 갑자기 절반 밑으로 줄었다
		return true
	}
	if r.Changed < 5 {
		return false
	}
	mid := 0.0
	if slices.Sort(rates); len(rates) > 0 {
		mid = rates[len(rates)/2]
	}
	rate := float64(r.Changed) / float64(max(r.Files, prev.Files)) // 없어진 파일도 바뀐 것에 들어 있다
	return rate > 0.2 && rate > 5*mid
}

// keep 은 옛 사본을 정리할 때 남길 것이다. 이상한 날에는 멈춘다: 나쁜 새 사본이 멀쩡한 옛 사본을 밀어내면 안 된다.
// 문제가 있는 항목은 그 항목의 사본을 모두 남기고, 다른 항목은 규칙대로 정리한다. 한 항목의 문제로 디스크가 끝없이 차면 안 된다.
func (a *App) keep(r core.Run, all []engine.Snapshot) (k engine.KeepRule, ok bool) {
	t, bad := a.Target(), map[string]bool{}
	if core.Unreadable(t, a.Evidence()) { // 기록장을 믿을 수 없으면 무엇이 멀쩡한지 모른다
		return k, false
	}
	k = engine.KeepRule{Daily: t.Keep.Daily, Weekly: t.Keep.Weekly, Monthly: t.Keep.Monthly, Always: a.tested(all)}
	acked := slices.ContainsFunc(a.Evidence(), func(e core.Evidence) bool {
		return e.Check != nil && e.Check.What == "ack" && e.Check.Value.Run == r.ID
	})
	// 파일 몇 개를 못 읽었거나 도중에 바뀐 것은 날마다 있을 수 있는 일이다. 바쁜 DB에서 기준점을 못 얻는 것도 그렇다. 꼭 있어야 하는 것이 없거나 DB를 뺀 것은 아니다
	bad[r.Item] = r.SuddenChange && !acked || slices.ContainsFunc(r.Problems, func(p core.Problem) bool {
		return !slices.Contains([]string{core.ProbUnreadable, core.ProbChanging, core.ProbSpecial, core.ProbBadName, core.ProbNoMark}, p.Code)
	})
	for _, c := range a.Verdict().Cells {
		for _, x := range c.Reasons {
			switch {
			case slices.Contains([]string{"record_gap", "clock", "tampered", "store_moved"}, x.Code): // 무엇이 멀쩡한지 우리가 모른다
				return k, false
			case x.State == core.Fail || x.Code == "bad_record" || x.Code == "sudden_change" || x.Code == "copy_gone" || x.Code == "newest_gone":
				bad[c.Item] = true
			}
		}
	}
	for _, q := range all {
		if bad[q.Tags["item"]] && q.Tags["for"] == "" {
			k.Always = append(k.Always, q.ID)
		}
	}
	return k, true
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
			if c := e.Check; c != nil && c.What == "read_part" && c.Store == s.ID && c.Value.Of == readRounds && c.Value.Reason == "" {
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
		a.step(j, fmt.Sprintf("저장한 자료를 읽어 봅니다(%d/%d)", part+1, readRounds))
		c := core.Check{Target: a.Target().ID, Store: s.ID, What: "read_part", Value: core.CheckValue{Part: part, Of: readRounds}}
		v, all, err := a.readPart(ctx, s, part)
		if c.At = a.now(); err != nil && !errors.Is(err, engine.ErrCorrupt) {
			if ctx.Err() == nil { // 읽지 못했다는 것도 사실이다. 적지 않으면 저장소가 사라져도 초록이 남는다
				c.Value.Reason = problemCode(err)
				if werr := a.record(core.Evidence{Check: &c}); werr != nil {
					return nil, werr
				}
			}
			return nil, err
		}
		if err != nil && v.Bad == 0 {
			v.Bad = 1
		}
		c.Value.Bad, c.Value.OK = int(v.Bad), v.Bad == 0
		if err := a.record(core.Evidence{Check: &c}); err != nil {
			return v, err
		}
		return v, a.present(s.ID, all)
	}})
}

func (a *App) readPart(ctx context.Context, s core.Store, part int) (v engine.VerifyResult, all []engine.Snapshot, err error) {
	sec, err := a.secrets(s)
	if err != nil {
		return
	}
	x, err := a.eng.Open(ctx, repoOf(s), sec, engine.OpenOpts{ReadOnly: true})
	if err != nil {
		return
	}
	defer x.Close()
	if all, err = x.List(ctx); err != nil {
		return
	}
	v, err = x.VerifyPart(ctx, part, readRounds)
	return
}
