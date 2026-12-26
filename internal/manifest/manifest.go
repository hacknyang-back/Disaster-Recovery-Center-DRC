// Package manifest 는 원본 기록표를 만들고, 되살린 폴더와 견준다. 엔진이 적은 값은 쓰지 않는다. 엔진이 틀렸을 때 알기 위해서다.
package manifest

import (
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
)

type Entry = core.ManifestEntry

// Table 은 기록표 전체다.
type Table struct {
	Head    core.ManifestHead
	Entries []Entry // 경로 순서
	ctime   map[string]int64
}

var (
	// ErrIsDB 는 고른 폴더가 켜진 DB의 폴더일 때다. 그냥 복사하면 되살렸을 때 켜지지 않을 수 있다.
	ErrIsDB    = errors.New("이 폴더는 DB의 폴더입니다. 그냥 복사하면 되살렸을 때 안 켜질 수 있습니다. DB로 백업하세요")
	ErrBadRule = errors.New("정해 둔 이름이 폴더 밖을 가리키거나 비어 있습니다")
)

// 해시를 적지 못한 까닭.
const (
	WhyChanging   = "changing"
	WhyUnreadable = "unreadable"
	WhySpecial    = "special"
	WhyBadName    = "bad_name"
)

const rounds = 30 // 바뀌지 않은 파일도 30번에 한 번은 다시 읽는다

type Options struct {
	Prev    *Table   // 지난 기록표. 크기와 시각이 같으면 해시를 이어 쓴다
	Round   int      // 몇 번째 백업인지. 돌아가며 다시 읽을 파일을 고른다
	LiveDBs []string // 켜진 DB의 데이터 폴더
}

type Notes struct {
	Changed int64    // 지난번과 달라진 파일 수
	Silent  []string // 크기와 시각은 그대로인데 내용이 달라진 파일
}

// CheckScope 는 정해 둔 이름이 폴더 안을 가리키는지 본다.
func CheckScope(s core.Scope) error {
	for _, l := range [][]string{s.Exclude, s.Volatile, s.Must} {
		for _, p := range l {
			if p == "" || p == "." || !filepath.IsLocal(filepath.FromSlash(p)) || strings.ContainsRune(p, 0) {
				return fmt.Errorf("%w: %.80q", ErrBadRule, p)
			}
			if _, err := path.Match(p, "x"); err != nil {
				return fmt.Errorf("%w: %.80q", ErrBadRule, p)
			}
		}
	}
	return nil
}

func excluded(rules []string, rel string) bool {
	return slices.ContainsFunc(rules, func(r string) bool {
		r = path.Clean(filepath.ToSlash(r))
		return rel == r || strings.HasPrefix(rel, r+"/")
	})
}

// Match 는 늘 바뀌는 파일의 규칙이다. 폴더를 적으면 그 안의 모두, *는 한 단계 안의 이름, 앞의 **/는 어느 깊이든.
func Match(rules []string, rel string) bool {
	for _, r := range rules {
		deep := strings.HasPrefix(r, "**/")
		r = path.Clean(strings.TrimPrefix(r, "**/"))
		for p := rel; ; p = path.Dir(p) {
			if ok, _ := path.Match(r, p); ok {
				return true
			}
			if deep {
				for q := p; strings.Contains(q, "/"); {
					_, q, _ = strings.Cut(q, "/")
					if ok, _ := path.Match(r, q); ok {
						return true
					}
				}
			}
			if !strings.Contains(p, "/") {
				break
			}
		}
	}
	return false
}

func looksLikeDB(dir string) bool {
	has := func(n string) bool { _, err := os.Lstat(filepath.Join(dir, n)); return err == nil }
	return has("PG_VERSION") && has("global/pg_control") || has("ibdata1") || has("mysql") && (has("aria_log_control") || has("mysql.ibd"))
}

func walk(root string, s core.Scope, live []string, each func(rel, abs string, i fs.FileInfo, err error), skip func(rel string)) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if p == root {
			return err
		}
		r, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return rerr
		}
		rel := filepath.ToSlash(r)
		if excluded(s.Exclude, rel) {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if err == nil && d.IsDir() && (slices.Contains(live, p) || looksLikeDB(p)) {
			skip(rel)
			return fs.SkipDir
		}
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			each(rel, p, nil, err)
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		i, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		each(rel, p, i, err)
		return nil
	})
}

