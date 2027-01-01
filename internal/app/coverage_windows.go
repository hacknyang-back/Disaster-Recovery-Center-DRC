package app

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/workload"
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
	LongNames     core.Problem `json:"long_names"`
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
func (c *coverage) access(ctx context.Context, root string, t *manifest.Table, hidden []string, live bool) error {
	denied := make(map[string]bool, len(hidden))
	for _, n := range hidden {
		denied[n] = true
		samplePath(&c.Denied, n)
	}
	failures := make([]error, len(t.Entries))
	if err := workload.Parallel(ctx, len(t.Entries), func(_, i int) {
		e := &t.Entries[i]
		n := manifest.Name(*e)
		if denied[n] || e.Type != "f" || e.Why != manifest.WhyUnreadable && (!live || e.Why != "") {
			return
		}
		p, err := win.UTF16PtrFromString(filepath.Join(root, filepath.FromSlash(n)))
		if err != nil {
			return
		}
		opened := workload.Time(ctx, "access_open_ns")
		h, err := win.CreateFile(p, win.FILE_READ_DATA, win.FILE_SHARE_READ|win.FILE_SHARE_WRITE|win.FILE_SHARE_DELETE, nil, win.OPEN_EXISTING, win.FILE_FLAG_OPEN_REPARSE_POINT, 0)
		opened()
		if err == nil {
			defer workload.Time(ctx, "access_close_ns")()
			win.CloseHandle(h)
		}
		failures[i] = err
	}); err != nil {
		return err
	}
	for i, err := range failures {
		if err == nil {
			continue
		}
		e := &t.Entries[i]
		n := manifest.Name(*e)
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
	return nil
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
	for _, e := range next.Entries {
		n := manifest.Name(e)
		if len(n) > 255 && len(n)-strings.LastIndexByte(n, '/')-1 > 255 {
			samplePath(&c.LongNames, n)
		}
	}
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
	Digest                                                               string `json:"acl,omitempty"`
	Streams                                                              int    `json:"streams,omitempty"`
	Owner, Group, DACL, Inheritance, Hidden, Created, Modified, ReadOnly string
	Zones, Hard, Sparse, Encrypted                                       int
	times, modified                                                      []byte
}
type recordedCoverage struct {
	coverage
	Attributes attributes `json:"attributes"`
}

func inspectAttributes(ctx context.Context, root string, t *manifest.Table, progress ...engine.Progress) attributes {
	var a attributes
	dir, err := os.OpenRoot(root)
	if err != nil {
		return a
	}
	defer dir.Close()
	modified, readOnly := sha256.New(), sha256.New()
	h := sha256.New()
	owner, group, dacl, inherit, hidden := sha256.New(), sha256.New(), sha256.New(), sha256.New(), sha256.New()
	// 결과를 기록표 순서대로 합쳐 병렬 실행에도 같은 비교값을 남긴다.
	var readers [4]windows.Inspector
	type observation struct {
		m  windows.Properties
		ok bool
	}
	var block [256]observation
	for start := 0; start < len(t.Entries); start += len(block) {
		entries := t.Entries[start:min(start+len(block), len(t.Entries))]
		if err := workload.Parallel(ctx, len(entries), func(w, i int) {
			e := entries[i]
			name := filepath.FromSlash(manifest.Name(e))
			block[i].ok = false
			if e.Why != "" || e.Vol || (e.Type != "f" && e.Type != "d") || !filepath.IsLocal(name) {
				return
			}
			m, err := readers[w].Read(ctx, dir, name)
			block[i] = observation{m, err == nil}
		}); err != nil {
			return attributes{}
		}
		if len(progress) > 0 && progress[0] != nil {
			progress[0](int64(start+len(entries)), int64(len(t.Entries)))
		}
		for i, e := range entries {
			if !block[i].ok {
				return attributes{}
			}
			m := block[i].m
			name := manifest.Name(e)
			h.Write([]byte(name))
			h.Write([]byte{0})
			h.Write(m.ACL[:])
			owner.Write(m.Owner[:])
			group.Write(m.Group[:])
			dacl.Write(m.Access[:])
			inherit.Write(m.Inherited[:])
			a.modified = binary.LittleEndian.AppendUint64(a.modified, uint64(m.Modified))
			modified.Write(a.modified[len(a.modified)-8:])
			if m.ReadOnly {
				readOnly.Write([]byte{1})
			} else {
				readOnly.Write([]byte{0})
			}
			if m.Hidden {
				hidden.Write([]byte{1})
			} else {
				hidden.Write([]byte{0})
			}
			if e.Type == "f" {
				a.times = binary.LittleEndian.AppendUint64(a.times, uint64(m.Created))
			}
			if m.Hard {
				a.Hard++
			}
			if m.Sparse {
				a.Sparse++
			}
			if m.Encrypted {
				a.Encrypted++
			}
			if m.Zone {
				a.Zones++
			}
			if m.Extra {
				a.Streams++
			}
		}
	}
	a.Digest = hex.EncodeToString(h.Sum(nil))
	a.Owner = hex.EncodeToString(owner.Sum(nil))
	a.Group = hex.EncodeToString(group.Sum(nil))
	a.DACL = hex.EncodeToString(dacl.Sum(nil))
	a.Inheritance = hex.EncodeToString(inherit.Sum(nil))
	a.Modified = hex.EncodeToString(modified.Sum(nil))
	a.ReadOnly = hex.EncodeToString(readOnly.Sum(nil))
	a.Hidden = hex.EncodeToString(hidden.Sum(nil))
	a.Created = fmt.Sprintf("%x", sha256.Sum256(a.times))
	return a
}

func (a *App) checkAttributes(ctx context.Context, item string, r *Restored) {
	if r.subset || !r.OK || r.Snapshot == "" {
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
	original := stored.Attributes
	if original.Created == "" || original.Owner == "" || original.Group == "" || original.DACL == "" || original.Inheritance == "" || original.Modified == "" || original.Hidden == "" || original.ReadOnly == "" {
		r.Text += ". 예전 사본이라 생성 시각과 숨김 속성을 확인할 수 없습니다"
		return
	}
	for _, v := range []struct{ key, was, got string }{
		{"소유자", original.Owner, observed.Owner}, {"그룹", original.Group, observed.Group}, {"접근 권한(DACL)", original.DACL, observed.DACL}, {"상속 권한", original.Inheritance, observed.Inheritance}, {"파일 생성 시각", original.Created, observed.Created}, {"수정 시각", original.Modified, observed.Modified}, {"읽기 전용", original.ReadOnly, observed.ReadOnly}, {"숨김", original.Hidden, observed.Hidden},
	} {
		if v.was != v.got {
			r.Text += ". " + v.key + " 다름"
		} else {
			r.Text += ". " + v.key + " 일치"
		}
	}
	if original.Zones > 0 {
		r.Text += fmt.Sprintf(". 인터넷 출처 표시 %d개가 없어질 수 있습니다. 열기 전에 파일을 검사하세요", original.Zones)
	}
	if original.Hard+original.Sparse+original.Encrypted > 0 {
		r.Text += fmt.Sprintf(". 하드 링크 %d개, 희소 파일 %d개, 암호화 파일 %d개는 원래 형식을 보장하지 않습니다", original.Hard, original.Sparse, original.Encrypted)
	}
	if stored.Attributes.Digest != observed.Digest {
		r.Text += ". 원본과 소유자 또는 접근 권한이 다릅니다"
	} else {
		r.Text += ". 기록한 파일과 하위 폴더의 소유자와 접근 권한이 같습니다"
		if stored.Attributes.Streams == 0 && observed.Streams == 0 && original.Created == observed.Created && original.Hidden == observed.Hidden && original.ReadOnly == observed.ReadOnly && original.Modified == observed.Modified && original.Hard+original.Sparse+original.Encrypted+observed.Hard+observed.Sparse+observed.Encrypted == 0 {
			r.Quality = "complete"
		}
	}
	if stored.Attributes.Streams > 0 {
		r.Text += fmt.Sprintf(". 추가 데이터 스트림이 있는 원본 항목 %d개. 이 스트림 내용은 복원하지 않습니다. 인터넷 출처 표시가 사라질 수 있으니 열기 전에 검사하세요", stored.Attributes.Streams)
	}
}

func shrunk(before, after int64) bool { return before >= 1<<20 && after < before/2 }

func (a *App) modifiedPath(item string) string { return a.path("modified-" + digest(item) + ".bin") }
func (a *App) creationPath(item string) string { return a.path("creation-" + digest(item) + ".bin") }

// 저장소의 설정이나 명령을 실행하지 않는다. 이 PC의 마지막 기록과 번호·개수·
// 비교값이 일치할 때만 새 폴더 안의 파일을 연다. 자료와 접근 권한은 바꾸지 않는다.
func (a *App) restoreCreated(ctx context.Context, item string, r Restored) {
	if r.subset || !r.OK || r.Snapshot == "" || r.Files.HashEqual != r.Files.Total {
		return
	}
	var rec recordedCoverage
	b, err := os.ReadFile(a.coveragePath(item))
	if err != nil || json.Unmarshal(b, &rec) != nil || rec.Snapshot != r.Snapshot || rec.Attributes.Created == "" {
		return
	}
	raw, err := os.ReadFile(a.creationPath(item))
	if err != nil || int64(len(raw)) != 8*r.Files.Total || fmt.Sprintf("%x", sha256.Sum256(raw)) != rec.Attributes.Created {
		return
	}
	t, err := manifest.Read(a.manifest(r.Snapshot))
	if err != nil || t.Head.Item != item || t.Files() != r.Files.Total {
		return
	}
	dir, err := os.OpenRoot(r.Path)
	if err != nil {
		return
	}
	defer dir.Close()
	// 수정 시각 배열은 새 사본에만 있다. 같은 항목, 사본, 순서와 요약이 맞아야 쓴다.
	mod, readErr := os.ReadFile(a.modifiedPath(item))
	if readErr == nil && len(mod) == 8*len(t.Entries) && fmt.Sprintf("%x", sha256.Sum256(mod)) == rec.Attributes.Modified {
		for i := len(t.Entries) - 1; i >= 0; i-- {
			e := t.Entries[i]
			if ctx.Err() != nil || e.Why != "" || e.Vol {
				return
			}
			if e.Type != "d" {
				continue
			}
			name := filepath.FromSlash(manifest.Name(e))
			if !filepath.IsLocal(name) || strings.Contains(name, ":") {
				return
			}
			_ = windows.RestoreFolderTime(dir, name, int64(binary.LittleEndian.Uint64(mod[i*8:]))) // 적용 여부는 다시 읽어 판정한다.
		}
	}
	for _, e := range t.Entries {
		if ctx.Err() != nil || e.Why != "" || e.Vol {
			return
		}
		if e.Type == "d" {
			continue
		}
		if e.Type != "f" || len(raw) < 8 {
			return
		}
		at := int64(binary.LittleEndian.Uint64(raw))
		raw = raw[8:]
		name := filepath.FromSlash(manifest.Name(e))
		if !filepath.IsLocal(name) || strings.Contains(name, ":") {
			return
		}
		_ = windows.RestoreCreated(dir, name, at) // 판정은 적용 후 다시 읽어 내린다.
	}
}
