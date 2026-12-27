// Package fake 는 시험용 엔진이다. 자료를 정해진 모양의 폴더에 그대로 두고, 오류를 일부러 낸다.
package fake

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
)

type Engine struct{ Unreachable bool }

func (Engine) Info(context.Context) (engine.Info, error) {
	return engine.Info{Name: "fake", Version: "1"}, nil
}

type head struct{ Pass string }
type entry struct {
	Path, Type, Hash, Link string
	Mode                   uint32
	Mod                    int64
}
type snap struct {
	engine.Snapshot
	Entries []entry
}

func passHash(p string) string { h := sha256.Sum256([]byte(p)); return hex.EncodeToString(h[:]) }

func (e Engine) Create(_ context.Context, r engine.Repo, s engine.Secrets) error {
	if _, err := os.Stat(filepath.Join(r.Path, "head")); err == nil {
		return engine.ErrRepoExists
	}
	for _, d := range []string{"data", "snap"} {
		if err := os.MkdirAll(filepath.Join(r.Path, d), 0o700); err != nil {
			return err
		}
	}
	b, _ := json.Marshal(head{passHash(s.Password.Reveal())})
	return os.WriteFile(filepath.Join(r.Path, "head"), b, 0o600)
}

func (e Engine) Open(_ context.Context, r engine.Repo, s engine.Secrets, o engine.OpenOpts) (engine.Session, error) {
	if e.Unreachable || r.S3() {
		return nil, engine.ErrUnreachable
	}
	b, err := os.ReadFile(filepath.Join(r.Path, "head"))
	if errors.Is(err, fs.ErrNotExist) {
		if _, err := os.Stat(r.Path); err != nil {
			return nil, engine.ErrUnreachable
		}
		return nil, engine.ErrNoRepo
	}
	var h head
	if json.Unmarshal(b, &h) != nil {
		return nil, engine.ErrCorrupt
	}
	if h.Pass != passHash(s.Password.Reveal()) {
		return nil, engine.ErrWrongPassword
	}
	return &session{r.Path, o.ReadOnly}, nil
}

type session struct {
	dir string
	ro  bool
}

func (x *session) Backup(ctx context.Context, b engine.BackupSpec, _ engine.Progress) (engine.Snapshot, error) {
	s := snap{Snapshot: engine.Snapshot{RecordAs: b.RecordAs, Tags: b.Tags, Start: time.Now().UTC()}}
	err := filepath.WalkDir(b.ReadFrom, func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		rel, _ := filepath.Rel(b.ReadFrom, p)
		if slices.Contains(b.Exclude, filepath.ToSlash(rel)) {
			s.Excluded++
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if err != nil {
			s.Failed++
			return nil
		}
		i, err := d.Info()
		if err != nil {
			s.Failed++
			return nil
		}
		en := entry{Path: filepath.ToSlash(rel), Mode: uint32(i.Mode().Perm()), Mod: i.ModTime().UnixNano()}
		switch {
		case d.IsDir():
			en.Type = "d"
		case d.Type()&fs.ModeSymlink != 0:
			en.Type = "l"
			en.Link, _ = os.Readlink(p)
		case d.Type().IsRegular():
			en.Type = "f"
			data, err := os.ReadFile(p)
			if err != nil {
				s.Failed++
				return nil
			}
			h := sha256.Sum256(data)
			en.Hash = hex.EncodeToString(h[:])
			to := filepath.Join(x.dir, "data", en.Hash)
			if _, err := os.Stat(to); err != nil {
				if err := os.WriteFile(to, data, 0o600); err != nil {
					return err
				}
			}
			s.Files++
			s.Bytes += int64(len(data))
		default:
			return nil
		}
		s.Entries = append(s.Entries, en)
		return nil
	})
	if err != nil {
		return engine.Snapshot{}, err
	}
	s.End = time.Now().UTC()
	h := sha256.Sum256([]byte(fmt.Sprint(s.Start.UnixNano(), b.RecordAs)))
	s.ID = hex.EncodeToString(h[:16])
	j, _ := json.Marshal(s)
	if err := os.WriteFile(filepath.Join(x.dir, "snap", s.ID), j, 0o600); err != nil {
		return engine.Snapshot{}, err
	}
	if s.Failed > 0 {
		return s.Snapshot, engine.ErrPartial
	}
	return s.Snapshot, nil
}

