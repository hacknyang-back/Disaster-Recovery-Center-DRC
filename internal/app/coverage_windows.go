package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	win "golang.org/x/sys/windows"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/manifest"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform/windows"
)

// coverage는 설명용이다. 판정은 계속 원본 기록표와 격리 시험으로만 한다.
// 항목마다 마지막 한 건만 남기고, 사본 번호가 다르면 쓰지 않는다.
type coverage struct {
	Snapshot      string       `json:"snapshot"`
	NewFolders    core.Problem `json:"new_folders"`
	Excluded      core.Problem `json:"excluded"`
	Locked        core.Problem `json:"locked"`
	Denied        core.Problem `json:"denied"`
	PreviousBytes int64        `json:"previous_bytes"`
	Previous      int64        `json:"previous"`
	Deleted       int64        `json:"deleted"`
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

// 설정한 제외 규칙 밖에서 엔진이 말없이 거른 파일이 있으면 성공으로 세지 않는다.
// 폴더와 링크는 엔진의 일반 파일 집계와 구분한다. 두 수가 같아도 복원 확인은 별개다.
func checkStoredCount(t *manifest.Table, snap engine.Snapshot, r *core.Run) {
	var expected int64
	for _, e := range t.Entries {
		if e.Type == "f" && e.Why == "" && !e.Vol {
			expected++
		}
	}
	missed := max(snap.Failed, expected-snap.Files)
	if missed <= 0 {
		return
	}
	for i, p := range r.Problems {
		if p.Code == core.ProbUnreadable {
			r.Problems[i].Count = max(p.Count, int(missed))
			return
		}
	}
	r.Problems = append(r.Problems, core.Problem{Code: core.ProbUnreadable, Count: int(missed)})
}

func (c *coverage) changes(prev, next *manifest.Table) {
	if prev == nil || !strings.EqualFold(prev.Head.Scope.Path, next.Head.Scope.Path) {
		return
	}
	c.Previous = prev.Files()
	c.PreviousBytes = prev.Head.Bytes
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
	Last       *core.Run `json:"last,omitempty"`
	Good       time.Time `json:"good,omitzero"`
	PriorScope bool      `json:"prior_scope,omitempty"`
	GoodID     string    `json:"good_id,omitempty"`
	Remote     time.Time `json:"remote,omitzero"`
	Sent       time.Time `json:"sent,omitzero"`
	Lag        bool      `json:"lag,omitempty"`
}

func (a *App) coverageOf(s State) map[string]*folderStatus {
	out := map[string]*folderStatus{}
	if s.Broken {
		return out
	}
	scopes := map[string]core.Scope{}
	var office, far string
	for _, store := range s.Target.Stores {
		switch store.Place {
		case core.PlaceOffice:
			office = store.ID
		case core.PlaceFar:
			far = store.ID
		}
	}
	for _, it := range s.Target.Items {
		if it.Kind == "folder" {
			out[it.ID] = &folderStatus{}
			scopes[it.ID] = it.Scope
		}
	}
	eligible := map[string]*core.Run{}
	evs := a.Evidence()
	pending := map[string]bool{}
	for _, e := range evs {
		if e.Check != nil && e.Check.What == "ack" {
			pending[e.Check.Value.Run] = true
		}
	}
	blocked := map[string]bool{}
	for _, e := range evs {
		r := e.Run
		if r != nil && r.Job == "copy" && far != "" && r.Store == far && r.Result == core.ResOK && !r.End.After(s.Now) {
			for _, h := range r.Holds {
				good := eligible[h.Snapshot]
				f := out[h.Item]
				if f != nil && good != nil && good.Item == h.Item && good.AsOf.Equal(h.AsOf) && h.AsOf.After(f.Remote) {
					f.Remote = h.AsOf
					f.Sent = r.End
				}
			}
		}
		if r == nil || r.Job != "backup" || r.Store != office || office == "" {
			continue
		}
		f := out[r.Item]
		if f == nil {
			continue
		}
		f.Last = r
		if r.Scope == nil || !strings.EqualFold(r.Scope.Path, scopes[r.Item].Path) {
			continue
		}
		if r.SuddenChange && !pending[r.ID] {
			blocked[r.Item] = true
		}
		if r.Result == core.ResOK && r.Snapshot != "" && len(r.Problems) == 0 && !r.SuddenChange && !blocked[r.Item] && !r.AsOf.IsZero() && !r.AsOf.After(s.Now) {
			f.Good = r.AsOf
			f.GoodID = r.Snapshot
			f.PriorScope = !r.Scope.Same(scopes[r.Item])
			if !f.PriorScope {
				eligible[r.Snapshot] = r
			}
		}
	}
	for id, f := range out {
		f.Lag = far != "" && f.Good.After(f.Remote)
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

// ACL 원문, 계정 이름이나 별도 스트림 내용은 기록하지 않는다. 정렬된 원본
// 기록표에 있는 상대 경로만 비교한다. 증거가 없거나 읽지 못하면 확인 불가다.
type attributes struct {
	Digest  string `json:"acl,omitempty"`
	Streams int    `json:"streams,omitempty"`
}
type recordedCoverage struct {
	coverage
	Attributes attributes `json:"attributes"`
}

func inspectAttributes(ctx context.Context, root string, t *manifest.Table) attributes {
	var a attributes
	dir, err := os.OpenRoot(root)
	if err != nil {
		return a
	}
	defer dir.Close()
	h := sha256.New()
	for _, e := range t.Entries {
		name := manifest.Name(e)
		if ctx.Err() != nil || e.Why != "" || e.Vol || (e.Type != "f" && e.Type != "d") || !filepath.IsLocal(filepath.FromSlash(name)) {
			return attributes{}
		}
		acl, extra, err := windows.Metadata(dir, filepath.FromSlash(name))
		if err != nil {
			return attributes{}
		}
		h.Write([]byte(name))
		h.Write([]byte{0})
		h.Write(acl[:])
		if extra {
			a.Streams++
		}
	}
	a.Digest = hex.EncodeToString(h.Sum(nil))
	return a
}

func (a *App) checkAttributes(ctx context.Context, item string, r *Restored) {
	if !r.OK || r.Snapshot == "" {
		return
	}
	b, err := os.ReadFile(a.coveragePath(item))
	var stored recordedCoverage
	if err != nil || json.Unmarshal(b, &stored) != nil || stored.Snapshot != r.Snapshot || stored.Attributes.Digest == "" {
		return
	}
	t, err := manifest.Read(a.manifest(r.Snapshot))
	if err != nil || t.Head.Item != item || t.Files() != r.Files.Total || len(t.Head.Scope.Exclude) != 0 {
		return
	}
	observed := inspectAttributes(ctx, r.Path, t)
	if observed.Digest == "" {
		return
	}
	if stored.Attributes.Digest != observed.Digest {
		r.Text += ". 원본과 소유자 또는 접근 권한이 다릅니다"
	} else {
		r.Text += ". 기록한 파일과 하위 폴더의 소유자와 접근 권한이 같습니다"
		if stored.Attributes.Streams == 0 && observed.Streams == 0 {
			r.Quality = "complete"
		}
	}
	if stored.Attributes.Streams > 0 {
		r.Text += fmt.Sprintf(". 추가 데이터 스트림이 있는 원본 항목 %d개", stored.Attributes.Streams)
	}
}

func shrunk(before, after int64) bool { return before >= 1<<20 && after < before/2 }