func entryOf(rel string, i fs.FileInfo) Entry {
	e := Entry{Path: rel, Mode: uint32(i.Mode().Perm()), Mod: i.ModTime().UnixNano()}
	if !utf8.ValidString(rel) {
		e.Path, e.Raw, e.Why = strings.ToValidUTF8(rel, "?"), []byte(rel), WhyBadName
	}
	switch m := i.Mode(); {
	case m.IsDir():
		e.Type, e.Mod = "d", 0 // 폴더의 시각은 안의 파일만 바뀌어도 달라진다
	case m&fs.ModeSymlink != 0:
		e.Type = "l"
	case m.IsRegular():
		e.Type, e.Size = "f", i.Size()
	default:
		e.Type, e.Why = "s", WhySpecial
	}
	return e
}

// Name 은 디스크에서 쓰는 진짜 이름이다.
func Name(e Entry) string {
	if len(e.Raw) > 0 {
		return string(e.Raw)
	}
	return e.Path
}

func hashFile(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.CopyBuffer(h, f, make([]byte, 1<<20)); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func hashText(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

// Build 는 백업하기 바로 앞에서 원본을 직접 읽어 기록표를 만든다.
func Build(ctx context.Context, root string, head core.ManifestHead, o Options) (*Table, Notes, error) {
	var n Notes
	if err := CheckScope(head.Scope); err != nil {
		return nil, n, err
	}
	st, err := os.Stat(root)
	if err != nil {
		return nil, n, err
	}
	if !st.IsDir() {
		return nil, n, fmt.Errorf("폴더가 아닙니다: %s", root)
	}
	if looksLikeDB(root) || slices.Contains(o.LiveDBs, root) {
		return nil, n, ErrIsDB
	}
	t := &Table{Head: head, ctime: map[string]int64{}}
	t.Head.Format = core.FormatManifest
	prev := map[string]Entry{}
	if o.Prev != nil {
		for _, e := range o.Prev.Entries {
			prev[Name(e)] = e
		}
	}
	var todo []int
	err = walk(root, head.Scope, o.LiveDBs, func(rel, abs string, i fs.FileInfo, err error) {
		if err != nil {
			t.Entries = append(t.Entries, Entry{Path: strings.ToValidUTF8(rel, "?"), Type: "f", Why: WhyUnreadable})
			return
		}
		e := entryOf(rel, i)
		t.ctime[rel] = ctime(i)
		old, had := prev[rel]
		if !had || old.Size != e.Size || old.Mod != e.Mod || old.Type != e.Type {
			if e.Type != "d" {
				n.Changed++
			}
			had = false
		}
		switch {
		case e.Why != "":
		case Match(head.Scope.Volatile, rel):
			e.Vol = e.Type != "d"
		case e.Type == "l":
			if to, err := os.Readlink(abs); err == nil {
				e.Hash = hashText(to)
			} else {
				e.Why = WhyUnreadable
			}
		case e.Type == "f":
			if had && old.Hash != "" && turn(rel) != o.Round%rounds {
				e.Hash = old.Hash
			} else {
				todo = append(todo, len(t.Entries))
			}
		}
		t.Entries = append(t.Entries, e)
	}, func(rel string) { t.Head.Skipped = append(t.Head.Skipped, rel) })
	if err != nil {
		return nil, n, err
	}
	err = each(ctx, todo, func(i int) {
		e := &t.Entries[i]
		h, err := hashFile(filepath.Join(root, filepath.FromSlash(Name(*e))))
		if err != nil {
			e.Why = WhyUnreadable
			return
		}
		e.Hash = h
	})
	if err != nil {
		return nil, n, err
	}
	for _, i := range todo {
		e := t.Entries[i]
		if old, ok := prev[Name(e)]; ok && old.Hash != "" && e.Hash != "" && old.Size == e.Size && old.Mod == e.Mod && old.Hash != e.Hash {
			n.Silent = append(n.Silent, e.Path)
		}
	}
	return t, n, nil
}

func turn(rel string) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(rel))
	return int(h.Sum32() % rounds)
}

