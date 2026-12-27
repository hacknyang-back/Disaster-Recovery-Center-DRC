package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	win "golang.org/x/sys/windows"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	sheet "github.com/hacknyang-back/Disaster-Recovery-Center-DRC/packaging/windows/answer"
)

// 공통의 시험 가운데 리눅스의 것(chmod, "/"로 시작하는 경로, 끝이 빈칸인 이름)을 쓰는 것의 짝이다. 묻는 것은 같다.
// 짝이 있는 공통 시험의 목록은 packaging/windows/report/skip.txt에 있다.

func junction(t *testing.T, at, to string) {
	t.Helper()
	if b, err := exec.Command("cmd", "/c", "mklink", "/J", at, to).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, b)
	}
}

func inJSON(s string) []byte { b, _ := json.Marshal(s); return b[1 : len(b)-1] }

func TestWinStorePathChangedByHand(t *testing.T) {
	w := winWorld(t)
	w.backup()
	w.drill()
	w.is(core.Proven, "")
	w.stop()
	p := filepath.Join(w.dir, "target.json")
	b, err := os.ReadFile(p)
	must(t, err)
	now := bytes.ReplaceAll(b, inJSON(w.dst), inJSON(w.dst+"-다른 곳"))
	if bytes.Equal(b, now) {
		t.Fatal("설정에서 보관할 곳을 찾지 못했다")
	}
	must(t, os.WriteFile(p, now, 0o600))
	w.open()
	w.is(core.Unknown, "store_moved")
}

func TestWinPasswordIsNeverReplaced(t *testing.T) {
	if bin == "" {
		t.Skip("NOT RUN: DRC_TEST_KOPIA에 엔진의 경로를 적어야 한다")
	}
	for name, spoil := range map[string]func(p string) error{
		"깨진 파일": func(p string) error { return os.WriteFile(p, []byte("깨짐"), 0o600) },
		"다른 PC에서 온 파일": func(p string) error {
			b, err := os.ReadFile(p)
			if err == nil {
				b[len(b)-9] ^= 1
				err = os.WriteFile(p, b, 0o600)
			}
			return err
		},
		"남이 볼 수 있는 파일": func(p string) error { return exec.Command("icacls", p, "/grant", "*S-1-5-32-545:(R)").Run() },
	} {
		d := t.TempDir()
		a, err := openWindows(Options{Dir: filepath.Join(d, "s"), Engine: os.Getenv("DRC_TEST_KOPIA"), Programs: bin})
		must(t, err)
		must(t, a.plat.SaveSecret(passwordName, []byte("old")))
		l, err := filepath.Glob(filepath.Join(d, "s", "secrets", "*"))
		if err != nil || len(l) != 1 {
			t.Fatal(l, err)
		}
		must(t, spoil(l[0]))
		was, err := os.ReadFile(l[0])
		must(t, err)
		if _, err := a.AddOffice(ctx, filepath.Join(d, "repo")); err == nil {
			t.Errorf("%s: 암호를 읽지 못했는데 계속했다", name)
		}
		if b, _ := os.ReadFile(l[0]); !bytes.Equal(b, was) {
			t.Errorf("%s: 있던 암호를 덮었다. 전의 사본을 영영 못 연다", name)
		}
		must(t, a.Close())
	}
}

func TestWinUnreadableInsideFolder(t *testing.T) {
	w := winWorld(t)
	w.backup()
	must(t, sheet.Deny(filepath.Join(w.src, "견적", "1월.csv")))
	r := w.backup()
	if r.Result != core.ResPartial {
		t.Fatalf("백업: %+v", r)
	}
	if d := w.drill(); d.Result != core.ResPartial {
		t.Fatalf("되살려 보기: %s %+v", d.Result, d.Problems)
	}
	for _, sub := range []string{"", "주문.txt", "견적"} {
		if j := w.wait(w.a.Restore(w.item, "", r.Snapshot, sub, t.TempDir())); j.Error != "" {
			t.Errorf("%q를 되살리지 못한다: %s", sub, j.Error)
		}
	}
	for _, x := range w.rescue() {
		if b, err := os.ReadFile(filepath.Join(x.Path, "주문.txt")); err != nil || len(b) == 0 || x.OK {
			t.Errorf("종이로 되살리기: %v %v %s", x.OK, err, x.Text)
		}
	}
}

