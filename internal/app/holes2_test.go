package app

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/text/unicode/norm"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/rescue"
)

// 두 번째 "거짓 초록" 점검이 찾아낸 길들이다. 앞의 다섯은 정말로 초록이 나왔고, 나머지는 한번 빠지면 나올 수 없던 자리다.

func TestRescueSaysWhatHasNoCopy(t *testing.T) {
	w := newWorld(t)
	w.backup()
	other := w.src + " 둘째"
	put(t, other, map[string]string{"a": "a"})
	_, err := w.a.AddFolder(other, "둘째")
	must(t, err)
	w.backup() // 둘째는 한 번도 백업하지 않았다
	rs := w.rescue()
	if len(rs) != 2 || !rs[0].OK || rs[1].OK || rs[1].Name != "둘째" || !strings.Contains(rs[1].Text, "사본이 없습니다") {
		t.Fatalf("사본 없는 항목을 말하지 않는다: %+v", rs)
	}
}

func copyDir(t *testing.T, from, to string) {
	t.Helper()
	if b, err := exec.Command("cp", "-a", from, to).CombinedOutput(); err != nil {
		t.Fatalf("%s", b)
	}
}

// 상태 폴더를 옛것으로 되돌리면, 그 뒤의 실패를 잊고 초록이 돌아왔다.
func TestOldStateComesBack(t *testing.T) {
	w := newWorld(t)
	w.backup()
	w.drill()
	w.is(core.Proven, "")
	w.stop()
	old := w.dir + "-옛것"
	copyDir(t, w.dir, old)
	w.open()
	put(t, w.src, map[string]string{"b.txt": "둘째"})
	at := time.Now()
	w.backup()
	breakNew(t, w.dst, at)
	w.drill()
	w.is(core.Fail, "")
	w.stop()
	must(t, os.RemoveAll(w.dir))
	must(t, os.Rename(old, w.dir))
	w.open()
	w.wait(w.a.ReadPart(w.office()))
	if c := w.cell(); c.State == core.Proven {
		t.Fatalf("우리가 모르는 사본이 저장소에 있는데 초록이다: %+v", c)
	}
	put(t, w.src, map[string]string{"c.txt": "셋째"})
	w.backup()
	w.drill()
	if c := w.cell(); c.State == core.Unknown {
		t.Fatalf("다시 되살려 봤는데 풀리지 않는다: %+v", c.Reasons)
	}
}

func TestStorePathChangedByHand(t *testing.T) {
	w := newWorld(t)
	w.backup()
	w.drill()
	w.is(core.Proven, "")
	w.stop()
	p := filepath.Join(w.dir, "target.json")
	b, err := os.ReadFile(p)
	must(t, err)
	must(t, os.WriteFile(p, bytes.ReplaceAll(b, []byte(w.dst), []byte(w.dst+"-다른 곳")), 0o600))
	w.open()
	w.is(core.Unknown, "store_moved")
}

// 번갈아 쓰는 디스크: 엔진은 그 디스크의 마지막 사본에 견주고 우리는 우리 기록표에 견준다. 둘이 다르면 옛 내용이 저장됐다.
func TestSwappedDiskGetsNewContent(t *testing.T) {
	w := newWorld(t)
	w.backup()
	other := w.dst + "-다른 디스크"
	copyDir(t, w.dst, other)
	p := filepath.Join(w.src, "주문.txt")
	want := strings.Repeat("취소 한 줄\n", 5000)
	quiet(t, p, want)
	w.backup()
	must(t, os.Rename(w.dst, w.dst+"-빼 둔 것"))
	must(t, os.Rename(other, w.dst))
	r := w.backup()
	if d := w.drillOf(r.Snapshot); d.Result != core.ResOK {
		t.Fatalf("%+v", d.Files)
	}
	j := w.wait(w.a.Restore(w.item, "", r.Snapshot, "주문.txt", t.TempDir()))
	if b, _ := os.ReadFile(filepath.Join(j.Result.(Restored).Path, "주문.txt")); string(b) != want {
		t.Fatal("바꿔 꽂은 디스크에 옛 내용이 들어갔다")
	}
}

