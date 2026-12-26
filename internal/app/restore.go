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
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/drill"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/manifest"
)

// Copy 는 화면에 보일 사본 하나다.
type Copy struct {
	ID     string    `json:"id"`
	AsOf   time.Time `json:"as_of"`
	Files  int64     `json:"files"`
	Bytes  int64     `json:"bytes"`
	Sudden bool      `json:"sudden,omitempty"` // 갑자기 많이 바뀐 날
	Tested time.Time `json:"tested,omitzero"`  // 이 사본을 되살려 본 날
	Result string    `json:"result,omitempty"` // 그때의 판정
}

func (a *App) open(ctx context.Context, store string) (engine.Session, core.Store, error) {
	s, err := a.store(store)
	if err != nil {
		return nil, s, err
	}
	sec, err := a.secrets(s)
	if err != nil {
		return nil, s, err
	}
	x, err := a.eng.Open(ctx, repoOf(s), sec, engine.OpenOpts{ReadOnly: true})
	return x, s, err
}

// Copies 는 저장소에 정말 있는 사본들이다. 가장 새 것이 앞이다.
func (a *App) Copies(ctx context.Context, item, store string) (out []Copy, err error) {
	it, err := a.item(item)
	if err != nil {
		return nil, err
	}
	x, s, err := a.open(ctx, store)
	if err != nil {
		return nil, err
	}
	defer x.Close()
	all, err := x.List(ctx)
	if err != nil {
		return nil, err
	}
	truth := map[string]bool{}
	for _, q := range all {
		if f := q.Tags["for"]; f != "" {
			truth[f] = true
		}
	}
	evs := a.Evidence()
	for _, q := range all {
		if q.Tags["item"] != it.ID || q.Tags["kind"] == "records" || !truth[q.ID] {
			continue
		}
		c := Copy{ID: q.ID, AsOf: q.Start, Files: q.Files, Bytes: q.Bytes}
		for _, e := range evs {
			if r := e.Run; r != nil && r.Snapshot == q.ID && r.Job == "backup" {
				c.AsOf, c.Files, c.Bytes, c.Sudden = r.AsOf, r.Files, r.Bytes, r.SuddenChange
			}
			if d := e.Drill; d != nil && d.From.Snapshot == q.ID && d.From.Store == s.ID {
				c.Tested, c.Result = d.End, string(core.Proven)
				if t := core.Truth(*d); len(t) > 0 {
					c.Result = string(t[0].State)
				}
			}
		}
		out = append(out, c)
	}
	slices.SortFunc(out, func(x, y Copy) int { return y.AsOf.Compare(x.AsOf) })
	return
}

// File 은 사본 안의 파일이나 폴더 하나다.
type File struct {
	Name string    `json:"name"`
	Dir  bool      `json:"dir,omitempty"`
	Size int64     `json:"size"`
	Mod  time.Time `json:"mod,omitzero"`
	Why  string    `json:"why,omitempty"`
}

func (a *App) table(ctx context.Context, item, store, snap string) (*manifest.Table, error) {
	if snap == "" || strings.ContainsAny(snap, `/\.`) {
		return nil, errors.New("사본을 고르세요")
	}
	if t, err := manifest.Read(a.manifest(snap)); err == nil {
		if t.Head.Item != item {
			return nil, errors.New("다른 항목의 사본입니다")
		}
		return t, nil
	}
	x, _, err := a.open(ctx, store) // 이 컴퓨터에 기록표가 없으면 저장소에서 가져온다
	if err != nil {
		return nil, err
	}
	defer x.Close()
	all, err := x.List(ctx)
	if err != nil {
		return nil, err
	}
	for _, q := range all {
		if q.Tags["for"] != snap || q.Tags["item"] != item {
			continue
		}
		d, err := os.MkdirTemp(a.path("tmp"), "truth-")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(d)
		into, err := engine.NewEmptyDir(filepath.Join(d, "r"))
		if err != nil {
			return nil, err
		}
		if _, err := x.Restore(ctx, q.ID, "", into, nil); err != nil {
			return nil, err
		}
		return manifest.Read(filepath.Join(into.Path(), drill.ManifestName))
	}
	return nil, errors.New("이 사본의 기록표가 없습니다")
}

const maxListed = 2000

