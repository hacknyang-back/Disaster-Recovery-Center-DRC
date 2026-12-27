package app

import (
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform/local"
)

var ctx = context.Background()

var bin string // drc-fetch와 drc-drill을 빌드해 둔 곳

func TestMain(m *testing.M) {
	local.Init()
	if os.Getenv("DRC_CRASH") != "" {
		crashChild()
	}
	if os.Getenv("DRC_TEST_KOPIA") != "" {
		bin, _ = os.MkdirTemp("", "drc-bin-")
		for _, p := range []string{"drc-fetch", "drc-drill"} {
			if out, err := exec.Command("go", "build", "-o", filepath.Join(bin, p), "../../cmd/"+p).CombinedOutput(); err != nil {
				panic(string(out))
			}
		}
	}
	code := m.Run()
	_ = os.RemoveAll(bin)
	os.Exit(code)
}

type world struct {
	t             *testing.T
	a             *App
	dir, src, dst string
	now           time.Time
	real          bool // 진짜 시계로 돈다. 엔진과 저장소의 시각과 견주는 시험에 쓴다
	item          string
	stop          func()
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func put(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for n, v := range files {
		p := filepath.Join(root, filepath.FromSlash(n))
		must(t, os.MkdirAll(filepath.Dir(p), 0o755))
		must(t, os.WriteFile(p, []byte(v), 0o644))
	}
}

// newWorld 는 폴더 하나와 보관할 곳 하나가 있는 컴퓨터다. 시계는 시험이 움직인다.
func newWorld(t *testing.T) *world {
	if bin == "" {
		t.Skip("NOT RUN: DRC_TEST_KOPIA에 엔진의 경로를 적어야 한다")
	}
	d := t.TempDir()
	w := &world{t: t, dir: filepath.Join(d, "state"), src: filepath.Join(d, "회사 문서"), dst: filepath.Join(d, "외장 디스크", "노아"), now: time.Now()}
	put(t, w.src, map[string]string{"계약서.txt": "갑과 을", "견적/1월.csv": "a,b\n1,2\n", "견적/2월.csv": "a,b\n3,4\n", "로그/오늘.log": "시작", "주문.txt": strings.Repeat("주문 한 줄\n", 5000)})
	must(t, os.MkdirAll(filepath.Dir(w.dst), 0o755))
	w.open()
	var err error
	w.item, err = w.a.AddFolder(w.src, "")
	must(t, err)
	w.away()
	_, err = w.a.AddOffice(ctx, w.dst)
	must(t, err)
	return w
}

func (w *world) open() {
	w.t.Helper()
	a, err := Open(Options{Dir: w.dir, Engine: os.Getenv("DRC_TEST_KOPIA"), Programs: bin, Now: func() time.Time {
		if w.real {
			return time.Now()
		}
		return w.now
	}})
	must(w.t, err)
	c, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { a.Run(c, false); close(done) }()
	w.a, w.stop = a, func() { cancel(); <-done; _ = a.Close() }
	w.t.Cleanup(w.stop)
}

func (w *world) wait(j *Job) Job {
	w.t.Helper()
	r, err := w.a.Wait(ctx, j.ID)
	must(w.t, err)
	w.now = w.now.Add(time.Minute)
	return r
}

func (w *world) backup() core.Run {
	w.t.Helper()
	j := w.wait(w.a.Backup(w.item))
	r, ok := j.Result.(core.Run)
	if !ok {
		w.t.Fatalf("백업: %s %s", j.Error, j.Detail)
	}
	return r
}

func (w *world) drill() core.Drill {
	w.t.Helper()
	s, _ := w.a.store("")
	j := w.wait(w.a.Drill(w.item, s.ID, ""))
	d, ok := j.Result.(core.Drill)
	if !ok {
		w.t.Fatalf("시험: %s %s", j.Error, j.Detail)
	}
	return d
}

func (w *world) cell() core.Cell { return w.a.Verdict().Cells[0] }

func (w *world) is(want core.State, code string) {
	w.t.Helper()
	c := w.cell()
	if c.State != want || code != "" && (len(c.Reasons) == 0 || c.Reasons[0].Code != code) {
		w.t.Fatalf("상태가 %s(%s)여야 한다: %s %+v", want, code, c.State, c.Reasons)
	}
}

func TestFolderFromBackupToProof(t *testing.T) {
	w := newWorld(t)
	w.is(core.Unknown, "never_tested")
	if r := w.backup(); r.Result != core.ResOK || r.Files != 5 {
		t.Fatalf("%+v", r)
	}
	w.is(core.Unknown, "never_tested") // 백업만으로는 초록이 아니다
	d := w.drill()
	if d.Result != core.ResOK || d.Files.HashEqual != 5 || !d.Isolation.Proved || d.Isolation.Network != "none" || d.Seconds.Total <= 0 {
		t.Fatalf("%+v %+v", d, d.Files)
	}
	w.is(core.Proven, "")
	if v := w.a.Verdict(); v.Answer.Color == "green" {
		t.Error("다른 장소의 사본이 없는데 예라고 한다")
	}
	if left, _ := os.ReadDir(filepath.Join(w.dir, "work")); len(left) != 0 {
		t.Error("시험 폴더가 남았다")
	}

	t.Run("새 사본에 지난 결과를 옮겨 붙이지 않는다", func(t *testing.T) {
		put(t, w.src, map[string]string{"계약서.txt": "갑과 병"})
		r := w.backup()
		if c := w.cell(); c.State != core.Proven || c.Untested != 1 || c.Proven.Snapshot == r.Snapshot || !strings.Contains(c.Word, "새 사본 1개는 아직") {
			t.Fatalf("%+v", c)
		}
	})
	t.Run("백업 도중에 바뀐 파일이 있으면 일부만", func(t *testing.T) {
		stop := make(chan struct{})
		go func() { // 로그처럼 계속 자란다
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
					f, _ := os.OpenFile(filepath.Join(w.src, "로그", "오늘.log"), os.O_APPEND|os.O_WRONLY, 0)
					_, _ = f.WriteString("한 줄\n")
					_ = f.Close()
					time.Sleep(5 * time.Millisecond)
				}
			}
		}()
		r := w.backup()
		if r.Result != core.ResPartial || r.Problems[0].Sample[0] != "로그/오늘.log" {
			t.Fatalf("%+v", r)
		}
		w.drill()
		w.is(core.Partial, "")

		it, _ := w.a.item(w.item)
		sc := it.Scope
		sc.Volatile = []string{"로그/*.log"}
		must(t, w.a.SetItem(w.item, "", sc, it.Goal, it.Schedule))
		if c := w.cell(); c.State == core.Proven {
			t.Fatal("범위를 바꿨더니 지난 시험이 초록이 됐다")
		}
		w.backup()
		w.drill()
		close(stop)
		w.is(core.Proven, "")
		if c := w.cell(); len(c.Declared) == 0 || !strings.Contains(c.Declared[0], "늘 바뀌는 파일 1개") {
			t.Fatalf("정해 둔 것이 보이지 않는다: %+v", c.Declared)
		}
	})
	t.Run("다시 켜도 답이 같다", func(t *testing.T) {
		w.stop()
		w.open()
		w.is(core.Proven, "")
	})
}

