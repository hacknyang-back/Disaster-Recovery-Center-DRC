// Package rescue 는 새 컴퓨터에서 복구 종이의 값만으로 되살린다. 노아의 옛 설정도, 기록도, 켜져 있는 일꾼도 쓰지 않는다.
// 빈 폴더에만 쓴다. 원래 자리로 옮기는 일은 사람이 한다.
package rescue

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
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/manifest"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/paper"
)

type Options struct {
	Paper  paper.Paper
	Engine engine.Engine
	Into   string            // 없는 폴더이거나 빈 폴더
	Item   string            // 비우면 모두
	Before time.Time         // 이 시각까지의 사본만. 공격을 받았으면 그 전으로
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
	x, err := o.Engine.Open(ctx, o.Paper.Store.Repo(), o.Paper.Secrets(), engine.OpenOpts{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer x.Close()
	all, err := x.List(ctx)
	if err != nil {
		return nil, err
	}
	truth := map[string]string{}
	for _, s := range all {
		if f := s.Tags["for"]; f != "" {
			truth[f] = s.ID
		}
	}
	last := map[string]engine.Snapshot{}
	for _, s := range all { // 오래된 것부터 온다
		id := s.Tags["item"]
		if !core.ValidID(id) || s.Tags["kind"] != "folder" || truth[s.ID] == "" || o.Item != "" && o.Item != id || !o.Before.IsZero() && s.Start.After(o.Before) {
			continue
		}
		last[id] = s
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
	var ids []string
	for id, s := range last {
		ids = append(ids, id)
		d, err := engine.NewEmptyDir(filepath.Join(notes, id))
		if err == nil {
			_, err = x.Restore(ctx, truth[s.ID], "", d, nil)
		}
		if err != nil {
			return nil, fmt.Errorf("원본 기록표를 꺼내지 못했습니다: %w", err)
		}
		if b, err := os.ReadFile(filepath.Join(d.Path(), drill.TargetName)); err == nil {
			if t, err := core.ParseTarget(b); err == nil {
				for _, it := range t.Items {
					if it.ID == id {
						info[id] = it
					}
				}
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
			r.Name = it.Label()
		}
		if err := one(ctx, x, into.Path(), notes, &r, o.Say); err != nil {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			r.OK, r.Text = false, "되살리지 못했습니다: "+err.Error()
		}
		out = append(out, r)
	}
	return out, nil
}

func one(ctx context.Context, x engine.Session, into, notes string, r *Result, say func(string)) error {
	r.Path = filepath.Join(into, folderName(r.Name, r.Item))
	d, err := engine.NewEmptyDir(r.Path)
	if err != nil {
		return err
	}
	t, err := manifest.Read(filepath.Join(notes, r.Item, drill.ManifestName))
	if err != nil {
		return err
	}
	if t.Head.Item != r.Item {
		return errors.New("다른 항목의 기록표입니다")
	}
	r.AsOf = t.Head.AsOf
	say(fmt.Sprintf("%s: %s 사본을 되살립니다", r.Name, core.Stamp(r.AsOf)))
	t0 := time.Now()
	if _, err = x.Restore(ctx, r.Snapshot, "", d, nil); err != nil {
		return err
	}
	r.Fetch = time.Since(t0).Seconds()
	say(r.Name + ": 백업할 때의 기록과 하나씩 견줍니다")
	t1 := time.Now()
	if r.Files, r.Missing, r.Bytes, err = t.Compare(ctx, r.Path); err != nil {
		return err
	}
	r.Compare = time.Since(t1).Seconds()
	f := r.Files
	switch n := f.SizeOnly + f.Changing + f.Unreadable + f.Special + f.Extra; {
	case f.Mismatch+f.Missing > 0 || len(r.Missing) > 0:
		r.Text = fmt.Sprintf("원본 기록과 다릅니다: 내용이 다른 파일 %d개, 없는 파일 %d개, 꼭 있어야 하는데 없는 것 %d개", f.Mismatch, f.Missing, len(r.Missing))
	case f.HashEqual == 0:
		r.Text = "내용까지 비교한 파일이 하나도 없습니다"
	case n > 0:
		r.Text = fmt.Sprintf("파일 %d개는 내용이 같습니다. %d개는 비교하지 못했습니다", f.HashEqual, n)
	default:
		r.OK, r.Text = true, fmt.Sprintf("파일 %d개의 내용이 백업할 때와 모두 같습니다", f.HashEqual)
	}
	if f.Volatile > 0 {
		r.Text += fmt.Sprintf(" (늘 바뀌는 파일로 미리 정해 둔 %d개는 비교하지 않음)", f.Volatile)
	}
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
