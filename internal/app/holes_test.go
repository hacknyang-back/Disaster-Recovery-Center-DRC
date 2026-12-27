package app

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/drill"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/paper"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/rescue"
)

// 발행 전에 시킨 두 점검(보안, 거짓 초록)이 진짜 엔진으로 찾아낸 길들이다. 고치기 전에는 모두 뚫렸다.

func (w *world) office() string { s, _ := w.a.store(""); return s.ID }

func (w *world) drillOf(snap string) core.Drill {
	w.t.Helper()
	j := w.wait(w.a.Drill(w.item, w.office(), snap))
	d, ok := j.Result.(core.Drill)
	if !ok {
		w.t.Fatalf("시험: %s %s", j.Error, j.Detail)
	}
	return d
}

// mayPrune 은 이 항목의 옛 사본이 정리될 수 있는지다. 문제가 있으면 모두 남아야 한다.
func (w *world) mayPrune(r core.Run) bool {
	k, ok := w.a.keep(r, []engine.Snapshot{{ID: "옛것", Tags: map[string]string{"kind": "folder", "item": r.Item}}})
	return ok && !slices.Contains(k.Always, "옛것")
}

func (w *world) scope(f func(s *core.Scope)) {
	w.t.Helper()
	it, err := w.a.item(w.item)
	must(w.t, err)
	f(&it.Scope)
	must(w.t, w.a.SetItem(w.item, "", it.Scope, it.Goal, it.Schedule))
}

func (w *world) rescue() []rescue.Result { return w.rescueAt(time.Time{}, "") }

func (w *world) tryRescue(at time.Time, pg string) ([]rescue.Result, error) {
	w.t.Helper()
	s, _ := w.a.store("")
	sec, err := w.a.secrets(s)
	must(w.t, err)
	return rescue.Run(ctx, rescue.Options{Paper: paper.Paper{Store: paper.PlaceOf(s), Password: sec.Password.Reveal()}, Engine: w.a.eng, Into: filepath.Join(w.t.TempDir(), "r"), At: at, Bins: map[string]string{"postgres": pg}, Host: drill.Host{Plat: w.a.plat, Programs: w.a.o.Programs}})
}

func (w *world) rescueAt(at time.Time, pg string) []rescue.Result {
	w.t.Helper()
	rs, err := w.tryRescue(at, pg)
	must(w.t, err)
	return rs
}

// quiet 은 크기와 수정 시각을 그대로 두고 내용만 바꾼다.
func quiet(t *testing.T, p, v string) {
	t.Helper()
	st, err := os.Stat(p)
	must(t, err)
	if int64(len(v)) != st.Size() {
		t.Fatal("크기가 같아야 한다")
	}
	must(t, os.WriteFile(p, []byte(v), 0o644))
	must(t, os.Chtimes(p, st.ModTime(), st.ModTime()))
}

func TestQuietChangeReachesTheCopy(t *testing.T) {
	w := newWorld(t)
	w.backup()
	p := filepath.Join(w.src, "주문.txt")
	want := strings.Repeat("취소 한 줄\n", 5000)
	quiet(t, p, want)
	r := w.backup()
	if r.Result != core.ResOK {
		t.Fatalf("%+v", r)
	}
	if d := w.drill(); d.Result != core.ResOK {
		t.Fatalf("%+v", d.Files)
	}
	w.is(core.Proven, "")
	j := w.wait(w.a.Restore(w.item, "", r.Snapshot, "주문.txt", t.TempDir()))
	if b, _ := os.ReadFile(filepath.Join(j.Result.(Restored).Path, "주문.txt")); string(b) != want {
		t.Fatal("초록인데 사본에는 옛 내용이 들어 있다")
	}
	// 늘 바뀌는 파일로 정해 둔 동안 내용만 바뀌었다가, 정한 것을 푼 때
	w.scope(func(s *core.Scope) { s.Volatile = []string{"주문.txt"} })
	w.backup()
	quiet(t, p, strings.Repeat("반품 한 줄\n", 5000))
	w.backup()
	w.scope(func(s *core.Scope) { s.Volatile = nil })
	w.backup()
	if d := w.drill(); d.Result != core.ResOK {
		t.Fatalf("멀쩡한데 빨강이다: %+v", d.Files)
	}
}

