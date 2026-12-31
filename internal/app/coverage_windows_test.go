package app

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	win "golang.org/x/sys/windows"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/manifest"
	sheet "github.com/hacknyang-back/Disaster-Recovery-Center-DRC/packaging/windows/answer"
)

func TestWindowsCoverage(t *testing.T) {
	o := newOffice(t)
	src := t.TempDir()
	put(t, src, map[string]string{"일반": "a", "잠김": "b", "권한": "c", "제외": "d", "변경": "e"})
	for i := range 10 {
		must(t, os.WriteFile(filepath.Join(src, fmt.Sprint(i)), []byte("x"), 0600))
	}
	first := as[core.Run](t, o.job("/api/setup", map[string]string{"folder": src, "store": filepath.Join(t.TempDir(), "store")}).Result)
	if first.Result != core.ResOK {
		t.Fatal("초기 백업 실패")
	}
	must(t, o.a.change(func(target *core.Target) error {
		target.Items[0].Scope.Exclude = []string{"제외", "나중에"}
		return nil
	}))
	for i := range 10 {
		must(t, os.Remove(filepath.Join(src, fmt.Sprint(i))))
	}
	must(t, os.Mkdir(filepath.Join(src, "추가"), 0700))
	must(t, os.Mkdir(filepath.Join(src, "나중에"), 0700))
	lock, err := sheet.Lock(filepath.Join(src, "잠김"))
	must(t, err)
	defer win.CloseHandle(lock)
	denied := filepath.Join(src, "권한")
	must(t, sheet.Deny(denied))
	defer openAgain(denied)
	r := as[core.Run](t, o.job("/api/backup", map[string]string{"item": first.Item}).Result)
	if r.Result != core.ResPartial || !r.SuddenChange || r.Snapshot == "" {
		t.Fatalf("누락 또는 급감이 표시되지 않음 %s %+v", r.Result, r.Problems)
	}
	var state struct {
		Protection map[string]struct {
			coverage
			Good string `json:"good"`
		}
	}
	must(t, o.web("GET", "/api/state", nil, &state))
	f := state.Protection[first.Item]
	if f.Good == "" || f.Snapshot != r.Snapshot || !slices.Equal(f.NewFolders.Sample, []string{"추가"}) || f.Excluded.Count != 2 || !slices.Contains(f.Locked.Sample, "잠김") || !slices.Contains(f.Denied.Sample, "권한") || f.Deleted != 10 {
		t.Fatalf("화면에 올린 기록 %+v", f)
	}
	j := o.job("/api/restore", map[string]string{"item": r.Item, "store": r.Store, "snapshot": r.Snapshot, "parent": t.TempDir()})
	restored := as[Restored](t, j.Result)
	if restored.Path == "" || restored.OK {
		t.Fatal("빠진 사본의 판정", j.Error)
	}
	for _, name := range []string{"잠김", "제외", "권한"} {
		if _, err := os.Stat(filepath.Join(restored.Path, name)); !os.IsNotExist(err) {
			t.Fatal("담지 않은 이름이 나타났다", name)
		}
	}
}
func TestWindowsChanging(t *testing.T) {
	src := t.TempDir()
	put(t, src, map[string]string{"변경": "원본", "삭제": "원본"})
	tb, n, err := manifest.Build(t.Context(), src, core.ManifestHead{Scope: core.Scope{Path: src}}, manifest.Options{})
	must(t, err)
	must(t, os.WriteFile(filepath.Join(src, "변경"), []byte("길이가 다름"), 0600))
	must(t, os.Remove(filepath.Join(src, "삭제")))
	must(t, os.Mkdir(filepath.Join(src, "새 폴더"), 0700))
	must(t, tb.Settle(t.Context(), src, nil))
	problems := tb.Problems(n, nil)
	if len(problems) != 1 || problems[0].Code != core.ProbChanging || problems[0].Count != 3 {
		t.Fatal(problems)
	}
}
