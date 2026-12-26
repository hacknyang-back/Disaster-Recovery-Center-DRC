// Package rescue 는 새 컴퓨터에서 복구 종이의 값만으로 되살린다. 노아의 옛 설정도, 기록도, 켜져 있는 일꾼도 쓰지 않는다.
// 빈 폴더에만 쓴다. 원래 자리로 옮기는 일은 사람이 한다.
package rescue

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/dbrescue"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/drill"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/manifest"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/paper"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/s3"
)

type Options struct {
	Paper  paper.Paper
	Engine engine.Engine
	Into   string            // 없는 폴더이거나 빈 폴더
	Item   string            // 비우면 모두
	Before time.Time         // 이 시각까지의 사본만. 공격을 받았으면 그 전으로
	At     time.Time         // DB를 이 시각까지 되돌린다
	Host   drill.Host        // DB를 켜 볼 칸. 비우면 DB는 받지 않는다
	PG     string            // PostgreSQL 프로그램 폴더. 비우면 찾는다
	Say    func(line string) // 지금 하는 일
}

type Result struct {
	Item     string           `json:"item"`
	Name     string           `json:"name"`
	Kind     string           `json:"kind"`
	Path     string           `json:"path"`
	Snapshot string           `json:"snapshot"`
	AsOf     time.Time        `json:"as_of"`
	Fetch    float64          `json:"fetch"`
	Compare  float64          `json:"compare"`
	Files    core.FileCompare `json:"files"`
	Missing  []string         `json:"missing,omitempty"`
	Bytes    int64            `json:"bytes"`
	OK       bool             `json:"ok"`
	Text     string           `json:"text"`
	DB       *core.DBCompare  `json:"db,omitempty"`
	Rows     int64            `json:"rows,omitempty"`
	Replay   float64          `json:"replay,omitempty"` // DB를 켜고 변경 기록을 다시 돌린 시간
	Start    string           `json:"start,omitempty"`  // DB를 켜는 명령
	Notes    []string         `json:"notes,omitempty"`
	Goal     core.Goal        `json:"goal"`            // 백업할 때 정해 둔 목표. 저장소 안의 기록에서 읽는다
	Total    float64          `json:"total,omitempty"` // 이 항목을 시작해서 끝낼 때까지
	Done     time.Time        `json:"done,omitzero"`
}

// Log 는 결과를 훈련 기록의 한 줄로 바꾼다. 보고서는 이것만 본다.
func (r Result) Log(from core.From, m core.Machine) core.ItemLog {
	l := core.ItemLog{Item: r.Item, Name: r.Name, Goal: r.Goal, OK: r.OK, Text: r.Text, Path: r.Path, Run: r.Start, Notes: r.Notes}
	if r.Snapshot == "" {
		return l
	}
	from.Snapshot, from.AsOf = r.Snapshot, r.AsOf
	d := core.Drill{Format: core.FormatDrill, Item: r.Item, Kind: "folder", Scope: "full", From: from, Start: r.Done.Add(-time.Duration(r.Total * float64(time.Second))), End: r.Done, By: "disaster", Goal: r.Goal, Machine: m,
		Isolation: core.Isolation{Network: "open", ProdWrite: "unknown"}, Data: core.DataSize{Files: r.Files.Total, Bytes: r.Bytes, Rows: r.Rows}, Missing: r.Missing,
		Seconds: core.Seconds{Fetch: r.Fetch, Replay: r.Replay, Compare: r.Compare, Total: r.Total}, Result: core.ResPartial}
	bad := len(r.Missing) > 0
	if r.DB != nil {
		d.Kind, d.DB, d.Data.Files = "db", r.DB, 0
		bad = bad || r.DB.Mismatch > 0
	} else {
		d.Files = &r.Files
		bad = bad || r.Files.Mismatch+r.Files.Missing > 0
	}
	if bad {
		d.Result = core.ResMismatch
	} else if r.OK {
		d.Result = core.ResOK
	}
	if r.Fetch > 0 && d.Result != core.ResMismatch { // 받지도 못했으면 쓸 수 있는 것이 아니다. 다르게 나온 것도 그렇다
		l.Ready = r.Done
	}
	l.Drill = &d
	return l
}