func each(ctx context.Context, todo []int, do func(int)) error {
	ch, wg := make(chan int), sync.WaitGroup{}
	for range max(1, runtime.NumCPU()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range ch {
				do(i)
			}
		}()
	}
	for _, i := range todo {
		if ctx.Err() != nil {
			break
		}
		ch <- i
	}
	close(ch)
	wg.Wait()
	return ctx.Err()
}

// Settle 은 엔진이 끝난 뒤 원본을 다시 훑는다. 그사이 바뀌거나 생기거나 없어진 것은 "바뀌는 중"으로 옮긴다.
// 이 확인을 빠뜨리면 멀쩡한 사본이 "내용이 다름"으로 빨갛게 나온다.
func (t *Table) Settle(root string, live []string) error {
	at := make(map[string]int, len(t.Entries))
	for i, e := range t.Entries {
		at[Name(e)] = i
	}
	seen := make([]bool, len(t.Entries))
	err := walk(root, t.Head.Scope, live, func(rel, _ string, i fs.FileInfo, err error) {
		k, ok := at[rel]
		if ok {
			seen[k] = true
		}
		if err != nil {
			return
		}
		e := entryOf(rel, i)
		if !ok { // 백업하는 사이에 생겼다. 사본에 들었는지 알 수 없다
			if e.Why == "" {
				if e.Vol = Match(t.Head.Scope.Volatile, rel) && e.Type != "d"; !e.Vol {
					e.Why = WhyChanging
				}
			}
			t.Entries = append(t.Entries, e)
			return
		}
		if o := &t.Entries[k]; !o.Vol && (o.Why == "" || o.Why == WhyUnreadable) &&
			(o.Type != e.Type || o.Size != e.Size || o.Mod != e.Mod || o.Type != "d" && t.ctime[rel] != ctime(i)) && o.Why == "" {
			o.Hash, o.Why = "", WhyChanging
		}
	}, func(string) {})
	if err != nil {
		return err
	}
	for i := range seen {
		if o := &t.Entries[i]; !seen[i] && !o.Vol && o.Why == "" {
			o.Hash, o.Why = "", WhyChanging // 백업하는 사이에 없어졌다
		}
	}
	slices.SortFunc(t.Entries, func(a, b Entry) int { return strings.Compare(Name(a), Name(b)) })
	t.Head.Entries, t.Head.Bytes = int64(len(t.Entries)), 0
	for _, e := range t.Entries {
		t.Head.Bytes += e.Size
	}
	return nil
}

// Files 는 폴더를 뺀 수다.
func (t *Table) Files() (n int64) {
	for _, e := range t.Entries {
		if e.Type != "d" {
			n++
		}
	}
	return
}

// Problems 는 백업할 때 알게 된 문제다. 하나라도 있으면 그 사본은 "일부만"이거나 "실패"다.
func (t *Table) Problems(n Notes, missing []string) (out []core.Problem) {
	by := map[string]*core.Problem{}
	add := func(code string, name string) {
		p := by[code]
		if p == nil {
			p = &core.Problem{Code: code}
			by[code] = p
		}
		if p.Count++; len(p.Sample) < 20 {
			p.Sample = append(p.Sample, name)
		}
	}
	for _, m := range missing {
		add(core.ProbMustMissing, m)
	}
	for _, e := range t.Entries {
		if e.Vol {
			continue
		}
		switch e.Why {
		case WhyChanging:
			add(core.ProbChanging, e.Path)
		case WhyUnreadable:
			add(core.ProbUnreadable, e.Path)
		case WhySpecial:
			add(core.ProbSpecial, e.Path)
		case WhyBadName:
			add(core.ProbBadName, e.Path)
		}
	}
	for _, s := range t.Head.Skipped {
		add(core.ProbSkippedDB, s)
	}
	for _, s := range n.Silent {
		add(core.ProbSilentChange, s)
	}
	for _, code := range []string{core.ProbMustMissing, core.ProbUnreadable, core.ProbChanging, core.ProbSpecial, core.ProbBadName, core.ProbSkippedDB, core.ProbSilentChange} {
		if p := by[code]; p != nil && code != core.ProbSilentChange { // 말없이 바뀐 파일은 모두 다시 읽어 담았으므로 문제로 남기지 않는다
			out = append(out, *p)
		}
	}
	return
}

