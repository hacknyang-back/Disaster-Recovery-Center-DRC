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
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/workload"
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
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
)

type Entry = core.ManifestEntry

// Table 은 기록표 전체다.
type Table struct {
	Head    core.ManifestHead
	Entries []Entry // 경로 순서
}

var (
	// ErrIsDB 는 고른 폴더가 켜진 DB의 폴더일 때다. 그냥 복사하면 되살렸을 때 켜지지 않을 수 있다.
	ErrIsDB    = errors.New("이 폴더는 DB의 폴더입니다. 그냥 복사하면 되살렸을 때 안 켜질 수 있습니다. DB로 백업하세요")
	ErrBadRule = errors.New("정해 둔 이름이 폴더 밖을 가리키거나 비어 있습니다")
	ErrTooMany = errors.New("파일이 너무 많습니다. 폴더를 나눠서 지켜 주세요")
)

// 해시를 적지 못한 까닭.
const (
	WhyChanging   = "changing"
	WhyUnreadable = "unreadable"
	WhySpecial    = "special"
	WhyBadName    = "bad_name"
)

// 한도. 기록표는 저장소에서도 오므로 끝없이 읽지 않는다.
const (
	maxEntries = 10_000_000
	maxLine    = 4 << 20
	maxSize    = 4 << 30
)

const rounds = 30 // 바뀌지 않은 파일도 30번에 한 번은 다시 읽는다

type Options struct {
	Prev    *Table   // 지난 기록표. 크기와 시각이 같으면 해시를 이어 쓴다
	Round   int      // 몇 번째 백업인지. 돌아가며 다시 읽을 파일을 고른다
	LiveDBs []string // 켜진 DB의 데이터 폴더
}

type Notes struct {
	Changed int64    // 지난번과 달라지거나 없어진 파일 수
	Silent  []string // 크기와 시각은 그대로인데 내용이 달라진 파일
	Unsure  bool     // 크기와 시각은 그대로인데 지난번 내용을 모르는 파일이 있다
}