// 백업하는 폴더가 나중에 다른 곳을 가리키는 정션이 되면, 따라가지 않고 실패라고 한다.
func TestWinSourceBecomesAJunction(t *testing.T) {
	o := newOffice(t)
	d := t.TempDir()
	src, dst := filepath.Join(d, "문서"), filepath.Join(d, "디스크", "노아")
	put(t, src, map[string]string{"a.txt": "a"})
	must(t, os.MkdirAll(filepath.Dir(dst), 0o755))
	l := filepath.Join(d, "지금 판")
	junction(t, l, src)
	var ok map[string]any
	if err := o.web("POST", "/api/folder", map[string]string{"path": l}, &ok); err == nil || !strings.Contains(err.Error(), src) {
		t.Errorf("정션을 받았거나, 진짜 경로를 알려 주지 않는다: %v", err)
	}
	if r := as[core.Run](t, o.job("/api/setup", map[string]string{"folder": src, "store": dst}).Result); r.Result != core.ResOK {
		t.Fatalf("%+v", r)
	}
	must(t, os.Rename(src, src+"2"))
	junction(t, src, src+"2")
	r := as[core.Run](t, o.job("/api/backup", map[string]string{"item": o.a.Target().Items[0].ID}).Result)
	if r.Result != core.ResFailed || r.Problems[0].Code != "root_is_link" {
		t.Errorf("%+v", r)
	}
}

// 아주 빼기로 한 것과 엔진에게 준 규칙이 같은 뜻이어야 한다. 이름에 엔진의 규칙 글자가 들어 있다.
func TestWinRulesMeanTheSameToBoth(t *testing.T) {
	w := winWorld(t)
	put(t, w.src, map[string]string{"[뒤] !공백#/a": "1", "뒤 공백/b": "2", "D/x": "3"})
	w.scope(func(s *core.Scope) { s.Exclude = []string{"[뒤] !공백#", "D/../로그/"} })
	w.backup()
	if d := w.drill(); d.Result != core.ResOK || d.Files.HashEqual != 6 {
		t.Errorf("기록표와 엔진이 규칙을 다르게 읽었다: %+v", d.Files)
	}
}

// 담지 못하는 이름은 백업할 때마다 다시 말해야 한다. 한 번 말하고 잊으면 다음부터 초록이 된다.
func TestWinBadNamesStayKnown(t *testing.T) {
	o := newOffice(t)
	d := t.TempDir()
	src, dst := filepath.Join(d, "문서"), filepath.Join(d, "디스크", "노아")
	put(t, src, map[string]string{"a.txt": "a", "안/b.txt": "b"})
	must(t, os.MkdirAll(filepath.Dir(dst), 0o755))
	for _, n := range []string{"안/CON", "끝의 점."} {
		must(t, os.WriteFile(sheet.Long(src, n), []byte("x"), 0o600))
	}
	must(t, os.MkdirAll(sheet.Long(src, "aux/속"), 0o755))
	must(t, os.WriteFile(sheet.Long(src, "aux/속/c.txt"), []byte("x"), 0o600))
	r := as[core.Run](t, o.job("/api/setup", map[string]string{"folder": src, "store": dst}).Result)
	for range 2 {
		same(t, "담지 못하는 이름", sampleOf(r, core.ProbBadName), []string{"안/CON", "끝의 점.", "aux", "aux/속", "aux/속/c.txt"})
		if r.Result != core.ResPartial || r.Snapshot == "" {
			t.Fatalf("%+v", r)
		}
		s := o.a.Target()
		j := o.job("/api/drill", map[string]string{"item": s.Items[0].ID, "store": s.Stores[0].ID})
		v := as[core.Drill](t, j.Result)
		if v.Result != core.ResPartial || v.Files == nil || v.Files.HashEqual != 2 || v.Files.Missing+v.Files.Mismatch+v.Files.Extra > 0 {
			t.Fatalf("%s %s %+v %+v", j.Error, j.Detail, v.Problems, v.Files)
		}
		r = as[core.Run](t, o.job("/api/backup", map[string]string{"item": s.Items[0].ID}).Result)
	}
}