func breakNew(t *testing.T, repo string, after time.Time) (n int) {
	_ = filepath.WalkDir(repo, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() || !strings.HasPrefix(strings.TrimPrefix(p, repo), string(filepath.Separator)+"p") {
			return nil
		}
		if i, _ := d.Info(); i.ModTime().Before(after) {
			return nil
		}
		b, _ := os.ReadFile(p)
		for i := 40; i < len(b)-40; i += 97 {
			b[i] ^= 1
		}
		_ = os.Chmod(p, 0o600)
		_ = os.WriteFile(p, b, 0o600)
		n++
		return nil
	})
	return
}

func TestOldCopyCannotVouchForABrokenNewOne(t *testing.T) {
	w := newWorld(t)
	first := w.backup()
	time.Sleep(50 * time.Millisecond)
	at := time.Now()
	put(t, w.src, map[string]string{"새것.txt": strings.Repeat("새 자료\n", 3000)})
	last := w.backup()
	if breakNew(t, w.dst, at) == 0 {
		t.Fatal("망가뜨릴 조각이 없다")
	}
	if d := w.drill(); d.Result == core.ResOK {
		t.Fatal("깨진 사본이 되살아났다")
	}
	w.is(core.Fail, "corrupt")
	if !strings.Contains(w.cell().Reasons[0].Text, "보관할 곳을 새 폴더로") {
		t.Error("깨진 저장소에서 빠져나올 길을 말하지 않는다")
	}
	if d := w.drillOf(first.Snapshot); d.Result != core.ResOK {
		t.Fatalf("옛 사본은 멀쩡해야 한다: %+v", d)
	}
	w.is(core.Fail, "newer_failed")
	if w.mayPrune(last) {
		t.Error("새 사본이 깨졌는데 옛 사본을 정리하려 한다")
	}
	// 한 바퀴를 읽으면 깨진 묶음이 꼭 나온다
	found := false
	for i := 0; i < readRounds && !found; i++ {
		w.wait(w.a.ReadPart(w.office()))
		found = slices.ContainsFunc(w.cell().Reasons, func(r core.Reason) bool { return r.State == core.Fail && r.Code == "corrupt" })
	}
	if !found {
		t.Error("한 바퀴를 다 읽었는데 깨진 것을 모른다")
	}
}

func TestStoreSwappedOrGone(t *testing.T) {
	w := newWorld(t)
	w.backup()
	other := w.dst + "-다른 디스크"
	must(t, os.CopyFS(other, os.DirFS(w.dst))) // 번갈아 쓰는 디스크. 첫 사본까지만 있다
	put(t, w.src, map[string]string{"b.txt": "둘째"})
	w.backup()
	w.drill()
	w.is(core.Proven, "")
	must(t, os.Rename(w.dst, w.dst+"-빼 둔 것"))
	must(t, os.Rename(other, w.dst))
	w.wait(w.a.ReadPart(w.office()))
	w.is(core.Unknown, "copy_gone")
	must(t, os.Rename(w.dst, other)) // 처음 디스크를 다시 꽂았다
	must(t, os.Rename(w.dst+"-빼 둔 것", w.dst))
	w.wait(w.a.ReadPart(w.office()))
	w.is(core.Proven, "")
	must(t, os.RemoveAll(w.dst))
	w.wait(w.a.ReadPart(w.office()))
	if c := w.cell(); c.State == core.Proven {
		t.Errorf("저장소가 통째로 없는데 초록이다: %+v", c)
	}
}

func TestLeftOutIsSaidEverywhere(t *testing.T) {
	w := newWorld(t)
	put(t, w.src, map[string]string{"디비/PG_VERSION": "18", "디비/global/pg_control": "x"})
	first := w.backup()
	must(t, os.RemoveAll(filepath.Join(w.src, "디비")))
	if r := w.backup(); r.Result != core.ResOK {
		t.Fatalf("%+v", r)
	}
	w.drillOf(first.Snapshot)
	w.is(core.Partial, "")
	l, err := w.a.Copies(ctx, w.item, "")
	must(t, err)
	if l[1].Result != string(core.Partial) {
		t.Errorf("사본 목록은 %s", l[1].Result)
	}
	j := w.wait(w.a.Restore(w.item, "", first.Snapshot, "", t.TempDir()))
	if r := j.Result.(Restored); r.OK || !strings.Contains(r.Text, "DB의 폴더 1개") {
		t.Errorf("되살리면서 뺀 것을 말하지 않는다: %+v", r)
	}
	put(t, w.src, map[string]string{"디비/PG_VERSION": "18", "디비/global/pg_control": "x"})
	must(t, os.Symlink("/usr/share", filepath.Join(w.src, "밖")))
	w.backup()
	if r := w.rescue()[0]; r.OK || !strings.Contains(r.Text, "DB의 폴더 1개") || !strings.Contains(r.Text, "링크 1개") {
		t.Errorf("종이로 되살리면서 뺀 것을 말하지 않는다: %+v", r)
	}
}

