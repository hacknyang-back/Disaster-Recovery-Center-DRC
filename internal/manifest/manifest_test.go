package manifest

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
)

var ctx = context.Background()

func put(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for n, v := range files {
		p := filepath.Join(root, filepath.FromSlash(n))
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(v), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func build(t *testing.T, root string, s core.Scope, o Options) (*Table, Notes) {
	t.Helper()
	s.Path = root
	tb, n, err := Build(ctx, root, core.ManifestHead{Item: "i_up", AsOf: time.Now(), Scope: s}, o)
	if err != nil {
		t.Fatal(err)
	}
	return tb, n
}

func copyTree(t *testing.T, from string) string {
	t.Helper()
	to := filepath.Join(t.TempDir(), "copy")
	if err := os.CopyFS(to, os.DirFS(from)); err != nil {
		t.Fatal(err)
	}
	return to
}

func compare(t *testing.T, tb *Table, dir string) (core.FileCompare, []string) {
	t.Helper()
	c, m, _, err := tb.Compare(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	return c, m
}

var files = map[string]string{"a.txt": "하나", "sub/b.txt": "둘", "logs/app.log": "로그", "contracts/c.pdf": "계약", "빈.txt": ""}

func TestCompareFindsEveryDifference(t *testing.T) {
	src := t.TempDir()
	put(t, src, files)
	_ = os.Mkdir(filepath.Join(src, "빈 폴더"), 0o755)
	tb, _ := build(t, src, core.Scope{Volatile: []string{"logs/*.log"}, Must: []string{"contracts"}}, Options{})
	if err := tb.Settle(context.Background(), src, nil); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "m.gz")
	if err := tb.Write(p); err != nil {
		t.Fatal(err)
	}
	tb, err := Read(p)
	if err != nil {
		t.Fatal(err)
	}
	if c, m := compare(t, tb, copyTree(t, src)); c.HashEqual != 4 || c.Volatile != 1 || c.Total != 5 || c.Missing+c.Mismatch+c.Extra+c.Changing != 0 || len(m) != 0 {
		t.Fatalf("같은데 다르다고 한다: %+v %v", c, m)
	}
	for name, x := range map[string]struct {
		do  func(d string)
		bad func(c core.FileCompare, m []string) bool
	}{
		"한 글자를 바꿈": {func(d string) { put(t, d, map[string]string{"a.txt": "히나"}) }, func(c core.FileCompare, _ []string) bool { return c.Mismatch == 1 }},
		"파일을 지움":   {func(d string) { _ = os.Remove(filepath.Join(d, "sub/b.txt")) }, func(c core.FileCompare, _ []string) bool { return c.Missing == 1 }},
		"빈 파일을 지움": {func(d string) { _ = os.Remove(filepath.Join(d, "빈.txt")) }, func(c core.FileCompare, _ []string) bool { return c.Missing == 1 }},
		"빈 폴더를 지움": {func(d string) { _ = os.Remove(filepath.Join(d, "빈 폴더")) }, func(c core.FileCompare, _ []string) bool { return c.Missing == 1 }},
		"파일이 더 있음": {func(d string) { put(t, d, map[string]string{"z": "z"}) }, func(c core.FileCompare, _ []string) bool { return c.Extra == 1 }},
		"파일이 폴더가 됨": {func(d string) {
			_ = os.Remove(filepath.Join(d, "a.txt"))
			_ = os.Mkdir(filepath.Join(d, "a.txt"), 0o755)
		}, func(c core.FileCompare, _ []string) bool { return c.Mismatch == 1 }},
		"꼭 있어야 하는 폴더가 빔": {func(d string) { _ = os.Remove(filepath.Join(d, "contracts/c.pdf")) }, func(c core.FileCompare, m []string) bool { return len(m) == 1 }},
	} {
		d := copyTree(t, src)
		x.do(d)
		if c, m := compare(t, tb, d); !x.bad(c, m) || c.Missing+c.Mismatch+c.Extra == 0 && len(m) == 0 {
			t.Errorf("%s: 못 잡았다 %+v %v", name, c, m)
		}
	}
}

// 시험이 끝난 뒤에 범위를 바꿔도 그 기록표의 비교는 바뀌지 않는다.
func TestScopeIsFrozenAtBackup(t *testing.T) {
	src := t.TempDir()
	put(t, src, files)
	tb, _ := build(t, src, core.Scope{}, Options{})
	put(t, src, map[string]string{"logs/app.log": "로그가 자랐다"})
	if err := tb.Settle(context.Background(), src, nil); err != nil {
		t.Fatal(err)
	}
	c, _ := compare(t, tb, copyTree(t, src))
	if c.Changing != 1 || c.Volatile != 0 {
		t.Fatalf("%+v", c)
	}
	ps := tb.Problems(Notes{}, nil)
	if len(ps) != 1 || ps[0].Code != core.ProbChanging || ps[0].Sample[0] != "logs/app.log" {
		t.Fatalf("어떤 파일인지 안 보인다: %+v", ps)
	}
	if got := Candidates([]core.Run{{Problems: ps}, {Problems: ps}}, core.Scope{}); len(got) != 1 {
		t.Errorf("후보를 알려 주지 않는다: %v", got)
	}
	if got := Candidates([]core.Run{{Problems: ps}}, core.Scope{}); len(got) != 0 {
		t.Errorf("한 번 바뀐 것을 후보라고 한다: %v", got)
	}
}

func TestSettleCatchesChanges(t *testing.T) {
	src := t.TempDir()
	put(t, src, files)
	tb, _ := build(t, src, core.Scope{}, Options{})
	st, _ := os.Stat(filepath.Join(src, "a.txt"))
	put(t, src, map[string]string{"a.txt": "히나", "new.txt": "새 파일"})        // 크기가 같은 다른 내용
	_ = os.Chtimes(filepath.Join(src, "a.txt"), st.ModTime(), st.ModTime()) // 시각까지 되돌려 놓는다
	_ = os.Remove(filepath.Join(src, "sub/b.txt"))
	if err := tb.Settle(context.Background(), src, nil); err != nil {
		t.Fatal(err)
	}
	why := map[string]string{}
	for _, e := range tb.Entries {
		why[e.Path] = e.Why
	}
	for _, n := range []string{"a.txt", "new.txt", "sub/b.txt"} {
		if why[n] != WhyChanging {
			t.Errorf("%s가 바뀐 것을 모른다: %q", n, why[n])
		}
	}
}

func TestReuseAndSilentChange(t *testing.T) {
	src := t.TempDir()
	put(t, src, files)
	first, n := build(t, src, core.Scope{}, Options{})
	if n.Changed != 5 {
		t.Errorf("처음에는 모두 새것이다: %d", n.Changed)
	}
	p := filepath.Join(src, "a.txt")
	st, _ := os.Stat(p)
	put(t, src, map[string]string{"a.txt": "히나"})
	_ = os.Chtimes(p, st.ModTime(), st.ModTime())
	found, want := 0, rounds // 상태가 바뀐 시각(ctime)은 되돌리지 못하므로 언제나 바로 찾는다
	if ctime(st) == 0 {
		want = 1 // 그것을 모르는 운영체제에서는 한 바퀴 안에 꼭 한 번
	}
	for r := range rounds {
		_, n := build(t, src, core.Scope{}, Options{Prev: first, Round: r})
		if n.Changed != 0 {
			t.Fatalf("크기와 시각이 같은데 바뀌었다고 한다")
		}
		found += len(n.Silent)
	}
	if found != want {
		t.Errorf("말없이 바뀐 파일을 한 바퀴에 %d번 찾았다", found)
	}
}

func TestDBFoldersAreNotCopied(t *testing.T) {
	src := t.TempDir()
	put(t, src, files)
	put(t, src, map[string]string{"var/pg/PG_VERSION": "18", "var/pg/global/pg_control": "x", "var/pg/base/1/1": "x", "var/my/ibdata1": "x", "live/any": "x"})
	tb, _ := build(t, src, core.Scope{}, Options{LiveDBs: []string{filepath.Join(src, "live")}})
	if len(tb.Head.Skipped) != 3 {
		t.Fatalf("DB 폴더를 빼지 않았다: %v", tb.Head.Skipped)
	}
	if ps := tb.Problems(Notes{}, nil); len(ps) != 1 || ps[0].Code != core.ProbSkippedDB || ps[0].Count != 3 {
		t.Errorf("뺀 것을 말하지 않는다: %+v", ps)
	}
	if _, _, err := Build(ctx, filepath.Join(src, "var/pg"), core.ManifestHead{}, Options{}); err != ErrIsDB {
		t.Errorf("DB 폴더를 그대로 백업한다: %v", err)
	}
	link := filepath.Join(t.TempDir(), "링크")
	_ = os.Symlink(filepath.Join(src, "var/pg"), link)
	if _, _, err := Build(ctx, link, core.ManifestHead{}, Options{}); err != ErrIsDB {
		t.Errorf("링크로 고르니 막지 못했다: %v", err)
	}
	// 사람이 직접 빼기로 정했으면 문제로 남기지 않는다
	tb, _ = build(t, src, core.Scope{Exclude: []string{"var", "live"}}, Options{LiveDBs: []string{filepath.Join(src, "live")}})
	if ps := tb.Problems(Notes{}, nil); len(ps) != 0 {
		t.Errorf("%+v", ps)
	}
}

func TestRulesStayInside(t *testing.T) {
	for _, bad := range []string{"../x", "/etc", "", "a/../../b", "[", ".", "a/../b", "a/", "a//b", "./a"} {
		if CheckScope(core.Scope{Exclude: []string{bad}}) == nil {
			t.Errorf("%q를 받았다", bad)
		}
	}
	for _, x := range []struct {
		rule, p string
		want    bool
	}{{"logs/*.log", "logs/a.log", true}, {"logs/*.log", "logs/x/a.log", false}, {"logs", "logs/x/a.log", true}, {"**/*.log", "a/b/c.log", true}, {"**/*.log", "c.log", true}, {"*.log", "a/b.log", false}, {"log", "logs/a", false}} {
		if Match([]string{x.rule}, x.p) != x.want {
			t.Errorf("%s ~ %s: 기대 %v", x.rule, x.p, x.want)
		}
	}
}

func TestDamagedManifest(t *testing.T) {
	src := t.TempDir()
	put(t, src, files)
	tb, _ := build(t, src, core.Scope{}, Options{})
	_ = tb.Settle(context.Background(), src, nil)
	p := filepath.Join(t.TempDir(), "m.gz")
	for _, d := range []int64{1, -1} { // 한 줄이 빠지거나 남는 기록표. 쓸 때 스스로 읽어 보고 알아야 한다
		tb.Head.Entries += d
		if err := tb.Write(p); err == nil {
			t.Error("줄 수가 안 맞는 기록표를 썼다")
		}
		tb.Head.Entries -= d
	}
	if err := tb.Write(p); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	_ = os.WriteFile(p, b[:len(b)/2], 0o600)
	if _, err := Read(p); err == nil {
		t.Error("반만 남은 기록표를 받았다")
	}
	tb.Entries[0].Path = "../밖"
	if _, _, _, err := tb.Compare(ctx, src); err == nil || !strings.Contains(err.Error(), "폴더 밖") {
		t.Errorf("폴더 밖을 가리키는 기록표를 따랐다: %v", err)
	}
}

// 폴더 밖을 가리키는 링크는 사본에 내용이 없다. 어느 운영체제에서 견주든 밖이라고 말해야 한다.
func TestLinkOut(t *testing.T) {
	want := map[string]bool{"a.txt": false, "sub/a.txt": false, "..": true, "../x": true, "/usr": true, "/": true}
	if runtime.GOOS == "windows" {
		for _, to := range []string{`\usr`, `C:\Windows`, `C:x`, `\\서버\공유\x`, `..\x`} {
			want[to] = true
		}
	} else {
		want[`\usr`] = false // 리눅스에서는 그런 이름의 파일이다
	}
	for to, out := range want {
		if linkOut("링크", to) != out {
			t.Errorf("%q: 밖인가 %v", to, !out)
		}
	}
	if linkOut("sub/링크", "../a.txt") || !linkOut("sub/링크", "../../a.txt") {
		t.Error("안쪽 폴더의 링크를 잘못 셌다")
	}
}