// Missing 은 꼭 있어야 하는 것 가운데 없는 것이다. 폴더가 비어 있으면 없는 것으로 본다.
func Missing(root string, must []string) (out []string) {
	for _, m := range must {
		p := filepath.Join(root, filepath.FromSlash(m))
		st, err := os.Stat(p)
		if err == nil && st.IsDir() {
			ents, rerr := os.ReadDir(p)
			if rerr != nil || len(ents) == 0 {
				err = fs.ErrNotExist
			}
		}
		if !filepath.IsLocal(filepath.FromSlash(m)) || err != nil {
			out = append(out, m)
		}
	}
	return
}

// Under 는 기록표에서 폴더나 파일 하나에 해당하는 부분만 떼어 낸다. 파일 하나면 one이 참이다.
func (t *Table) Under(sub string) (*Table, bool, error) {
	out := &Table{Head: t.Head}
	out.Head.Scope.Must, out.Head.Bytes = nil, 0
	for _, e := range t.Entries {
		n := Name(e)
		switch {
		case n == sub && e.Type != "d":
			e.Path, e.Raw = path.Base(e.Path), nil
			out.Entries, out.Head.Bytes = []Entry{e}, e.Size
			return out, true, nil
		case strings.HasPrefix(n, sub+"/"):
			if len(e.Raw) > 0 {
				e.Raw = e.Raw[len(sub)+1:]
			}
			e.Path = e.Path[min(len(sub)+1, len(e.Path)):]
			out.Entries = append(out.Entries, e)
			out.Head.Bytes += e.Size
		case n == sub:
			out.Head.Entries = 1
		}
	}
	if out.Head.Entries != 1 && len(out.Entries) == 0 {
		return nil, false, fmt.Errorf("사본에 없는 이름입니다: %.200q", sub)
	}
	out.Head.Entries = int64(len(out.Entries))
	return out, false, nil
}

const maxNames = 50

// Compare 는 되살린 폴더를 기록표와 견준다. 범위는 기록표에 적힌 것(백업할 때 정한 것)만 쓴다.
func (t *Table) Compare(ctx context.Context, dir string) (c core.FileCompare, missing []string, bytes int64, err error) {
	have := map[string]fs.FileInfo{}
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == dir {
			return nil
		}
		i, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		have[filepath.ToSlash(rel)] = i
		return nil
	})
	if err != nil {
		return
	}
	var mu sync.Mutex
	var bad, unsure []string
	note := func(l *[]string, what, name string) {
		if len(*l) < maxNames {
			*l = append(*l, what+": "+name)
		}
	}
	var todo []int
	for i, e := range t.Entries {
		if !filepath.IsLocal(filepath.FromSlash(Name(e))) {
			return c, nil, 0, fmt.Errorf("기록표에 폴더 밖의 이름이 있습니다: %.80q", e.Path)
		}
		got, ok := have[Name(e)]
		delete(have, Name(e))
		if e.Type != "d" {
			c.Total++
		}
		switch {
		case e.Vol:
			c.Volatile++
		case e.Why == WhyChanging:
			if e.Type == "d" { // 폴더가 생기거나 없어진 것도 비교하지 못한 것이다
				c.Total++
			}
			c.Changing++
			note(&unsure, "백업 도중에 바뀜", e.Path)
		case e.Why == WhyUnreadable:
			c.Unreadable++
			note(&unsure, "읽지 못함", e.Path)
		case e.Why == WhySpecial:
			c.Special++
			note(&unsure, "특수 파일", e.Path)
		case e.Why == WhyBadName:
			if e.Type == "d" {
				c.Total++
			}
			c.Special++
			note(&unsure, "이름의 글자가 깨짐", e.Path)
		case !ok:
			if e.Type == "d" {
				c.Total++
			}
			c.Missing++
			note(&bad, "없음", e.Path)
		case e.Type != entryOf("x", got).Type:
			if e.Type == "d" {
				c.Total++
			}
			c.Mismatch++
			note(&bad, "종류가 다름", e.Path)
		case e.Type == "d":
			if got.Mode().Perm() != fs.FileMode(e.Mode) {
				c.MetaDiff++
			}
		case e.Type == "f" && got.Size() != e.Size:
			c.Mismatch++
			note(&bad, "크기가 다름", e.Path)
		case e.Hash == "":
			c.SizeOnly++
			note(&unsure, "크기만 비교", e.Path)
		default:
			if e.Type == "f" && (got.Mode().Perm() != fs.FileMode(e.Mode) || got.ModTime().UnixNano() != e.Mod) {
				c.MetaDiff++
			}
			todo = append(todo, i)
		}
	}
	err = each(ctx, todo, func(i int) {
		e := t.Entries[i]
		p := filepath.Join(dir, filepath.FromSlash(Name(e)))
		var h string
		var err error
		if e.Type == "l" {
			if h, err = os.Readlink(p); err == nil {
				h = hashText(h)
			}
		} else {
			h, err = hashFile(p)
		}
		mu.Lock()
		defer mu.Unlock()
		if err != nil || h != e.Hash {
			c.Mismatch++
			note(&bad, "내용이 다름", e.Path)
			return
		}
		c.HashEqual++
		bytes += e.Size
	})
	for name, i := range have {
		if i.IsDir() && excluded(t.Head.Scope.Exclude, name) {
			continue
		}
		c.Extra++
		note(&unsure, "기록표에 없음", strings.ToValidUTF8(name, "?"))
	}
	slices.Sort(bad)
	slices.Sort(unsure)
	c.Names = append(bad, unsure...)
	c.Names = c.Names[:min(len(c.Names), maxNames)]
	return c, Missing(dir, t.Head.Scope.Must), bytes, err
}