func (x *session) load(id string) (s snap, err error) {
	if strings.ContainsAny(id, `/\.`) {
		return s, engine.ErrUnknown
	}
	b, err := os.ReadFile(filepath.Join(x.dir, "snap", id))
	if err != nil || json.Unmarshal(b, &s) != nil {
		return s, engine.ErrCorrupt
	}
	return s, nil
}

func (x *session) List(context.Context) (out []engine.Snapshot, err error) {
	ents, err := os.ReadDir(filepath.Join(x.dir, "snap"))
	for _, e := range ents {
		s, err := x.load(e.Name())
		if err != nil {
			return nil, err
		}
		out = append(out, s.Snapshot)
	}
	slices.SortFunc(out, func(a, b engine.Snapshot) int { return a.Start.Compare(b.Start) })
	return
}

func (x *session) Restore(_ context.Context, id, sub string, into engine.EmptyDir, _ engine.Progress) (engine.RestoreStats, error) {
	var st engine.RestoreStats
	if sub != "" && !filepath.IsLocal(filepath.FromSlash(sub)) {
		return st, errors.New("사본 밖을 가리키는 경로입니다")
	}
	if err := into.Recheck(); err != nil {
		return st, err
	}
	s, err := x.load(id)
	if err != nil {
		return st, err
	}
	type fix struct {
		p string
		e entry
	}
	var dirs []fix
	for _, e := range s.Entries {
		rel := e.Path
		if sub != "" {
			if rel != sub && !strings.HasPrefix(rel, sub+"/") {
				continue
			}
			rel = strings.TrimPrefix(strings.TrimPrefix(rel, sub), "/")
		}
		if rel == "" && e.Type != "d" {
			rel = filepath.Base(sub)
		}
		if rel != "" && rel != "." && !filepath.IsLocal(rel) {
			return st, engine.ErrCorrupt
		}
		p := filepath.Join(into.Path(), filepath.FromSlash(rel))
		switch e.Type {
		case "d":
			if err := os.MkdirAll(p, 0o700); err != nil {
				return st, err
			}
			dirs = append(dirs, fix{p, e})
		case "l":
			if err := os.Symlink(e.Link, p); err != nil {
				return st, err
			}
		case "f":
			data, err := os.ReadFile(filepath.Join(x.dir, "data", e.Hash))
			if h := sha256.Sum256(data); err != nil || hex.EncodeToString(h[:]) != e.Hash {
				return st, engine.ErrCorrupt
			}
			if err := os.WriteFile(p, data, fs.FileMode(e.Mode)); err != nil {
				return st, err
			}
			_ = os.Chmod(p, fs.FileMode(e.Mode))
			_ = os.Chtimes(p, time.Time{}, time.Unix(0, e.Mod))
			st.Files++
			st.Bytes += int64(len(data))
		}
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		_ = os.Chtimes(dirs[i].p, time.Time{}, time.Unix(0, dirs[i].e.Mod))
		_ = os.Chmod(dirs[i].p, fs.FileMode(dirs[i].e.Mode))
	}
	return st, nil
}

func (x *session) Whole(context.Context, []string) error { return nil }

func (x *session) VerifyPart(_ context.Context, part, of int) (r engine.VerifyResult, err error) {
	ents, err := os.ReadDir(filepath.Join(x.dir, "data"))
	if err != nil {
		return r, engine.ErrUnreachable
	}
	for _, e := range ents {
		n, _ := hex.DecodeString(e.Name()[:2])
		if int(n[0])%of != part {
			continue
		}
		b, _ := os.ReadFile(filepath.Join(x.dir, "data", e.Name()))
		r.Checked++
		if h := sha256.Sum256(b); hex.EncodeToString(h[:]) != e.Name() {
			r.Bad++
		}
	}
	if r.Bad > 0 {
		return r, engine.ErrCorrupt
	}
	return r, nil
}

func (x *session) CopyTo(context.Context, engine.Repo, engine.Secrets, engine.Limits, engine.Progress) (engine.CopyStats, error) {
	return engine.CopyStats{}, engine.ErrUnknown
}

func (x *session) Prune(ctx context.Context, k engine.KeepRule) (st engine.PruneStats, err error) {
	all, err := x.List(ctx)
	for _, id := range engine.Expired(all, k) {
		_ = os.Remove(filepath.Join(x.dir, "snap", id))
		st.Removed++
	}
	return st, err
}

func (x *session) Close() error { return nil }
