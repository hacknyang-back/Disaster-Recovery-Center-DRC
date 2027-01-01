package app

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	win "golang.org/x/sys/windows"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/manifest"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform/windows"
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
	// 같은 부모 권한을 물려받은 별도 시험 폴더로 일치/미확인/스트림 차이를 구분한다.
	other := t.TempDir()
	entries, err := os.ReadDir(src)
	must(t, err)
	for _, e := range entries {
		must(t, copyFile(filepath.Join(src, e.Name()), filepath.Join(other, e.Name())))
	}
	check := func(snapshot, want string) {
		t.Helper()
		v := Restored{OK: true, Path: other, Snapshot: snapshot, Quality: "limited", Files: core.FileCompare{Total: first.Files, HashEqual: first.Files}}
		o.a.restoreCreated(t.Context(), first.Item, v)
		o.a.checkAttributes(t.Context(), first.Item, &v)
		describeRestore(&v, nil)
		if v.Quality != want {
			t.Fatal(v.Text)
		}
	}
	check("old", "limited")
	check(first.Snapshot, "limited") // 자료만 복사한 새 파일은 수정 시각이 다르다
	for _, e := range entries {
		info, err := e.Info()
		must(t, err)
		must(t, os.Chtimes(filepath.Join(other, e.Name()), info.ModTime(), info.ModTime()))
	}
	check(first.Snapshot, "complete")
	must(t, os.WriteFile(filepath.Join(other, "일반")+":memo", []byte("추가"), 0600))
	check(first.Snapshot, "limited")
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
	// TestOfficeByAnswerKey와 같은 두 환경을 엄격히 구분한다.
	// 관리자 NTFS 시험에서는 VSS가 잠긴 파일을 실제로 복원해야 한다.
	frozen := win.GetCurrentProcessToken().IsElevated()
	if os.Getenv("DRC_TEST_ADMIN") == "1" && !frozen {
		t.Fatal("관리자 시험 환경 아님")
	}
	wantLocked := []string{"잠김"}
	if frozen {
		wantLocked = nil
	}
	if f.Locked.Count != len(wantLocked) || !slices.Equal(f.Locked.Sample, wantLocked) {
		t.Fatal("VSS와 잠금 안내 불일치", f.Locked)
	}
	if f.Good == "" || f.Snapshot != r.Snapshot || !slices.Equal(f.NewFolders.Sample, []string{"추가"}) || f.Excluded.Count != 2 || !slices.Contains(f.Denied.Sample, "권한") || f.Deleted != 10 {
		t.Fatalf("화면에 올린 기록 %+v", f)
	}
	j := o.job("/api/restore", map[string]string{"item": r.Item, "store": r.Store, "snapshot": r.Snapshot, "parent": t.TempDir()})
	restored := as[Restored](t, j.Result)
	if restored.Path == "" || restored.OK {
		t.Fatal("빠진 사본의 판정", j.Error)
	}
	if frozen {
		got, e := os.ReadFile(filepath.Join(restored.Path, "잠김"))
		if e != nil || string(got) != "b" {
			t.Fatal("VSS로 담은 잠긴 파일 복원 불일치")
		}
	}
	for _, name := range append(wantLocked, "제외", "권한") {
		if _, err := os.Stat(filepath.Join(restored.Path, name)); !os.IsNotExist(err) {
			t.Fatal("담지 않은 이름이 나타났다", name)
		}
	}
}
func TestWindowsMassRenameAndEmptyStore(t *testing.T) {
	o := newOffice(t)
	src := t.TempDir()
	store := filepath.Join(t.TempDir(), "repo")
	for i := range 8 {
		must(t, os.WriteFile(filepath.Join(src, fmt.Sprint(i)), []byte{byte(i)}, 0600))
	}
	first := as[core.Run](t, o.job("/api/setup", map[string]string{"folder": src, "store": store}).Result)
	if first.Result != core.ResOK {
		t.Fatal("initial")
	}
	for i := range 8 {
		must(t, os.Rename(filepath.Join(src, fmt.Sprint(i)), filepath.Join(src, fmt.Sprintf("new%d", i))))
	}
	backup := func() Job { return o.job("/api/backup", map[string]string{"item": first.Item}) }
	changed := as[core.Run](t, backup().Result)
	if !changed.SuddenChange || changed.Files != 8 || changed.Snapshot == "" {
		t.Fatal("mass rename")
	}
	status := o.a.coverageOf(o.a.State())[first.Item]
	if status.GoodID != first.Snapshot || status.Deleted != 8 {
		t.Fatal("lost previous recovery point")
	}
	must(t, os.Rename(store, store+"-offline"))
	if j := backup(); j.Error == "" {
		t.Fatal("absent store")
	}
	must(t, os.Mkdir(store, 0700))
	marker := func() [32]byte {
		root, e := os.OpenRoot(store)
		must(t, e)
		defer root.Close()
		v, _, e := windows.Metadata(root, ".")
		must(t, e)
		return v
	}
	before := marker()
	if j := backup(); j.Error == "" {
		t.Fatal("empty store accepted")
	}
	contents, e := os.ReadDir(store)
	must(t, e)
	if len(contents) != 0 || before != marker() {
		t.Fatal("initialized replacement store")
	}
	must(t, os.Remove(store))
	must(t, os.Rename(store+"-offline", store))
	j := o.job("/api/restore", map[string]string{"item": first.Item, "store": first.Store, "snapshot": first.Snapshot, "parent": t.TempDir()})
	if j.Error != "" {
		t.Fatal("previous version")
	}
	restored := as[Restored](t, j.Result)
	if !restored.OK || restored.Files.HashEqual != 8 {
		t.Fatal("missing old files")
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

func TestWindowsSilentOmission(t *testing.T) {
	tb := &manifest.Table{Entries: []manifest.Entry{{Type: "d"}, {Type: "f"}, {Type: "f"}, {Type: "l"}, {Type: "f", Why: manifest.WhyChanging}}}
	var r core.Run
	checkStoredCount(tb, engine.Snapshot{Files: 2}, &r)
	if len(r.Problems) != 0 {
		t.Fatal("폴더나 링크를 빠진 파일로 셈")
	}
	checkStoredCount(tb, engine.Snapshot{Files: 1}, &r)
	if len(r.Problems) != 1 || r.Problems[0].Code != core.ProbUnreadable || r.Problems[0].Count != 1 {
		t.Fatal("개수 불일치 누락")
	}
	checkStoredCount(tb, engine.Snapshot{Failed: 2}, &r)
	if len(r.Problems) != 1 || r.Problems[0].Count != 2 {
		t.Fatal("중복 또는 과소 집계")
	}
}
