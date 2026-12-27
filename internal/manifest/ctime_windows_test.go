package manifest

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
)

// 크기와 수정 시각을 그대로 두고 내용만 바꾼 파일을 ChangeTime으로 언제나 바로 알아챈다. 30번 모두 찾아야 통과다.
func TestQuietChangeIsSeenEveryTime(t *testing.T) {
	d := t.TempDir()
	p := filepath.Join(d, "장부.txt")
	old := time.Now().Add(-48 * time.Hour).Truncate(time.Second)
	put := func(s string) {
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	build := func(prev *Table, round int) (*Table, Notes) {
		stop, err := WatchChangeTime(d)
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
		b, n, err := Build(context.Background(), d, core.ManifestHead{Item: "x", AsOf: time.Now().Add(time.Hour)}, Options{Prev: prev, Round: round})
		if err != nil {
			t.Fatal(err)
		}
		if b.Entries[0].Chg == 0 {
			t.Fatal("ChangeTime을 읽지 못했다. Go의 안쪽 이름이 바뀌었는지 본다(fileID)")
		}
		return b, n
	}
	found := 0
	for i := range rounds {
		put("천 원")
		a, _ := build(nil, i)
		time.Sleep(20 * time.Millisecond)
		put("만 원")
		if _, n := build(a, i); len(n.Silent) == 1 {
			found++
		}
	}
	if found != rounds {
		t.Fatalf("몰래 바뀐 파일을 %d번 가운데 %d번만 찾았다", rounds, found)
	}
}

// 훑은 뒤 파일이 정션으로 바뀌어도 따라가지 않는다.
func TestOpenPlainStopsAtJunction(t *testing.T) {
	d := t.TempDir()
	out := filepath.Join(d, "밖")
	if err := os.Mkdir(out, 0o700); err != nil {
		t.Fatal(err)
	}
	l := filepath.Join(d, "정션")
	if b, err := exec.Command("cmd", "/c", "mklink", "/J", l, out).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, b)
	}
	if f, err := openPlain(l); err == nil {
		f.Close()
		t.Fatal("정션을 따라갔다")
	}
	p := filepath.Join(d, "보통")
	if err := os.WriteFile(p, []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	if h, err := hashFile(context.Background(), p); err != nil || h != hashText("a") {
		t.Fatal(h, err)
	}
}