// 되살려 보다가 꺼지면 보관 폴더에 시험 칸의 이름이 남는다. 그대로 두면 되살리는 엔진이 그 폴더를 읽지 못한다.
func TestWinLeftoverRoomName(t *testing.T) {
	o := newOffice(t)
	d := t.TempDir()
	src, dst := filepath.Join(d, "문서"), filepath.Join(d, "디스크", "노아")
	put(t, src, map[string]string{"a.txt": "a"})
	must(t, os.MkdirAll(filepath.Dir(dst), 0o755))
	r := as[core.Run](t, o.job("/api/setup", map[string]string{"folder": src, "store": dst}).Result)
	// 엔진 파일에 남은 것도 함께 본다. 엔진은 다른 시험과 함께 쓰므로 하나 베껴 쓴다
	o.stop()
	b, err := os.ReadFile(o.eng)
	must(t, err)
	o.eng = filepath.Join(d, "kopia.exe")
	must(t, os.WriteFile(o.eng, b, 0o755))
	o.open()
	for p, how := range map[string]string{dst: "(OI)(CI)(RX)", o.eng: "(RX)"} {
		if b, err := exec.Command("icacls", p, "/grant", "*S-1-15-2-1-2-3-4-5-6-7:"+how).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, b)
		}
	}
	s := o.a.Target()
	j := o.job("/api/restore", map[string]string{"item": s.Items[0].ID, "store": s.Stores[0].ID, "snapshot": r.Snapshot, "parent": d})
	if x := as[Restored](t, j.Result); j.Error != "" || !x.OK {
		t.Fatalf("%s %s %+v", j.Error, j.Detail, x)
	}
	sd, err := win.GetNamedSecurityInfo(dst, win.SE_FILE_OBJECT, win.DACL_SECURITY_INFORMATION)
	must(t, err)
	if strings.Contains(sd.String(), "S-1-15-2-") {
		t.Errorf("칸의 이름이 남았다: %s", sd)
	}
	if !slices.Contains(strings.Split(sd.String(), ")"), "(A;OICI;0x1200a9;;;BU") {
		t.Errorf("다른 권한까지 바뀌었다: %s", sd)
	}
}

// 못 읽던 파일을 읽을 수 있게 되면, 스스로 다시 백업하고 되살려 봐서 초록이 된다.
func TestWinPartialHeals(t *testing.T) {
	w := winWorld(t)
	p := filepath.Join(w.src, "계약서.txt")
	must(t, sheet.Deny(p))
	w.backup()
	w.drill()
	w.is(core.Partial, "")
	must(t, openAgain(p))
	w.now = w.now.Add(24 * time.Hour)
	for range 2 {
		w.a.plan()
		w.settle()
		w.now = w.now.Add(time.Minute)
	}
	w.is(core.Proven, "")
}

// 뺀 DB의 폴더와 밖을 가리키는 링크를 되살릴 때도, 종이로 되살릴 때도 말한다.
func TestWinLeftOutIsSaidEverywhere(t *testing.T) {
	w := winWorld(t)
	put(t, w.src, map[string]string{"디비/PG_VERSION": "18", "디비/global/pg_control": "x"})
	if err := os.Symlink(`C:\Windows`, filepath.Join(w.src, "밖")); errors.Is(err, win.ERROR_PRIVILEGE_NOT_HELD) {
		t.Skip("NOT RUN: 링크를 만들 권한이 없다")
	} else {
		must(t, err)
	}
	r := w.backup()
	w.drill()
	w.is(core.Partial, "")
	same(t, "담지 않았다고 말한 링크", sampleOf(r, core.ProbSpecial), []string{"밖"})
	j := w.wait(w.a.Restore(w.item, "", r.Snapshot, "", t.TempDir()))
	if r := j.Result.(Restored); r.OK || !strings.Contains(r.Text, "DB의 폴더 1개") || r.Files.Special != 1 || !slices.Contains(r.Files.Names, "특수 파일: 밖") || r.Files.Missing+r.Files.Mismatch != 0 {
		t.Errorf("되살리면서 뺀 것을 말하지 않는다: %+v", r)
	}
	if r := w.rescue()[0]; r.OK || !strings.Contains(r.Text, "DB의 폴더 1개") || r.Files.Special != 1 || r.Files.Missing+r.Files.Mismatch != 0 {
		t.Errorf("종이로 되살리면서 뺀 것을 말하지 않는다: %+v", r)
	}
}

// winWorld 는 공통 시험의 world를 Windows의 일꾼(RunWindows)으로 돌린다. 공통의 Run으로 돌리면 우리 제품이 아닌 것을 시험하게 된다.
func winWorld(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.stop()
	a, err := openWindows(Options{Dir: w.dir, Engine: os.Getenv("DRC_TEST_KOPIA"), Programs: bin, Now: func() time.Time { return w.now }})
	must(t, err)
	c, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { a.RunWindows(c, false); close(done) }()
	w.a, w.stop = a, sync.OnceFunc(func() { cancel(); <-done; _ = a.Close() })
	t.Cleanup(w.stop)
	return w
}