// Run 은 항목을 순위대로 하나씩 되살리고 견준다. 하나가 안 돼도 나머지를 계속한다.
func Run(ctx context.Context, o Options) (out []Result, err error) {
	if o.Say == nil {
		o.Say = func(string) {}
	}
	into, err := engine.NewEmptyDir(o.Into)
	if err != nil {
		return nil, err
	}
	o.Say("종이에 적힌 곳을 엽니다")
	opened, past := time.Time{}, ""
	if repo := o.Paper.Store.Repo(); repo.S3() {
		if opened, past, err = when(ctx, repo, o); err != nil {
			return nil, err
		}
	}
	x, err := o.Engine.Open(ctx, o.Paper.Store.Repo(), o.Paper.Secrets(), engine.OpenOpts{ReadOnly: true, At: opened})
	if err != nil {
		if past != "" {
			err = fmt.Errorf("%w\n%s. --before로 다른 시각을 적어 보세요", err, past)
		}
		return nil, err
	}
	defer x.Close()
	all, err := x.List(ctx)
	if err != nil {
		return nil, err
	}
	// 시계가 앞으로 갔을 때 뜬 사본은 언제나 가장 새 것처럼 보인다. 지금보다 뒤의 사본은 다른 것이 없을 때만 쓴다
	limit := time.Now().Add(5 * time.Minute)
	truth := drill.Truths(all)
	last := map[string]engine.Snapshot{}
	better := func(s, than engine.Snapshot) bool {
		if than.ID == "" {
			return true
		}
		if x, y := truth[s.ID] != "", truth[than.ID] != ""; x != y {
			return x
		}
		if x, y := s.Start.After(limit), than.Start.After(limit); x != y {
			return y
		}
		return !s.Start.Before(than.Start)
	}
	passed := map[string][]string{} // 쓰지 않고 지나친 더 새 사본
	var folders []engine.Snapshot
	for _, s := range all {
		id := s.Tags["item"]
		if !core.ValidID(id) || s.Tags["kind"] != "folder" && s.Tags["kind"] != "base" || s.Tags["kind"] == "base" && !o.At.IsZero() && !s.DBAt().Before(o.At) || o.Item != "" && o.Item != id || !o.Before.IsZero() && s.Start.After(o.Before) {
			continue
		}
		if folders = append(folders, s); better(s, last[id]) {
			last[id] = s
		}
	}
	for _, s := range folders {
		id := s.Tags["item"]
		if s.Start.After(last[id].Start) {
			why := "끝까지 저장되지 않아"
			if truth[s.ID] != "" {
				why = "지금보다 뒤의 시각이 적혀 있어"
			}
			passed[id] = append(passed[id], fmt.Sprintf("더 새 사본(%s)은 %s 쓰지 않았습니다", core.Stamp(s.Start), why))
		}
	}
	if len(last) == 0 && !o.At.IsZero() {
		return nil, errors.New("그 시각보다 앞서 뜬 DB 전체 사본이 없습니다. 더 늦은 시각을 고르거나 --at을 빼 보세요")
	}
	if len(last) == 0 {
		return nil, errors.New("되살릴 사본이 없습니다")
	}
	notes := filepath.Join(into.Path(), "노아-기록")
	if err := os.Mkdir(notes, 0o700); err != nil {
		return nil, err
	}
	// 종이를 만든 뒤에 더한 항목도 있을 수 있다. 저장소에 있는 것을 모두 되살린다
	info := map[string]core.Item{}
	var newest core.Target // 가장 나중에 적은 설정. 여기에 있는데 사본이 없는 항목도 말해야 한다
	var newestAt time.Time
	lost := map[string]error{} // 기록표를 꺼내지 못한 항목. 견주지는 못해도 되살리기는 한다
	var ids []string
	for id, s := range last {
		ids = append(ids, id)
		if truth[s.ID] == "" { // 온전한 사본이 하나도 없을 때만 여기에 온다. 없는 것보다는 낫다
			lost[id] = errors.New("백업이 끝까지 되지 않은 사본입니다")
			continue
		}
		d, err := engine.NewEmptyDir(filepath.Join(notes, id))
		if err == nil {
			_, err = x.Restore(ctx, truth[s.ID], "", d, nil)
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			lost[id] = err
			continue
		}
		if t, err := readTarget(filepath.Join(d.Path(), drill.TargetName)); err == nil {
			for _, it := range t.Items {
				if it.ID == id {
					info[id] = it
				}
			}
			if s.Start.After(newestAt) {
				newest, newestAt = t, s.Start
			}
		}
	}
	slices.SortFunc(ids, func(a, b string) int {
		if d := info[a].Rank - info[b].Rank; d != 0 {
			return d
		}
		return strings.Compare(a, b)
	})
	for _, id := range ids {
		r := Result{Item: id, Name: id, Kind: "folder", Snapshot: last[id].ID, AsOf: last[id].Start}
		if it, ok := info[id]; ok {
			r.Name, r.Goal = it.Label(), it.Goal
		}
		do := func() error { return one(ctx, x, into.Path(), notes, lost[id], &r, o.Say) }
		if s := last[id]; s.Tags["kind"] == "base" {
			r.Kind = "postgres"
			do = func() error { return db(ctx, x, into.Path(), all, s, truth[s.ID], &r, o) }
		}
		t0 := time.Now()
		err := do()
		r.Total, r.Done = time.Since(t0).Seconds(), time.Now().UTC()
		if err != nil {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			r.OK, r.Text = false, "되살리지 못했습니다: "+err.Error()
		}
		if past != "" {
			r.Notes = append(r.Notes, past)
		}
		for _, p := range passed[id] {
			r.OK, r.Text = false, r.Text+". "+p
		}
		out = append(out, r)
	}
	for _, it := range o.Paper.Items { // 종이에 적힌 이름으로도 본다
		if !slices.ContainsFunc(newest.Items, func(x core.Item) bool { return x.ID == it.ID }) {
			newest.Items = append(newest.Items, core.Item{ID: it.ID, Name: it.Name, Kind: it.Kind})
		}
	}
	for _, it := range newest.Items { // 받은 것만 보여 주면 모두 살린 줄 안다
		if _, ok := last[it.ID]; !ok && (o.Item == "" || o.Item == it.ID) {
			out = append(out, Result{Item: it.ID, Name: it.Label(), Kind: it.Kind, Text: "사본이 없습니다. 되살리지 못했습니다"})
		}
	}
	return out, nil
}