// 홈 폴더를 지키면 노아의 상태 폴더와 시험 폴더가 그 안에 있다. 전에는 시험이 영영 시작되지 않았다.
func TestHomeFolderCanTurnGreen(t *testing.T) {
	w := newWorld(t)
	must(t, w.a.RemoveItem(w.item))
	home := filepath.Dir(w.dir)
	must(t, os.Rename(filepath.Dir(w.dst), home+"-디스크"))
	t.Cleanup(func() { _ = os.RemoveAll(home + "-디스크") })
	_, _, err := w.a.MoveOffice(ctx, filepath.Join(home+"-디스크", "새 노아"))
	must(t, err)
	w.item, err = w.a.AddFolder(home, "홈")
	must(t, err)
	if r := w.backup(); r.Result != core.ResOK {
		t.Fatalf("%+v", r)
	}
	d := w.drill()
	if d.Result != core.ResOK || !d.Isolation.Proved {
		t.Fatalf("%+v %+v", d.Problems, d.Files)
	}
	w.is(core.Proven, "")
}

func (w *world) queued() (out []string) {
	w.a.mu.Lock()
	defer w.a.mu.Unlock()
	for _, j := range w.a.jobs {
		out = append(out, j.Kind)
	}
	return
}

// settle 은 일정이 넣은 일이 다 끝날 때까지 기다린다.
// away 는 날마다 하는 백업의 때를 지금에서 가장 먼 시각으로 옮긴다. 자정부터 새벽 2시 사이에 돌리면, 두 시간 뒤로 갈 때 정해 둔 백업이 끼어들어 시험이 떨어졌다.
func (w *world) away() {
	w.t.Helper()
	must(w.t, w.a.change(func(q *core.Target) error {
		q.Items[0].Schedule.Full = fmt.Sprintf("daily@%02d:00", w.now.In(core.KST).Add(12*time.Hour).Hour())
		return nil
	}))
}

