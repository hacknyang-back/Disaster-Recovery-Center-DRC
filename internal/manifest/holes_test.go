package manifest

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
)

// 발행 전 점검이 찾아낸 길들이다.

func TestEmptyIsMissing(t *testing.T) {
	d, out := t.TempDir(), t.TempDir()
	put(t, d, map[string]string{"있음/속/a": "a", "빈 파일": "", "빈 것뿐/a": "", "빈 것뿐/b/c": ""})
	put(t, out, map[string]string{"a": "밖의 것"})
	_ = os.MkdirAll(filepath.Join(d, "빈 폴더뿐", "속", "속"), 0o755)
	_ = os.Symlink(out, filepath.Join(d, "밖"))
	_ = os.Symlink("있음", filepath.Join(d, "안"))
	must := []string{"있음", "있음/속/a", "안", "빈 파일", "빈 것뿐", "빈 폴더뿐", "없음", "밖", "밖/a"}
	if got := Missing(d, must); !slices.Equal(got, must[3:]) {
		t.Errorf("%v", got)
	}
}

func TestRemovedFilesAreChanges(t *testing.T) {
	src := t.TempDir()
	put(t, src, files)
	first, _ := build(t, src, core.Scope{}, Options{})
	_ = os.RemoveAll(filepath.Join(src, "sub"))
	_ = os.Remove(filepath.Join(src, "a.txt"))
	if _, n := build(t, src, core.Scope{}, Options{Prev: first}); n.Changed != 2 {
		t.Errorf("없어진 파일 둘을 %d개로 셌다", n.Changed)
	}
	if _, n := build(t, src, core.Scope{Exclude: []string{"logs", "sub", "a.txt"}}, Options{Prev: first}); n.Changed != 0 {
		t.Errorf("사람이 뺀 것을 없어졌다고 셌다: %d", n.Changed)
	}
}

// 늘 바뀌는 파일로 정해 두었다가 풀면, 그동안 내용만 바뀐 것을 모른다. 모른다고 말해야 엔진이 다시 읽는다.
func TestUnsureWhenThePastIsUnknown(t *testing.T) {
	src := t.TempDir()
	put(t, src, files)
	first, _ := build(t, src, core.Scope{Volatile: []string{"logs"}}, Options{})
	if _, n := build(t, src, core.Scope{}, Options{Prev: first}); !n.Unsure {
		t.Error("지난 내용을 모르는데 안다고 한다")
	}
}

func TestVolatileButAbsent(t *testing.T) {
	src := t.TempDir()
	put(t, src, files)
	tb, _ := build(t, src, core.Scope{Volatile: []string{"logs"}}, Options{})
	_ = tb.Settle(context.Background(), src, nil)
	dst := copyTree(t, src)
	_ = os.Remove(filepath.Join(dst, "logs/app.log"))
	if c, _ := compare(t, tb, dst); c.Unreadable != 1 || c.Volatile != 0 {
		t.Errorf("사본에 아예 없는 파일을 정해 둔 것이라고 넘겼다: %+v", c)
	}
	_ = os.Remove(filepath.Join(src, "logs/app.log")) // 백업 도중에 원본에서 사라진 것은 괜찮다
	_ = tb.Settle(context.Background(), src, nil)
	if c, _ := compare(t, tb, dst); c.Unreadable != 0 || c.Volatile != 0 || c.Extra != 0 {
		t.Errorf("%+v", c)
	}
}

func TestSaysWhatIsNotInTheCopy(t *testing.T) {
	src := t.TempDir()
	put(t, src, files)
	put(t, src, map[string]string{"var/pg/PG_VERSION": "18", "var/pg/global/pg_control": "x"})
	for n, to := range map[string]string{"안": "a.txt", "sub/안": "../a.txt", "전체 경로": "/usr", "밖": "../x", "sub/밖": "../../x"} {
		_ = os.Symlink(to, filepath.Join(src, n))
	}
	tb, _ := build(t, src, core.Scope{}, Options{})
	_ = tb.Settle(context.Background(), src, nil)
	dst := filepath.Join(t.TempDir(), "r")
	_ = os.Mkdir(dst, 0o755)
	for _, e := range tb.Entries {
		p := filepath.Join(dst, e.Path)
		switch e.Type {
		case "d":
			_ = os.MkdirAll(p, 0o755)
		case "l":
			to, _ := os.Readlink(filepath.Join(src, e.Path))
			_ = os.Symlink(to, p)
		default:
			b, _ := os.ReadFile(filepath.Join(src, e.Path))
			put(t, dst, map[string]string{e.Path: string(b)})
		}
	}
	if c, _ := compare(t, tb, dst); c.LinksOut != 3 || c.SkippedDB != 1 || c.Mismatch+c.Missing != 0 {
		t.Errorf("%+v", c)
	}
}

