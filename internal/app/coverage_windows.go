package app

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	win "golang.org/x/sys/windows"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/manifest"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform/windows"
)

// coverage는 설명용이다. 판정은 계속 원본 기록표와 격리 시험으로만 한다.
// 항목마다 마지막 한 건만 남기고, 사본 번호가 다르면 쓰지 않는다.
type coverage struct {
	Snapshot   string       `json:"snapshot"`
	NewFolders core.Problem `json:"new_folders"`
	Excluded   core.Problem `json:"excluded"`
	Locked     core.Problem `json:"locked"`
	Denied     core.Problem `json:"denied"`
	Previous   int64        `json:"previous"`
	Deleted    int64        `json:"deleted"`
}

func samplePath(p *core.Problem, n string) {
	p.Count++
	if len(p.Sample) < 12 {
		p.Sample = append(p.Sample, n)
	}
}

// 이미 열람이 허용된 항목의 이름만 다룬다. 제외한 폴더는 안을 열거하지 않는다.
func (c *coverage) rules(root string, rules []string, may *windows.Reader) {
	if len(rules) == 0 {
		return
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return
	}
	defer dir.Close()
	for _, rule := range rules {
		if !filepath.IsLocal(filepath.FromSlash(rule)) || strings.Contains(rule, ":") {
			continue
		}
		at := ""
		for part := range strings.SplitSeq(rule, "/") {
			at = filepath.Join(at, part)
			st, err := dir.Lstat(at)
			if err != nil || st.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
				break
			}
			if may != nil {
				if ok, e := may.Can(filepath.Join(root, at)); !ok || e != nil {
					break
				}
			}
			if filepath.ToSlash(at) == rule {
				samplePath(&c.Excluded, rule)
				break
			}
			if !st.IsDir() {
				break
			}
		}
	}
}

// 메타데이터가 그대로면 해시와 엔진이 모두 이전 내용을 쓸 수 있다.
// 붙잡지 못한 디스크에서는 지금도 열 수 있는지 확인한다.
func (c *coverage) access(root string, t *manifest.Table, hidden []string, live bool) {
	denied := make(map[string]bool, len(hidden))
	for _, n := range hidden {
		denied[n] = true
		samplePath(&c.Denied, n)
	}
	for i := range t.Entries {
		e := &t.Entries[i]
		n := manifest.Name(*e)
		if denied[n] || e.Type != "f" || e.Why != manifest.WhyUnreadable && (!live || e.Why != "") {
			continue
		}
		p, err := win.UTF16PtrFromString(filepath.Join(root, filepath.FromSlash(n)))
		if err != nil {
			continue
		}
		h, err := win.CreateFile(p, win.FILE_READ_DATA, win.FILE_SHARE_READ|win.FILE_SHARE_WRITE|win.FILE_SHARE_DELETE, nil, win.OPEN_EXISTING, win.FILE_FLAG_OPEN_REPARSE_POINT, 0)
		if err == nil {
			win.CloseHandle(h)
			continue
		}
		switch {
		case errors.Is(err, win.ERROR_SHARING_VIOLATION), errors.Is(err, win.ERROR_LOCK_VIOLATION):
			samplePath(&c.Locked, n)
		case errors.Is(err, win.ERROR_ACCESS_DENIED):
			samplePath(&c.Denied, n)
		default:
			// 긴 경로처럼 이 보조 검사만 실패한 경우에는 엔진과 기록표의 판정을 쓴다.
			continue
		}
		e.Hash, e.Why, e.Vol = "", manifest.WhyUnreadable, false
	}
}

func (c *coverage) changes(prev, next *manifest.Table) {
	if prev == nil || !strings.EqualFold(prev.Head.Scope.Path, next.Head.Scope.Path) {
		return
	}
	c.Previous = prev.Files()
	// 두 기록표의 이름은 정렬되어 있다. 대형 자료에서도 세 번째 색인을 만들지 않는다.
	old := prev.Entries
	lost := func(e manifest.Entry) {
		if e.Type != "f" || e.Why != "" {
			return
		}
		name := manifest.Name(e)
		if !slices.ContainsFunc(next.Head.Scope.Exclude, func(x string) bool { return name == x || strings.HasPrefix(name, x+"/") }) {
			c.Deleted++
		}
	}
	for _, e := range next.Entries {
		n := manifest.Name(e)
		for len(old) > 0 && manifest.Name(old[0]) < n {
			lost(old[0])
			old = old[1:]
		}
		found := len(old) > 0 && manifest.Name(old[0]) == n
		if e.Type == "d" && e.Why == "" && (!found || old[0].Type != "d") {
			samplePath(&c.NewFolders, n)
		}
		if found {
			if e.Type != "f" {
				lost(old[0])
			}
			old = old[1:]
		}
	}
	for _, e := range old {
		lost(e)
	}
}

func (a *App) coveragePath(item string) string { return a.path("coverage-" + digest(item) + ".json") }

type folderStatus struct {
	*coverage
	Last *core.Run `json:"last,omitempty"`
	Good time.Time `json:"good,omitzero"`
}

func (a *App) coverageOf(s State) map[string]*folderStatus {
	out := map[string]*folderStatus{}
	if s.Broken {
		return out
	}
	for _, it := range s.Target.Items {
		if it.Kind == "folder" {
			out[it.ID] = &folderStatus{}
		}
	}
	for _, e := range a.Evidence() {
		r := e.Run
		if r == nil || r.Job != "backup" {
			continue
		}
		f := out[r.Item]
		if f == nil {
			continue
		}
		f.Last = r
		if r.Result == core.ResOK && r.Snapshot != "" && len(r.Problems) == 0 && !r.SuddenChange {
			f.Good = r.AsOf
		}
	}
	for id, f := range out {
		if f.Last == nil || f.Last.Snapshot == "" {
			continue
		}
		var c coverage
		if b, err := os.ReadFile(a.coveragePath(id)); err == nil && json.Unmarshal(b, &c) == nil && c.Snapshot == f.Last.Snapshot {
			f.coverage = &c
		}
	}
	return out
}