func (w *world) settle() {
	w.t.Helper()
	for range 3600 { // 바쁜 컴퓨터에서는 DB를 켜고 끄는 데만 1분이 넘기도 한다
		if len(w.queued()) == 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	w.t.Fatal("일이 끝나지 않는다")
}

func (w *world) copies() int {
	l, err := w.a.Copies(ctx, w.item, "")
	must(w.t, err)
	return len(l)
}

func TestBrokenRecordsHaveAWayOut(t *testing.T) {
	w := newWorld(t)
	w.backup()
	w.drill()
	if _, err := w.a.ResetRecords(); err == nil {
		t.Fatal("멀쩡한 기록장을 지웠다")
	}
	w.stop()
	led := filepath.Join(w.dir, "ledger.jsonl")
	b, _ := os.ReadFile(led)
	must(t, os.WriteFile(led, bytes.Replace(b, []byte(`"backup"`), []byte(`"backuq"`), 1), 0o600))
	w.open()
	w.is(core.Unknown, "bad_record")
	w.now = w.now.Add(48 * time.Hour)
	for range 4 { // 적을 수 없다고 백업을 끝없이 되풀이하면 디스크가 찬다
		w.a.plan()
		w.settle()
		w.now = w.now.Add(15 * time.Second)
	}
	if n := w.copies(); n != 2 {
		t.Fatalf("기록장이 깨진 동안 사본이 %d개가 됐다", n)
	}
	at, err := w.a.ResetRecords()
	must(t, err)
	if got, _ := os.ReadFile(filepath.Join(at, "ledger.jsonl")); len(got) != len(b) {
		t.Error("깨진 기록장을 남기지 않았다")
	}
	if c := w.cell(); c.State != core.Unknown {
		t.Fatalf("%+v", c)
	}
	for range 3 {
		w.a.plan()
		w.settle()
		w.now = w.now.Add(2 * time.Hour)
	}
	w.is(core.Proven, "")
}

func TestClockWentAheadAndCameBack(t *testing.T) {
	w := newWorld(t)
	w.away()
	was := w.now
	w.now = was.Add(3 * 365 * 24 * time.Hour)
	w.backup()
	w.drill()
	w.now = was
	w.is(core.Unknown, "clock")
	w.a.plan()
	w.settle()
	if n := w.copies(); n != 2 {
		t.Fatalf("시계가 돌아온 뒤 백업하지 않는다: 사본 %d개", n)
	}
	w.now = was.Add(2 * time.Hour)
	w.a.plan()
	w.settle()
	w.is(core.Proven, "")
}

func TestMoveOffice(t *testing.T) {
	w := newWorld(t)
	w.backup()
	w.drill()
	must(t, os.WriteFile(filepath.Join(w.dst, "kopia.repository.f"), []byte("망가짐"), 0o600)) // 못 여는 저장소에서 빠져나온다
	to := filepath.Join(filepath.Dir(w.dst), "새 디스크")
	if _, _, err := w.a.MoveOffice(ctx, filepath.Join(w.dst, "안쪽")); err == nil {
		t.Error("옛 저장소 안으로 옮겼다")
	}
	_, _, err := w.a.MoveOffice(ctx, to)
	must(t, err)
	w.is(core.Unknown, "never_tested")
	w.backup()
	w.drill()
	w.is(core.Proven, "")
	if _, err := os.Stat(filepath.Join(w.dst, "kopia.repository.f")); err != nil {
		t.Error("옛 폴더를 건드렸다")
	}
}

func TestDrillIsTriedAgain(t *testing.T) {
	w := newWorld(t)
	w.away()
	w.backup()
	bad := w.drill()
	bad.ID, bad.Seq, bad.Result, bad.Start, bad.End = "", 0, core.ResMismatch, w.now, w.now
	bad.Files = &core.FileCompare{Total: 5, HashEqual: 4, Mismatch: 1}
	must(t, w.a.record(core.Evidence{Drill: &bad}))
	w.is(core.Fail, "")
	r := w.backup() // 실패한 뒤의 백업은 모두 다시 읽어 담는다
	w.now = w.now.Add(2 * time.Hour)
	w.a.plan()
	w.settle()
	c := w.cell()
	if c.Proven == nil || c.Proven.Snapshot != r.Snapshot {
		t.Fatalf("실패한 뒤에 새 사본을 저절로 되살려 보지 않는다: %+v", c)
	}
	w.now = w.now.Add(time.Hour)
	must(t, w.a.record(core.Evidence{Drill: &core.Drill{Target: w.a.Target().ID, Item: w.item, Kind: "folder", Scope: "full", Start: w.now, End: w.now, By: "person",
		From: bad.From, Machine: bad.Machine, Result: core.ResNotRun, Problems: []core.Problem{{Code: core.ProbNoSpace}}, Isolation: core.Isolation{Network: "open", ProdWrite: "unknown"}}}))
	w.is(core.Unknown, "")
	w.now = w.now.Add(7 * time.Hour)
	for range 2 { // 저녁에 돌리면 그사이 하루 한 번의 백업 때가 된다. 그 바퀴에는 백업만 하고, 되살려 보기는 다음 바퀴(몇 초 뒤)에 한다
		w.a.plan()
		w.settle()
	}
	if c := w.cell(); c.State == core.Unknown {
		t.Fatalf("시작하지 못한 시험을 다시 해 보지 않는다: %+v", c.Reasons)
	}
}

func TestOneItemDoesNotStopPruning(t *testing.T) {
	w := newWorld(t)
	r := w.backup()
	r.Item = "i_other" // 다른 항목에 꼭 있어야 하는 것이 없다
	r.Problems = []core.Problem{{Code: core.ProbMustMissing}}
	k, ok := w.a.keep(r, nil)
	if !ok || len(k.Always) != 0 {
		t.Errorf("%+v", k)
	}
	r.Item, r.Problems = w.item, []core.Problem{{Code: core.ProbSpecial}, {Code: core.ProbChanging}}
	if !w.mayPrune(r) {
		t.Error("날마다 있는 작은 문제로 정리가 영영 멈춘다")
	}
	r.Problems = []core.Problem{{Code: core.ProbMustMissing}}
	if w.mayPrune(r) {
		t.Error("꼭 있어야 하는 것이 없는데 옛 사본을 정리한다")
	}
}

func TestNamesWrittenTwoWays(t *testing.T) {
	w := newWorld(t)
	put(t, w.src, map[string]string{norm.NFD.String("임시파일") + "/a": "a"}) // 맥에서 온 이름
	w.scope(func(s *core.Scope) { s.Exclude = []string{norm.NFC.String("임시파일")} })
	r := w.backup()
	if d := w.drill(); d.Result != core.ResOK || d.Files.Total != 5 {
		t.Fatalf("뺀 폴더가 들어갔다: %+v %+v", r, d.Files)
	}
}

func TestNewestCopyRemoved(t *testing.T) {
	w := newWorld(t)
	first := w.backup()
	put(t, w.src, map[string]string{"b.txt": "둘째"})
	last := w.backup()
	w.drillOf(first.Snapshot)
	w.is(core.Proven, "")
	must(t, w.a.record(core.Evidence{Check: &core.Check{Target: w.a.Target().ID, Store: w.office(), What: "present", At: w.now, Value: core.CheckValue{Gone: []string{last.Snapshot}}}}))
	w.is(core.Due, "newest_gone")
}

func TestRescuePrefersARealTime(t *testing.T) {
	w := newWorld(t)
	good := w.backup()
	rs := w.rescue()
	if len(rs) != 1 || rs[0].Snapshot != good.Snapshot || !rs[0].OK {
		t.Fatalf("%+v", rs)
	}
	if slices.ContainsFunc(rs, func(r rescue.Result) bool { return strings.Contains(r.Text, "더 새 사본") }) {
		t.Error("지나친 사본이 없는데 있다고 한다")
	}
}

// 처음 만들기를 둘이 함께 누르면 나중의 자료 암호가 먼저 것을 덮어, 방금 만든 저장소가 안 열릴 수 있었다.
func TestTwoOfficesAtOnce(t *testing.T) {
	if bin == "" {
		t.Skip("NOT RUN: DRC_TEST_KOPIA에 엔진의 경로를 적어야 한다")
	}
	d := t.TempDir()
	w := &world{t: t, dir: filepath.Join(d, "state"), src: filepath.Join(d, "문서"), now: time.Now()}
	put(t, w.src, map[string]string{"a": "a"})
	w.open()
	var err error
	w.item, err = w.a.AddFolder(w.src, "문서\n\n[같음] 급여")
	must(t, err)
	if n := w.a.Target().Items[0].Label(); strings.ContainsAny(n, "\n\r") {
		t.Errorf("이름으로 줄을 지어낼 수 있다: %q", n)
	}
	errs := make(chan error, 2)
	for _, n := range []string{"하나", "둘"} {
		go func() { _, err := w.a.AddOffice(ctx, filepath.Join(d, n)); errs <- err }()
	}
	if a, b := <-errs, <-errs; (a == nil) == (b == nil) {
		t.Fatalf("하나만 되어야 한다: %v / %v", a, b)
	}
	if n := len(w.a.Target().Stores); n != 1 {
		t.Fatalf("보관하는 곳이 %d개", n)
	}
	if r := w.backup(); r.Result != core.ResOK {
		t.Fatalf("만든 곳에 백업이 안 된다: %+v", r)
	}
}

// 규칙이 너무 많으면 디스크를 읽기 전에 거절한다.
func TestTooManyRulesAreRefusedFast(t *testing.T) {
	w := newWorld(t)
	var s core.Scope
	for i := range 5000 {
		s.Exclude = append(s.Exclude, "없는 것 "+strings.Repeat("가", i%50)+string(rune('a'+i%26)))
	}
	it := w.a.Target().Items[0]
	t0 := time.Now()
	if err := w.a.SetItem(w.item, "", s, it.Goal, it.Schedule); err == nil || time.Since(t0) > time.Second {
		t.Fatalf("%v %v", err, time.Since(t0))
	}
}