// CheckScope 는 정해 둔 이름이 폴더 안을 가리키는지 본다.
func CheckScope(s core.Scope) error {
	for _, l := range [][]string{s.Exclude, s.Volatile, s.Must} {
		for _, p := range l {
			if p == "" || p == "." || path.Clean(p) != p || !filepath.IsLocal(filepath.FromSlash(p)) || strings.ContainsRune(p, 0) {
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
		return rel == r || strings.HasPrefix(rel, r+"/")
	})
}

// Match 는 늘 바뀌는 파일의 규칙이다. 폴더를 적으면 그 안의 모두, *는 한 단계 안의 이름, 앞의 **/는 어느 깊이든.
func Match(rules []string, rel string) bool {
	for _, r := range rules {
		deep := strings.HasPrefix(r, "**/")
		r = strings.TrimPrefix(r, "**/")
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

// hashFile 은 보통 파일만 읽는다. 훑은 뒤에 이름이 파이프나 링크로 바뀌어 있으면 읽지 않는다. 파이프는 영영 끝나지 않는다.
var smallBuffers = sync.Pool{New: func() any { b := make([]byte, 8192); return &b }}
var bigBuffers = sync.Pool{New: func() any { b := make([]byte, 1<<20); return &b }}

func hashFile(ctx context.Context, p string) (string, error) {
	opened := workload.Time(ctx, "hash_open_ns")
	f, err := openPlain(p)
	opened()
	if err != nil {
		return "", err
	}
	defer func() { defer workload.Time(ctx, "hash_close_ns")(); f.Close() }()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return "", errors.New("보통 파일이 아닙니다")
	}
	pool := &smallBuffers
	if st.Size() > 8192 {
		pool = &bigBuffers
	}
	ptr := pool.Get().(*[]byte)
	buf := *ptr
	defer func() { clear(buf); pool.Put(ptr) }()
	h := sha256.New()
	record := workload.Get(ctx).Measure
	var start time.Time
	for ctx.Err() == nil {
		if record != nil {
			start = time.Now()
		}
		n, err := f.Read(buf)
		if record != nil {
			record("source_bytes", int64(n))
			record("source_ns", time.Since(start).Nanoseconds())
			start = time.Now()
		}
		h.Write(buf[:n])
		if record != nil {
			record("hash_ns", time.Since(start).Nanoseconds())
		}
		if err == io.EOF {
			return hex.EncodeToString(h.Sum(nil)), nil
		}
		if err != nil {
			return "", err
		}
	}
	return "", ctx.Err()
}

// notNow 는 읽지 못한 것이 아니라 그사이 없어졌거나 다른 프로그램이 쥐고 있는 것이다. 엔진에게 빼라고 하지 않는다.
func notNow(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.EAGAIN)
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
	t := &Table{Head: head}
	t.Head.Format = core.FormatManifest
	prev := map[string]Entry{}
	var racy int64
	if o.Prev != nil {
		// 지난 백업과 비슷한 때에 바뀐 파일은 그 뒤에 또 바뀌었어도 시각이 같을 수 있다. 메모리에 붙여 쓰는(mmap) 프로그램은
		// 디스크로 내려갈 때까지(보통 30초) 여러 번 써도 시각이 한 번만 바뀐다
		racy = o.Prev.Head.AsOf.Add(-10 * time.Minute).UnixNano()
		for _, e := range o.Prev.Entries {
			prev[Name(e)] = e
		}
	}
	var todo, peek []int
	same := map[int]bool{}  // 늘 바뀌는 파일인데 크기와 시각이 지난번과 같은 것
	was := map[int]string{} // 크기와 시각이 그대로인데 다시 읽는 파일의 지난 해시
	err = scan(ctx, root, head.Scope, o.LiveDBs, func(rel, abs string, i fs.FileInfo, err error, chg int64) {
		if err != nil {
			if n := len(t.Entries); n > 0 && t.Entries[n-1].Type == "d" && Name(t.Entries[n-1]) == rel { // 폴더는 보이는데 안을 읽지 못한다. 한 번만 센다
				t.Entries[n-1].Why = WhyUnreadable
				return
			}
			e := Entry{Path: strings.ToValidUTF8(rel, "?"), Type: "f", Why: WhyUnreadable}
			if e.Path != rel {
				e.Raw = []byte(rel) // "?"로만 적으면 그런 이름의 다른 파일을 가리키게 된다
			}
			t.Entries = append(t.Entries, e)
			return
		}
		e := entryOf(rel, i)
		if e.Type != "d" {
			e.Chg = chg
		}
		old, had := prev[rel]
		delete(prev, rel)
		// 지난 백업 도중에 바뀐 파일이다. 엔진은 바뀌기 앞의 시각으로 옛 내용을 들고 있을 수 있다. 누가 시각을 그때로 돌려놓았으면 엔진은 바뀐 것을 모른다
		if had && old.Type == "f" && old.Hash == "" && e.Mod < old.Mod && !Match(head.Scope.Volatile, rel) {
			n.Unsure = true
		}
		if !had || old.Size != e.Size || old.Mod != e.Mod || old.Type != e.Type {
			if e.Type != "d" {
				n.Changed++
			}
			had = false
		}
		switch {
		case e.Why != "":
		case Match(head.Scope.Volatile, rel):
			if e.Vol = e.Type != "d"; e.Type == "f" {
				peek = append(peek, len(t.Entries))
				same[len(t.Entries)] = had
			}
		case e.Type == "l":
			if to, err := os.Readlink(abs); err == nil {
				e.Hash = hashText(to)
			} else {
				e.Why = WhyUnreadable
			}
		case e.Type == "f":
			if had && old.Hash != "" && old.Chg == e.Chg && e.Chg != 0 && e.Chg < racy && turn(rel) != o.Round%rounds {
				e.Hash = old.Hash
				break
			}
			if had {
				was[len(t.Entries)] = old.Hash
			}
			todo = append(todo, len(t.Entries))
		}
		t.Entries = append(t.Entries, e)
	}, func(rel string) { t.Head.Skipped = append(t.Head.Skipped, rel) })
	if err != nil {
		return nil, n, err
	}
	if len(t.Entries) > maxEntries {
		return nil, n, ErrTooMany
	}
	for rel, e := range prev { // 없어진 것도 바뀐 것이다. 사람이 범위에서 뺀 것은 세지 않는다
		if e.Type != "d" && !excluded(head.Scope.Exclude, rel) {
			n.Changed++
		}
	}
	err = each(ctx, todo, func(i int) {
		e := &t.Entries[i]
		h, err := hashFile(ctx, filepath.Join(root, filepath.FromSlash(Name(*e))))
		if notNow(err) {
			e.Why = WhyChanging
			return
		}
		if err != nil {
			e.Why = WhyUnreadable
			return
		}
		e.Hash = h
	})
	if err == nil { // 늘 바뀌는 파일은 견주지 않지만, 담기지 않은 것은 말해야 한다. 열리는지만 본다
		err = each(ctx, peek, func(i int) {
			e := &t.Entries[i]
			p := filepath.Join(root, filepath.FromSlash(Name(*e)))
			var err error
			if same[i] { // 크기와 시각이 지난번과 같으면 엔진은 열어 보지 않는다. 열리기만 하고 읽히지 않는 것(디스크 오류)을 우리가 알아내야 한다
				_, err = hashFile(ctx, p)
			} else if f, oerr := openPlain(p); oerr == nil {
				_ = f.Close()
			} else {
				err = oerr
			}
			if err != nil && ctx.Err() == nil && !notNow(err) {
				e.Vol, e.Why = false, WhyUnreadable
			}
		})
	}
	if err != nil {
		return nil, n, err
	}
	for i, h := range was {
		switch e := t.Entries[i]; {
		case e.Hash == "":
		case h == "":
			n.Unsure = true // 엔진도 크기와 시각만 보고 옛 내용을 이어 쓸 수 있다
		case h != e.Hash:
			n.Silent = append(n.Silent, e.Path)
		}
	}
	slices.Sort(n.Silent)
	return t, n, nil
}

func turn(rel string) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(rel))
	return int(h.Sum32() % rounds)
}