// Write 는 기록표를 압축해 쓴다. 첫 줄은 머리, 그 뒤로 한 줄에 하나.
func (t *Table) Write(p string) error {
	f, err := os.CreateTemp(filepath.Dir(p), ".manifest-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	z := gzip.NewWriter(f)
	w := bufio.NewWriterSize(z, 1<<20)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	err = enc.Encode(t.Head)
	for i := 0; err == nil && i < len(t.Entries); i++ {
		err = enc.Encode(t.Entries[i])
	}
	for _, step := range []func() error{w.Flush, z.Close, f.Sync, f.Close} {
		if e := step(); err == nil {
			err = e
		}
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), p)
}

// Read 는 기록표를 읽는다. 도중에 끊긴 파일은 적힌 수와 달라서 드러난다.
func Read(p string) (*Table, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	z, err := gzip.NewReader(bufio.NewReaderSize(f, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("%w: 기록표를 풀지 못했습니다", core.ErrBadData)
	}
	sc := bufio.NewScanner(z)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	t := &Table{}
	if !sc.Scan() {
		return nil, fmt.Errorf("%w: 빈 기록표입니다", core.ErrBadData)
	}
	if err := core.Strict(sc.Bytes(), core.FormatManifest, &t.Head); err != nil {
		return nil, err
	}
	for sc.Scan() {
		var e Entry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil || e.Path == "" || !slices.Contains([]string{"f", "d", "l", "s"}, e.Type) {
			return nil, fmt.Errorf("%w: 기록표의 줄을 읽지 못했습니다", core.ErrBadData)
		}
		t.Entries = append(t.Entries, e)
	}
	if sc.Err() != nil || int64(len(t.Entries)) != t.Head.Entries {
		return nil, fmt.Errorf("%w: 기록표가 도중에 끊겼습니다", core.ErrBadData)
	}
	return t, nil
}

// Candidates 는 늘 바뀌는 파일의 후보다. 알려 주기만 하고 저절로 정하지 않는다: 지난 백업들에서 두 번 넘게 "바뀌는 중"이었던 파일.
func Candidates(runs []core.Run, scope core.Scope) (out []string) {
	n := map[string]int{}
	for _, r := range runs {
		for _, p := range r.Problems {
			if p.Code == core.ProbChanging {
				for _, s := range p.Sample {
					n[s]++
				}
			}
		}
	}
	for s, k := range n {
		if k >= 2 && !Match(scope.Volatile, s) {
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return
}