func TestMustFolderGone(t *testing.T) {
	w := newWorld(t)
	it, _ := w.a.item(w.item)
	it.Scope.Must = []string{"견적"}
	must(t, w.a.SetItem(w.item, "", it.Scope, it.Goal, it.Schedule))
	w.backup()
	w.drill()
	w.is(core.Proven, "")
	must(t, os.RemoveAll(filepath.Join(w.src, "견적")))
	put(t, w.src, map[string]string{"견적/.keep": ""})
	must(t, os.Remove(filepath.Join(w.src, "견적", ".keep")))
	w.backup()
	w.is(core.Fail, core.ProbMustMissing)
	w.drill()
	w.is(core.Fail, core.ProbMustMissing)
}

// 저장한 자료의 비트 하나를 뒤집으면 빨강이 된다.
func TestFlippedBitTurnsRed(t *testing.T) {
	w := newWorld(t)
	w.backup()
	w.drill()
	w.is(core.Proven, "")
	n := 0
	_ = filepath.WalkDir(w.dst, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() && strings.HasPrefix(d.Name(), "") && strings.Contains(p, string(filepath.Separator)+"p") {
			b, _ := os.ReadFile(p)
			for i := 40; i < len(b)-40; i += 97 {
				b[i] ^= 1
			}
			_ = os.Chmod(p, 0o600)
			_ = os.WriteFile(p, b, 0o600)
			n++
		}
		return nil
	})
	if n == 0 {
		t.Fatal("뒤집을 조각을 찾지 못했다")
	}
	if d := w.drill(); d.Result != core.ResCorrupt && d.Result != core.ResFailed && d.Result != core.ResMismatch {
		t.Fatalf("%+v", d)
	}
	w.is(core.Fail, "")
}