func each(ctx context.Context, todo []int, do func(int)) error {
	ch, wg := make(chan int), sync.WaitGroup{}
	if len(todo) == 0 {
		return ctx.Err()
	}
	workers := min(len(todo), runtime.GOMAXPROCS(0))
	if workload.Get(ctx).Gentle {
		workers = 1
	}
	for range workers {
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
func (t *Table) Settle(ctx context.Context, root string, live []string) error {
	// 메모리에 붙여 쓰는 프로그램은 잇따라 써도 시각이 한 번만 바뀐다. 백업하기 바로 전에 쓴 파일은 시각을 믿지 않고 한 번 더 읽는다
	fresh, again := t.Head.AsOf.Add(-2*time.Minute).UnixNano(), []int{}
	at := make(map[string]int, len(t.Entries))
	for i, e := range t.Entries {
		at[Name(e)] = i
	}
	seen := make([]bool, len(t.Entries))
	err := scan(ctx, root, t.Head.Scope, live, func(rel, _ string, i fs.FileInfo, err error, chg int64) {
		k, ok := at[rel]
		if ok {
			seen[k] = true
		}
		if err != nil {
			return
		}
		e := entryOf(rel, i)
		if e.Type != "d" {
			e.Chg = chg
		}
		if !ok { // 백업하는 사이에 생겼다. 사본에 들었는지 알 수 없다
			if Match(t.Head.Scope.Volatile, rel) { // 늘 바뀌는 자리로 정해 둔 곳이다. 되살린 쪽에 있어도 세지 않는다
				return
			}
			if e.Why == "" {
				e.Why = WhyChanging
			}
			t.Entries = append(t.Entries, e)
			return
		}
		o := &t.Entries[k]
		if o.Type != e.Type || o.Size != e.Size || o.Mod != e.Mod || o.Type != "d" && o.Chg != e.Chg {
			// 엔진이 담은 것은 이 시각의 파일이다. 앞의 시각을 적어 두면, 그 뒤에 시각이 안 바뀌게 쓴 것을 다음 백업이 알아채지 못한다
			o.Type, o.Size, o.Mod, o.Chg = e.Type, e.Size, max(o.Mod, e.Mod), e.Chg
			if o.Vol = o.Vol && e.Type != "d"; !o.Vol && o.Why == "" {
				o.Hash, o.Why = "", WhyChanging
			}
		} else if o.Type == "f" && o.Hash != "" && (e.Chg == 0 || e.Chg > fresh) {
			again = append(again, k)
		}
	}, func(string) {})
	if err != nil {
		return err
	}
	if err := each(ctx, again, func(k int) {
		o := &t.Entries[k]
		if h, err := hashFile(ctx, filepath.Join(root, filepath.FromSlash(Name(*o)))); err != nil || h != o.Hash {
			o.Hash, o.Why = "", WhyChanging
		}
	}); err != nil {
		return err
	}
	left := t.Entries[:0]
	for i, o := range t.Entries {
		if i < len(seen) && !seen[i] && (o.Why == "" || o.Why == WhyChanging) {
			if Match(t.Head.Scope.Volatile, Name(o)) {
				continue
			}
			o.Hash, o.Why = "", WhyChanging // 백업하는 사이에 없어졌다
		}
		left = append(left, o)
	}
	t.Entries = left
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

// Missing 은 꼭 있어야 하는 것 가운데 없는 것이다. 빈 파일과, 내용 있는 파일이 하나도 없는 폴더도 없는 것이다.
// 폴더 밖을 가리키는 링크도 없는 것이다. 사본에는 링크만 들어가고, 되살린 자리에서는 엉뚱한 곳의 파일을 있다고 보게 된다.
func Missing(root string, must []string) (out []string) {
	home, _ := filepath.EvalSymlinks(root)
	for _, m := range must {
		p := filepath.Join(root, filepath.FromSlash(m))
		if !filepath.IsLocal(filepath.FromSlash(m)) || !hasContent(home, p) {
			out = append(out, m)
		}
	}
	return
}

func hasContent(home, p string) bool {
	p, err := filepath.EvalSymlinks(p)
	if err != nil {
		return false
	}
	if rel, err := filepath.Rel(home, p); err != nil || !filepath.IsLocal(rel) {
		return false
	}
	st, err := os.Stat(p)
	if err != nil || !st.IsDir() {
		return err == nil && st.Size() > 0
	}
	found := errors.New("있다")
	return filepath.WalkDir(p, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		if i, err := d.Info(); err == nil && i.Size() > 0 {
			return found
		}
		return nil
	}) == found
}

// linkOut 은 링크가 폴더 밖을 가리키는지다. 전체 경로를 적은 링크는 되살린 뒤에 원래 자리를 가리키므로 밖이다.
func linkOut(name, to string) bool {
	// Windows에서는 "/usr"도 `\usr`도 드라이브가 없어 전체 경로가 아니라고 하지만, 둘 다 맨 위에서 시작하므로 밖이다
	top := to != "" && os.IsPathSeparator(to[0]) || filepath.VolumeName(to) != ""
	return top || filepath.IsAbs(to) || !filepath.IsLocal(filepath.Join(filepath.Dir(filepath.FromSlash(name)), to))
}

// Unread 는 읽지 못한 것의 이름이다. 백업하는 쪽이 엔진에게도 빼라고 한다.
func (t *Table) Unread() (out []string) {
	for _, e := range t.Entries {
		if e.Why == WhyUnreadable {
			out = append(out, Name(e))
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
		case e.Vol && !ok && e.Why == "": // 내용은 안 보기로 했어도, 사본에 아예 없는 것은 말한다
			c.Unreadable++
			note(&unsure, "사본에 없음(늘 바뀌는 파일)", e.Path)
		case e.Vol:
			c.Volatile++
		case e.Why == WhyChanging:
			if e.Type == "d" { // 폴더가 생기거나 없어진 것도 비교하지 못한 것이다
				c.Total++
			}
			c.Changing++
			note(&unsure, "백업 도중에 바뀜", e.Path)
		case e.Why == WhyUnreadable:
			if e.Type == "d" {
				c.Total++
			}
			c.Unreadable++
			note(&unsure, "읽지 못함", e.Path)
		case e.Why == WhySpecial:
			if e.Type == "d" {
				c.Total++
			}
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
		out := false
		var err error
		if e.Type == "l" {
			if h, err = os.Readlink(p); err == nil {
				out = linkOut(Name(e), h)
				h = hashText(h)
			}
		} else {
			h, err = hashFile(ctx, p)
		}
		mu.Lock()
		defer mu.Unlock()
		if out {
			c.LinksOut++
		}
		if err != nil || h != e.Hash {
			c.Mismatch++
			note(&bad, "내용이 다름", e.Path)
			return
		}
		c.HashEqual++
		bytes += e.Size
	})
	for name, i := range have {
		if i.IsDir() && excluded(t.Head.Scope.Exclude, name) || Match(t.Head.Scope.Volatile, name) {
			continue
		}
		c.Extra++
		note(&unsure, "기록표에 없음", strings.ToValidUTF8(name, "?"))
	}
	for _, s := range t.Head.Skipped {
		c.SkippedDB++
		note(&unsure, "DB의 폴더라 뺌", s)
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
	if _, err := Read(f.Name()); err != nil { // 되살릴 때 못 읽을 기록표는 지금 알아야 한다
		return fmt.Errorf("쓴 기록표를 다시 읽지 못했습니다: %w", err)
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
	sc := bufio.NewScanner(io.LimitReader(z, maxSize))
	sc.Buffer(make([]byte, 64<<10), maxLine)
	t := &Table{}
	if !sc.Scan() {
		return nil, fmt.Errorf("%w: 빈 기록표입니다", core.ErrBadData)
	}
	if err := core.Strict(sc.Bytes(), core.FormatManifest, &t.Head); err != nil {
		return nil, err
	}
	if t.Head.Entries < 0 || t.Head.Entries > maxEntries {
		return nil, fmt.Errorf("%w: 기록표에 적힌 수가 있을 수 없는 값입니다", core.ErrBadData)
	}
	for sc.Scan() {
		if int64(len(t.Entries)) >= t.Head.Entries { // 작은 압축 파일이 메모리를 다 쓰지 못하게 한다
			return nil, fmt.Errorf("%w: 기록표가 적힌 수보다 깁니다", core.ErrBadData)
		}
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

// escape 는 이름에 든 [ ] * ? 를 규칙이 아니라 글자로 읽게 한다.
var escape = strings.NewReplacer(`\`, `\\`, `[`, `\[`, `]`, `\]`, `*`, `\*`, `?`, `\?`)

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
			out = append(out, escape.Replace(s))
		}
	}
	slices.Sort(out)
	return
}