func TestResultThatCouldNotBeWritten(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("NOT RUN: root는 권한으로 막을 수 없다")
	}
	w := newWorld(t)
	w.backup()
	w.drill()
	w.is(core.Proven, "")
	led := filepath.Join(w.dir, "ledger.jsonl")
	must(t, os.Chmod(led, 0o400))
	breakNew(t, w.dst, time.Time{})
	if j := w.wait(w.a.Drill(w.item, w.office(), "")); j.Error == "" {
		t.Error("결과를 적지 못했는데 됐다고 한다")
	}
	w.is(core.Unknown, "bad_record")
	w.stop()
	w.open() // 다시 켜도 잊지 않는다
	if c := w.cell(); c.State == core.Proven {
		t.Fatalf("%+v", c)
	}
	must(t, os.Chmod(led, 0o600))
	w.stop()
	w.open()
	w.is(core.Unknown, "record_gap")
	w.stop()
	w.open()
	w.is(core.Unknown, "record_gap")
}

func TestCutLedger(t *testing.T) {
	w := newWorld(t)
	w.backup()
	w.drill()
	breakNew(t, w.dst, time.Time{})
	w.drill()
	w.is(core.Fail, "")
	led := filepath.Join(w.dir, "ledger.jsonl")
	b, _ := os.ReadFile(led)
	lines := strings.SplitAfter(strings.TrimSuffix(string(b), "\n"), "\n")
	for name, data := range map[string]string{"마지막 줄을 지움": strings.Join(lines[:len(lines)-1], ""), "마지막 줄이 반만": string(b[:len(b)-30])} {
		w.stop()
		must(t, os.WriteFile(led, []byte(data), 0o600))
		_ = os.WriteFile(led+".head", []byte(fmt.Sprintf(`{"seq":%d,"hash":"sha256:x"}`, len(lines))), 0o600)
		for range 3 {
			w.open()
			if c := w.cell(); c.State != core.Unknown || c.Reasons[0].Code != "record_gap" {
				t.Errorf("%s: %s %+v", name, c.State, c.Reasons)
			}
			w.stop()
		}
	}
	w.open()
}

func TestOnlyWholeCopiesAreTested(t *testing.T) {
	w := newWorld(t)
	good := w.backup()
	s, _ := w.a.store("")
	sec, _ := w.a.secrets(s)
	x, err := w.a.eng.Open(ctx, repoOf(s), sec, engine.OpenOpts{})
	must(t, err)
	_, err = x.Backup(ctx, engine.BackupSpec{ReadFrom: w.src, RecordAs: "/" + w.item, Tags: map[string]string{"item": w.item, "kind": "folder"}}, nil) // 기록표를 넣기 전에 끊긴 사본
	must(t, err)
	_ = x.Close()
	if d := w.drill(); d.Result != core.ResOK || d.From.Snapshot != good.Snapshot {
		t.Errorf("끊긴 사본을 골랐다: %s %+v", d.Result, d.From)
	}
	w.is(core.Proven, "")
	// 온전한 앞의 사본으로 되살리되, 더 새것을 쓰지 못했으니 "됨"이라고 하지 않고 그 까닭을 말한다
	r := w.rescue()
	if len(r) != 1 || r[0].OK || r[0].Snapshot != good.Snapshot || r[0].Files.HashEqual != r[0].Files.Total || !strings.Contains(r[0].Text, "끝까지 저장되지 않아 쓰지 않았습니다") {
		t.Errorf("%+v", r)
	}
}

func TestAskedCopyIsTheOneTested(t *testing.T) {
	w := newWorld(t)
	first := w.backup()
	put(t, w.src, map[string]string{"b.txt": "둘"})
	w.backup()
	a, b := w.a.Drill(w.item, w.office(), ""), w.a.Drill(w.item, w.office(), first.Snapshot)
	if a == b {
		t.Fatal("다른 사본의 시험을 한 일로 합쳤다")
	}
	w.wait(a)
	if d := w.wait(b).Result.(core.Drill); d.From.Snapshot != first.Snapshot {
		t.Errorf("엉뚱한 사본을 시험했다")
	}
}