func TestRestoreNeverTouchesOriginals(t *testing.T) {
	w := newWorld(t)
	r := w.backup()
	put(t, w.src, map[string]string{"계약서.txt": "고친 내용"})
	home := t.TempDir()
	for i, sub := range []string{"", "견적", "견적/1월.csv"} {
		j := w.wait(w.a.Restore(w.item, "", r.Snapshot, sub, home))
		res, ok := j.Result.(Restored)
		if !ok || j.Error != "" || res.Files.HashEqual != []int64{5, 2, 1}[i] || res.Files.Missing+res.Files.Mismatch+res.Files.Extra != 0 {
			t.Fatalf("%q: %+v %s %s", sub, j.Result, j.Error, j.Detail)
		}
	}
	if ents, _ := os.ReadDir(home); len(ents) != 3 {
		t.Errorf("되살릴 때마다 새 폴더여야 한다: %v", ents)
	}
	if b, _ := os.ReadFile(filepath.Join(w.src, "계약서.txt")); string(b) != "고친 내용" {
		t.Error("원본을 건드렸다")
	}
	for _, bad := range []string{w.src, filepath.Join(w.src, "견적"), w.dst, w.dir, "상대/경로"} {
		if j := w.wait(w.a.Restore(w.item, "", r.Snapshot, "", bad)); j.Error == "" {
			t.Errorf("%s에 되살렸다", bad)
		}
	}
	for _, sub := range []string{"../밖", "없는 것", "견적/../../x"} {
		if j := w.wait(w.a.Restore(w.item, "", r.Snapshot, sub, home)); j.Error == "" {
			t.Errorf("%s를 되살렸다", sub)
		}
	}
}

func TestPlacesThatAreRefused(t *testing.T) {
	w := newWorld(t)
	for _, p := range []string{w.src, w.dir, filepath.Join(w.dir, "secrets"), "/없는/곳", "x"} {
		if _, err := w.a.AddFolder(p, ""); err == nil {
			t.Errorf("지킬 폴더로 %s를 받았다", p)
		}
	}
	if _, err := w.a.AddFolder(filepath.Dir(w.dst), ""); err == nil {
		t.Error("보관하는 곳을 지킬 폴더로 받았다")
	}
	if _, err := w.a.AddOffice(ctx, t.TempDir()); err == nil {
		t.Error("가까운 보관 장소를 둘 만들었다")
	}
	if _, err := Open(Options{Dir: w.dir, Engine: os.Getenv("DRC_TEST_KOPIA"), Programs: bin}); err == nil {
		t.Error("같은 상태 폴더를 둘이 열었다")
	}
	// 노아의 상태 폴더를 품은 폴더를 고르면 그 안의 비밀은 빼고, 뺀 것이 보인다
	id, err := w.a.AddFolder(filepath.Join(w.dir, ".."), "")
	if err == nil {
		t.Errorf("보관하는 곳을 품은 폴더를 받았다: %s", id)
	}
}

