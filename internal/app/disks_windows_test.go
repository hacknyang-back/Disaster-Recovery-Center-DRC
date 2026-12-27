package app

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform/windows"
)

// 권한이 없는 디스크(exFAT)에 되풀이해서 백업하고 되살린다. 한 번 되고 한 번 안 되는 일은 한 번만 해 봐서는 모른다.
func TestExfatAgainAndAgain(t *testing.T) {
	if os.Getenv("DRC_TEST_ADMIN") != "1" {
		t.Skip("NOT RUN: 가상 디스크는 일회용 Windows에서만 붙인다(DRC_TEST_ADMIN=1)")
	}
	const letter = "X"
	d := windows.Final(t.TempDir()) // GitHub의 임시 폴더는 줄인 이름(RUNNER~1)이다
	img := filepath.Join(d, "x.vhdx")
	disk := func(lines ...string) {
		t.Helper()
		f := filepath.Join(t.TempDir(), "s.txt")
		must(t, os.WriteFile(f, []byte(strings.Join(lines, "\r\n")+"\r\n"), 0o600))
		if b, err := exec.Command("diskpart", "/s", f).CombinedOutput(); err != nil {
			t.Fatalf("diskpart: %v %s", err, b)
		}
	}
	disk("create vdisk file="+img+" maximum=900 type=expandable", "select vdisk file="+img, "attach vdisk", "create partition primary", "format fs=exfat label=NOAH quick", "assign letter="+letter)
	t.Cleanup(func() { disk("select vdisk file="+img, "detach vdisk"); time.Sleep(time.Second) })

	w := &world{t: t, dir: filepath.Join(d, "state"), src: filepath.Join(d, "회사 문서"), dst: letter + `:\노아`, now: time.Now()}
	put(t, w.src, map[string]string{"계약서.txt": "갑과 을", "견적/1월.csv": strings.Repeat("a,b\n1,2\n", 9000)})
	a, err := Open(Options{Dir: w.dir, Engine: os.Getenv("DRC_TEST_KOPIA"), Programs: bin, Now: func() time.Time { return w.now }})
	must(t, err)
	c, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { a.RunWindows(c, false); close(done) }()
	w.a, w.stop = a, sync.OnceFunc(func() { cancel(); <-done; _ = a.Close() })
	t.Cleanup(w.stop)
	w.item, err = a.AddFolder(w.src, "")
	must(t, err)
	_, err = a.AddOffice(ctx, w.dst)
	must(t, err)

	for n := range 12 {
		now := strings.Repeat(fmt.Sprintf("%d번째 주문\n", n), 40_000)
		put(t, w.src, map[string]string{"주문.txt": now})
		j := w.wait(a.Backup(w.item))
		r, _ := j.Result.(core.Run)
		if j.Error != "" || r.Snapshot == "" {
			t.Fatalf("%d번째 백업: %s | %s", n, j.Error, j.Detail)
		}
		s, _ := a.store("")
		v := w.wait(a.Drill(w.item, s.ID, ""))
		if x, _ := v.Result.(core.Drill); len(x.Problems) != 1 || x.Problems[0].Code != core.ProbNoIsolation {
			t.Errorf("%d번째 되살려 보기: 떼어 놓지 못했다고만 해야 한다: %+v | %s | %s", n, x.Problems, v.Error, v.Detail)
		}
		b := w.wait(a.Restore(w.item, "", r.Snapshot, "주문.txt", windows.Final(t.TempDir())))
		x, _ := b.Result.(Restored)
		if got, err := os.ReadFile(filepath.Join(x.Path, "주문.txt")); err != nil || string(got) != now {
			t.Errorf("%d번째 되살리기: %v | %s | %s", n, err, b.Error, b.Detail)
		}
	}
}