// when 은 다른 장소를 어느 때의 모습으로 열지 정한다. 사람이 시각을 적었으면 그때이고, 누가 건드린 흔적이 있으면 그 바로 앞이다.
func when(ctx context.Context, repo engine.Repo, o Options) (at time.Time, why string, err error) {
	if !o.Before.IsZero() {
		if o.Before.After(time.Now()) {
			return at, "", nil
		}
		return o.Before, fmt.Sprintf("저장소를 %s의 모습으로 열었습니다", core.Stamp(o.Before)), nil
	}
	d, err := s3.See(ctx, repo, o.Paper.Secrets())
	switch {
	case ctx.Err() != nil:
		return at, "", ctx.Err()
	case errors.Is(err, engine.ErrUnreachable), errors.Is(err, s3.ErrKey), errors.Is(err, s3.ErrClock):
		return at, "", err
	case err != nil: // 지난 판을 볼 수 없는 열쇠나 저장소일 수 있다. 지금 모습으로라도 연다
		o.Say("누가 저장소를 건드렸는지는 보지 못했습니다: " + err.Error())
		return at, "", nil
	case d.Any():
		why = fmt.Sprintf("누가 저장소를 건드렸습니다(숨긴 것 %d개, 덮은 것 %d개). 그 바로 앞인 %s의 모습으로 열었습니다", d.Hidden, d.Covered, core.Stamp(d.Before))
		o.Say(why)
		return d.Before, why, nil
	}
	return at, "", nil
}

const maxTarget = 16 << 20

func readTarget(p string) (t core.Target, err error) {
	f, err := os.Open(p)
	if err != nil {
		return t, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxTarget))
	if err != nil {
		return t, err
	}
	return core.ParseTarget(b)
}