// 백업하다가, 되살려 보다가 아무 때나 강제로 꺼도 전 사본은 모두 읽힌다.
func TestKilledAnytime(t *testing.T) {
	w := newWorld(t)
	first := w.backup()
	for i := range 40 {
		b := make([]byte, 1<<20)
		for k := range b {
			b[k] = byte(k*7 + i*131 + k>>8*i)
		}
		put(t, w.src, map[string]string{"큰 것/" + string(rune('가'+i)): string(b)})
	}
	w.stop()
	self, err := os.Executable()
	must(t, err)
	killed := 0
	for i, ms := range []int{80, 300, 700, 1200, 1800, 2500} {
		kind := []string{"backup", "drill"}[i%2]
		x := exec.Command(self)
		x.Env = append(os.Environ(), "DRC_CRASH="+kind, "DRC_CRASH_DIR="+w.dir, "DRC_CRASH_BIN="+bin)
		must(t, x.Start())
		time.Sleep(time.Duration(ms) * time.Millisecond)
		if x.Process.Kill() == nil {
			killed++
		}
		_ = x.Wait()
		time.Sleep(100 * time.Millisecond) // 함께 죽는 프로그램들이 정리될 틈
	}
	if killed == 0 {
		t.Fatal("한 번도 끄지 못했다")
	}
	w.open()
	for _, d := range []string{"tmp", "work"} {
		if left, _ := os.ReadDir(filepath.Join(w.dir, d)); len(left) != 0 {
			t.Errorf("꺼진 뒤에 남은 것을 치우지 않았다: %s %v", d, left)
		}
	}
	s, _ := w.a.store("")
	j := w.wait(w.a.Drill(w.item, s.ID, first.Snapshot))
	if d, ok := j.Result.(core.Drill); !ok || d.Result != core.ResOK {
		t.Fatalf("강제로 끈 뒤 전 사본을 되살리지 못한다: %+v %s", j.Result, j.Error)
	}
	if r := w.backup(); r.Result != core.ResOK {
		t.Fatalf("%+v", r)
	}
	if d := w.drill(); d.Result != core.ResOK || d.Files.HashEqual != 45 {
		t.Fatalf("%+v", d.Files)
	}
	w.is(core.Due, "sudden_change") // 45개 가운데 40개가 새로 생겼다. 사람이 확인하기 전에는 초록이 아니다
	runs := w.a.State().Runs
	last := runs[len(runs)-1]
	if w.mayPrune(last) {
		t.Error("확인하지 않은 날에 옛 사본을 정리하려 한다")
	}
	if w.a.Ack(last.ID, " ") == nil || w.a.Ack(first.ID, "이사") == nil || w.a.Ack("r_none", "이사") == nil {
		t.Error("까닭이 없거나 엉뚱한 기록인데 확인됐다")
	}
	must(t, w.a.Ack(last.ID, "큰 자료를 옮겨 왔음"))
	w.is(core.Proven, "")
	if !w.mayPrune(last) {
		t.Error("확인했는데도 정리하지 않는다")
	}
}

// crashChild 는 위의 시험이 강제로 끌 일꾼이다.
func crashChild() {
	a, err := Open(Options{Dir: os.Getenv("DRC_CRASH_DIR"), Engine: os.Getenv("DRC_TEST_KOPIA"), Programs: os.Getenv("DRC_CRASH_BIN")})
	if err != nil {
		os.Exit(3)
	}
	it := a.Target().Items[0].ID
	if os.Getenv("DRC_CRASH") == "backup" {
		a.Backup(it)
	} else {
		s, _ := a.store("")
		a.Drill(it, s.ID, "")
	}
	a.Run(ctx, false)
}