func TestManyFilesRemoved(t *testing.T) {
	w := newWorld(t)
	for i := range 100 {
		put(t, w.src, map[string]string{fmt.Sprintf("많은 것/%d", i): fmt.Sprint(i)})
	}
	w.backup()
	w.backup()
	w.drill()
	for i := range 50 {
		must(t, os.Remove(filepath.Join(w.src, "많은 것", fmt.Sprint(i))))
	}
	if r := w.backup(); !r.SuddenChange || r.Changed != 50 {
		t.Errorf("105개 가운데 50개를 지웠는데 이상하다고 하지 않는다: %+v", r)
	}
	w.is(core.Due, "sudden_change")
}

func TestRulesMeanTheSameToBoth(t *testing.T) {
	w := newWorld(t)
	put(t, w.src, map[string]string{"뒤 공백 /a": "1", "뒤 공백/b": "2", "D/x": "3"})
	w.scope(func(s *core.Scope) { s.Exclude = []string{"뒤 공백 ", "D/../로그/"} })
	w.backup()
	if d := w.drill(); d.Result != core.ResOK || d.Files.HashEqual != 6 {
		t.Errorf("기록표와 엔진이 규칙을 다르게 읽었다: %+v", d.Files)
	}
}

func TestSourceBecomesALink(t *testing.T) {
	w := newWorld(t)
	l := filepath.Join(t.TempDir(), "지금 판")
	must(t, os.Symlink(w.src, l))
	if _, err := w.a.AddFolder(l, ""); err == nil || !strings.Contains(err.Error(), w.src) {
		t.Errorf("링크를 받았거나, 진짜 경로를 알려 주지 않는다: %v", err)
	}
	w.backup()
	must(t, os.Rename(w.src, w.src+"2"))
	must(t, os.Symlink(w.src+"2", w.src))
	if r := w.backup(); r.Result != core.ResFailed || r.Problems[0].Code != "root_is_link" {
		t.Errorf("%+v", r)
	}
}

func TestStateFolderNeverGetsIn(t *testing.T) {
	w := newWorld(t)
	w.stop()
	root := filepath.Dir(w.dir)
	a, err := Open(Options{Dir: filepath.Join(root, "집", "노아 상태"), Engine: os.Getenv("DRC_TEST_KOPIA"), Programs: bin})
	must(t, err)
	defer a.Close()
	put(t, filepath.Join(root, "집"), map[string]string{"일.txt": "일"})
	id, err := a.AddFolder(filepath.Join(root, "집"), "")
	must(t, err)
	must(t, a.SetItem(id, "", core.Scope{}, core.Goal{}, core.Schedule{Full: "manual"}))
	if it, _ := a.item(id); !slices.Contains(it.Scope.Exclude, "노아 상태") {
		t.Errorf("칸을 비우니 비밀이 든 폴더가 사본에 들어간다: %+v", it.Scope)
	}
	if a.SetItem(id, "", core.Scope{Exclude: slices.Repeat([]string{strings.Repeat("가", 300)}, 1)}, core.Goal{}, core.Schedule{Full: "manual"}) != nil {
		t.Error("보통 길이의 이름을 거절했다")
	}
	var long []string
	for i := range 200 {
		long = append(long, strings.Repeat("가", 300)+fmt.Sprint(i))
	}
	if a.SetItem(id, "", core.Scope{Exclude: long}, core.Goal{}, core.Schedule{Full: "manual"}) == nil {
		t.Error("기록 한 줄에 못 들어갈 만큼 긴 규칙을 받았다")
	}
}

func TestPasswordIsNeverReplaced(t *testing.T) {
	d := t.TempDir()
	if bin == "" {
		t.Skip("NOT RUN: DRC_TEST_KOPIA에 엔진의 경로를 적어야 한다")
	}
	a, err := Open(Options{Dir: filepath.Join(d, "s"), Engine: os.Getenv("DRC_TEST_KOPIA"), Programs: bin})
	must(t, err)
	defer a.Close()
	must(t, a.plat.SaveSecret(passwordName, []byte("old")))
	p := filepath.Join(d, "s", "secrets", passwordName)
	must(t, os.Chmod(p, 0o644)) // 남이 볼 수 있어 읽기를 거절하는 상태
	if _, err := a.AddOffice(ctx, filepath.Join(d, "repo")); err == nil {
		t.Error("암호를 읽지 못했는데 계속했다")
	}
	if b, _ := os.ReadFile(p); string(b) != "old" {
		t.Error("있던 암호를 덮었다. 전의 사본을 영영 못 연다")
	}
}