func TestFileTurnsIntoPipe(t *testing.T) {
	p := filepath.Join(t.TempDir(), "p")
	if err := mkfifo(p); err != nil {
		t.Skip("NOT RUN:", err)
	}
	done := make(chan error, 1)
	go func() { _, err := hashFile(ctx, p); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Error("파이프를 파일로 읽었다")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("파이프 앞에서 멈췄다")
	}
	c, stop := context.WithCancel(ctx)
	stop()
	if _, err := hashFile(c, "/dev/null"); err == nil {
		t.Error("멈추라고 했는데 읽었다")
	}
}

func TestManifestLimits(t *testing.T) {
	src := t.TempDir()
	put(t, src, files)
	tb, _ := build(t, src, core.Scope{}, Options{})
	_ = tb.Settle(context.Background(), src, nil)
	p := filepath.Join(t.TempDir(), "m.gz")
	for i := range 4300 { // 전에는 여기서 머리 줄이 한도를 넘어 되살리지도 못했다
		tb.Head.Skipped = append(tb.Head.Skipped, fmt.Sprintf("%s-%d", strings.Repeat("긴", 80), i))
	}
	if err := tb.Write(p); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(p); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		tb.Head.Skipped = append(tb.Head.Skipped, tb.Head.Skipped...)
	}
	if err := tb.Write(p); err == nil { // 못 읽을 만큼 길면 백업할 때 실패해야 한다
		t.Error("다시 읽지 못할 기록표를 썼다")
	}
	// 작은 파일이 메모리를 다 쓰게 만드는 기록표
	f, _ := os.Create(p)
	z := gzip.NewWriter(f)
	tb.Head.Skipped, tb.Head.Entries = nil, 3
	_ = json.NewEncoder(z).Encode(tb.Head)
	for range 1_000_000 {
		_, _ = z.Write([]byte(`{"p":"a","t":"f"}` + "\n"))
	}
	_ = z.Close()
	_ = f.Close()
	if _, err := Read(p); err == nil || !strings.Contains(err.Error(), "깁니다") {
		t.Errorf("%v", err)
	}
}

// 로그 폴더를 "늘 바뀌는 것"으로 정해 두었으면, 백업하는 사이에 그 안에서 파일이 생기고 없어지는 것도 괜찮아야 한다.
func TestVolatileFolderMayComeAndGo(t *testing.T) {
	src := t.TempDir()
	put(t, src, files)
	put(t, src, map[string]string{"logs/old/1.log": "1"})
	tb, _ := build(t, src, core.Scope{Volatile: []string{"logs"}}, Options{})
	put(t, src, map[string]string{"logs/new/2.log": "2"})
	dst := copyTree(t, src) // 엔진은 그사이의 모습을 담았다
	_ = os.RemoveAll(filepath.Join(src, "logs/old"))
	_ = tb.Settle(context.Background(), src, nil)
	if c, _ := compare(t, tb, dst); c.Changing+c.Unreadable+c.Extra+c.Missing+c.Mismatch != 0 {
		t.Errorf("%+v", c)
	}
	put(t, dst, map[string]string{"밖.txt": "x"})
	if c, _ := compare(t, tb, dst); c.Extra != 1 {
		t.Errorf("정해 두지 않은 것까지 넘겼다: %+v", c)
	}
}

func TestCandidateNamesAreLiteral(t *testing.T) {
	name := `로그[1]*?\.txt`
	run := core.Run{Problems: []core.Problem{{Code: core.ProbChanging, Count: 1, Sample: []string{name}}}}
	got := Candidates([]core.Run{run, run}, core.Scope{})
	if len(got) != 1 || !Match(got, name) || Match(got, "로그1abc") {
		t.Errorf("%q", got)
	}
}

// 늘 바뀌는 파일은 견주지 않는다. 그래도 읽히지 않아 담기지 않은 것은 말한다. 말하지 않으면 엔진이 옛 내용을 이어 담고 초록이 된다.
func TestVolatileButUnreadable(t *testing.T) {
	src := t.TempDir()
	put(t, src, map[string]string{"logs/a.log": "하나", "logs/b.log": "둘"})
	p := filepath.Join(src, "logs/a.log")
	if err := os.Chmod(p, 0); err != nil {
		t.Fatal(err)
	}
	if f, err := os.Open(p); err == nil {
		_ = f.Close()
		t.Skip("NOT RUN: 이 계정은 무엇이든 읽는다")
	}
	tb, _ := build(t, src, core.Scope{Volatile: []string{"logs"}}, Options{})
	if err := tb.Settle(context.Background(), src, nil); err != nil {
		t.Fatal(err)
	}
	if u := tb.Unread(); len(u) != 1 || u[0] != "logs/a.log" {
		t.Fatalf("못 읽은 것을 말하지 않는다: %v", u)
	}
	for _, e := range tb.Entries {
		if e.Path == "logs/b.log" && (!e.Vol || e.Why != "") {
			t.Errorf("%+v", e)
		}
	}
}