func one(ctx context.Context, x engine.Session, into, notes string, lost error, r *Result, say func(string)) error {
	r.Path = filepath.Join(into, folderName(r.Name, r.Item))
	d, err := engine.NewEmptyDir(r.Path)
	if err != nil {
		return err
	}
	var t *manifest.Table
	if lost == nil {
		if t, lost = manifest.Read(filepath.Join(notes, r.Item, drill.ManifestName)); lost == nil && t.Head.Item != r.Item {
			lost = errors.New("다른 항목의 기록표입니다")
		}
	}
	if lost == nil {
		r.AsOf = t.Head.AsOf
	}
	say(fmt.Sprintf("%s: %s 사본을 되살립니다", r.Name, core.Stamp(r.AsOf)))
	t0 := time.Now()
	if _, err = x.Restore(ctx, r.Snapshot, "", d, nil); err != nil {
		return err
	}
	r.Fetch = time.Since(t0).Seconds()
	if lost != nil { // 재해가 난 날에 기록표가 깨졌다고 자료까지 못 받으면 안 된다
		r.Text = "되살렸지만 원본 기록표를 읽지 못해 내용이 맞는지 확인하지 못했습니다: " + strings.SplitN(lost.Error(), "\n", 2)[0]
		return nil
	}
	say(r.Name + ": 백업할 때의 기록과 하나씩 견줍니다")
	t1 := time.Now()
	if r.Files, r.Missing, r.Bytes, err = t.Compare(ctx, r.Path); err != nil {
		if ctx.Err() == nil {
			r.Text = "되살렸지만 원본 기록과 견주지 못했습니다: " + err.Error()
			return nil
		}
		return err
	}
	r.Compare = time.Since(t1).Seconds()
	r.OK, r.Text = core.FilesText(r.Files, r.Missing, t.Head.Scope)
	return nil
}

// db 는 DB 하나를 받아 떼어 놓은 칸에서 켜 보고, 원본의 기록과 견준 다음 꺼 둔다.
func db(ctx context.Context, x engine.Session, into string, all []engine.Snapshot, base engine.Snapshot, truth string, r *Result, o Options) error {
	if !o.Before.IsZero() { // 그 뒤에 담긴 것은 쓰지 않는다
		all = slices.DeleteFunc(slices.Clone(all), func(s engine.Snapshot) bool { return s.Start.After(o.Before) })
	}
	log, err := drill.PickLog(all, base, o.At)
	if err != nil {
		return err
	}
	r.Path = filepath.Join(into, folderName(r.Name, r.Item))
	d, err := engine.NewEmptyDir(r.Path)
	if err != nil {
		return err
	}
	if truth == "" {
		return errors.New("백업이 끝까지 되지 않은 사본뿐입니다")
	}
	o.Say(fmt.Sprintf("%s: %s 전체 사본과 %s까지의 변경 기록을 받습니다", r.Name, core.Stamp(base.DBAt()), core.Stamp(log.DBAt())))
	hidden := []string{}
	if p := o.Paper.Store.Path; p != "" {
		hidden = append(hidden, p)
	}
	q, err := dbrescue.Restore(ctx, x, dbrescue.Spec{Host: o.Host, Item: r.Item, Into: d, Truth: truth, Base: base, Log: log, At: o.At, Bin: o.PG, Hidden: hidden,
		Say: func(t string) { o.Say(r.Name + ": " + t) }})
	r.Fetch, r.Replay, r.Compare, r.Rows, r.Bytes, r.DB, r.Notes, r.Missing = q.Fetch, q.Start+q.Replay, q.Compare, q.Rows, base.Bytes, &q.DB, q.Notes, q.Missing
	if err != nil {
		return err
	}
	r.AsOf, r.Start = q.AsOf, q.HowToStart()
	r.OK, r.Text = q.Said(o.At)
	return nil
}

func folderName(name, id string) string {
	s := strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune(`/\:*?"<>|`, r) {
			return '_'
		}
		return r
	}, name)
	if r := []rune(s); len(r) > 60 {
		s = string(r[:60])
	}
	if s = strings.Trim(s, ". "); s == "" || s == id {
		return id
	}
	return s + " " + id[max(0, len(id)-4):]
}