// Files 는 사본 안의 폴더 하나를 펼친다.
func (a *App) Files(ctx context.Context, item, store, snap, dir string) (out []File, more int, err error) {
	t, err := a.table(ctx, item, store, snap)
	if err != nil {
		return nil, 0, err
	}
	dir = strings.Trim(dir, "/")
	for _, e := range t.Entries {
		if at := path.Dir(e.Path); at == dir || dir == "" && at == "." {
			f := File{Name: path.Base(e.Path), Dir: e.Type == "d", Size: e.Size, Why: e.Why}
			if e.Mod != 0 {
				f.Mod = time.Unix(0, e.Mod).UTC()
			}
			out = append(out, f)
		}
	}
	slices.SortFunc(out, func(x, y File) int {
		if x.Dir != y.Dir {
			if x.Dir {
				return -1
			}
			return 1
		}
		return strings.Compare(x.Name, y.Name)
	})
	if len(out) > maxListed {
		more, out = len(out)-maxListed, out[:maxListed]
	}
	return
}

// Restored 는 되살린 결과다. 어디에 두었고, 원본 기록과 견줘 어땠는지.
type Restored struct {
	Path     string           `json:"path"`
	Snapshot string           `json:"snapshot"`
	AsOf     time.Time        `json:"as_of"`
	Files    core.FileCompare `json:"files"`
	Missing  []string         `json:"missing,omitempty"`
	Seconds  float64          `json:"seconds"`
}

// Restore 는 사본(또는 그 안의 폴더나 파일 하나)을 새 폴더에 되살린다. 어디에 덮을지 고르는 칸은 없다.
// parent는 새 폴더를 만들 윗폴더다. 비우면 사용자의 홈 폴더다.
func (a *App) Restore(item, store, snap, sub, parent string) *Job {
	return a.enqueue(&Job{Kind: "restore", Item: item, Store: store, do: func(ctx context.Context, j *Job) (any, error) {
		it, err := a.item(item)
		if err != nil {
			return nil, err
		}
		t, err := a.table(ctx, item, store, snap)
		if err != nil {
			return nil, err
		}
		if sub = strings.Trim(filepath.ToSlash(sub), "/"); sub != "" {
			if t, _, err = t.Under(sub); err != nil {
				return nil, err
			}
		}
		if parent == "" {
			if parent, err = os.UserHomeDir(); err != nil {
				return nil, err
			}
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
		if _, err := x.Restore(ctx, snap, sub, into, a.progress(j, t.Head.Bytes)); err != nil {
			return Restored{Path: into.Path()}, err
		}
		a.step(j, "원본 기록과 견줍니다")
		c, miss, _, err := t.Compare(ctx, into.Path())
		if err != nil {
			return Restored{Path: into.Path()}, err
		}
		r := Restored{into.Path(), snap, t.Head.AsOf, c, miss, time.Since(t0).Seconds()}
		if c.Missing+c.Mismatch > 0 {
			return r, fmt.Errorf("되살렸지만 원본 기록과 다른 파일이 %d개 있습니다", c.Missing+c.Mismatch)
		}
		return r, nil
	}})
}

// freshDir 은 "이름 (12월 24일 03시 05분 사본)" 폴더를 새로 만든다. 같은 이름이 있으면 번호를 붙인다. 지키는 폴더와 저장소 안에는 만들지 않는다.
func (a *App) freshDir(parent, label string, asOf time.Time) (engine.EmptyDir, error) {
	p, err := real(parent)
	if err != nil {
		return engine.EmptyDir{}, err
	}
	if st, err := os.Stat(p); err != nil || !st.IsDir() {
		return engine.EmptyDir{}, fmt.Errorf("폴더를 찾을 수 없습니다: %s", parent)
	}
	t := a.Target()
	home, _ := real(a.o.Dir)
	bad := []string{home}
	for _, s := range t.Stores {
		if s.Kind == "folder" {
			bad = append(bad, s.Path)
		}
	}
	for _, it := range t.Items {
		if it.Scope.Path != "" {
			bad = append(bad, it.Scope.Path)
		}
	}
	for _, b := range bad {
		if inside(p, b) {
			return engine.EmptyDir{}, fmt.Errorf("지키고 있는 폴더와 보관하는 곳 안에는 되살리지 않습니다. 다른 곳을 고르세요: %s", b)
		}
	}
	label = strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune(`/\:*?"<>|`, r) {
			return '_'
		}
		return r
	}, label)
	if r := []rune(label); len(r) > 60 {
		label = string(r[:60])
	}
	name := fmt.Sprintf("%s (%s %s 사본)", strings.TrimLeft(label, ". "), core.Day(asOf), asOf.In(core.KST).Format("15시 04분"))
	for n := 1; n < 1000; n++ {
		full := filepath.Join(p, name)
		if n > 1 {
			full = fmt.Sprintf("%s %d", full, n)
		}
		if err := os.Mkdir(full, 0o700); err == nil {
			return engine.NewEmptyDir(full)
		} else if !errors.Is(err, os.ErrExist) {
			return engine.EmptyDir{}, err
		}
	}
	return engine.EmptyDir{}, errors.New("되살릴 폴더를 만들지 못했습니다")
}