func TestRescueSavesWhatItCan(t *testing.T) {
	w := newWorld(t)
	w.backup()
	d := t.TempDir()
	put(t, d, map[string]string{"둘째/a.txt": strings.Repeat("다른 자료\n", 100)})
	id, err := w.a.AddFolder(filepath.Join(d, "둘째"), "")
	must(t, err)
	j := w.wait(w.a.Backup(id))
	snap := j.Result.(core.Run).Snapshot
	s, _ := w.a.store("")
	sec, _ := w.a.secrets(s)
	x, err := w.a.eng.Open(ctx, repoOf(s), sec, engine.OpenOpts{})
	must(t, err)
	junk := t.TempDir() // 둘째 항목의 기록 사본만 못 쓰게 된 것처럼
	put(t, junk, map[string]string{drill.ManifestName: "깨짐", drill.TargetName: "{}"})
	_, err = x.Backup(ctx, engine.BackupSpec{ReadFrom: junk, RecordAs: "/drc-records", Tags: map[string]string{"item": id, "kind": "records", "for": snap}}, nil)
	must(t, err)
	_ = x.Close()
	rs := w.rescue()
	if len(rs) != 2 {
		t.Fatalf("%+v", rs)
	}
	for _, r := range rs {
		if r.Item == w.item && !r.OK {
			t.Errorf("멀쩡한 항목까지 못 살렸다: %+v", r)
		}
		if r.Item == id {
			if b, _ := os.ReadFile(filepath.Join(r.Path, "a.txt")); r.OK || len(b) == 0 || !strings.Contains(r.Text, "확인하지 못했습니다") {
				t.Errorf("자료는 되살리고 확인은 못 했다고 해야 한다: %+v", r)
			}
			if st, _ := os.Stat(r.Path); st.Mode().Perm() != 0o700 {
				t.Errorf("되살린 폴더를 남이 볼 수 있다: %v", st.Mode())
			}
		}
	}
}

func TestOldPaperDoesNotVouchForTheNew(t *testing.T) {
	w := newWorld(t)
	w.backup()
	_, old, err := w.a.MakePaper("")
	must(t, err)
	_, now, err := w.a.MakePaper("")
	must(t, err)
	tail := func(p paper.Paper) string { return p.ID[len(p.ID)-4:] }
	l := paper.Lines(now.Password)
	typed := strings.Join(slices.Concat(l...), " ")
	if _, err := w.a.OpenByPaper(ctx, tail(old), typed, "", ""); err == nil {
		t.Error("옛 종이로 열고 새 종이를 확인했다고 한다")
	}
	for _, bad := range []string{"", "a", tail(old)} {
		x, _ := w.a.AskPaper()
		if w.a.ConfirmPaper(paper.Group(now.Password, x[0]), paper.Group(now.Password, x[1]), bad) == nil {
			t.Errorf("번호 %q를 받았다", bad)
		}
	}
	x, _ := w.a.AskPaper()
	must(t, w.a.ConfirmPaper(paper.Group(now.Password, x[0]), paper.Group(now.Password, x[1]), " "+strings.ToUpper(tail(now))))
	_, err = w.a.OpenByPaper(ctx, tail(now), typed, "", "")
	must(t, err)
	if v := w.a.Verdict().Paper; v.State != "ok" {
		t.Errorf("%+v", v)
	}
}

func TestPaperWithManyItems(t *testing.T) {
	w := newWorld(t)
	must(t, w.a.change(func(c *core.Target) error {
		for i := range 300 {
			it := c.Items[0]
			it.ID, it.Name = fmt.Sprintf("i_many%d", i), strings.Repeat("긴 이름 ", 20)
			c.Items = append(c.Items, it)
		}
		return nil
	}))
	page, p, err := w.a.MakePaper("")
	must(t, err)
	if len(p.Items) != 301 || !strings.Contains(page, "i_many299") {
		t.Error("종이의 글자에서는 항목이 빠지면 안 된다")
	}
	if _, err := json.Marshal(p); err != nil {
		t.Fatal(err)
	}
}
