package app

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
)

// 백업하는 동안 바뀐 파일을 그 뒤에 시각이 바뀌지 않게 또 쓰면, 다음 백업이 옛 내용을 담고도 문제없다고 했다.
func TestChangedDuringThenSilently(t *testing.T) {
	w := newWorld(t)
	w.backup()
	p := filepath.Join(w.src, "주문.txt")
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	must(t, err)
	defer f.Close()
	m, err := syscall.Mmap(int(f.Fd()), 0, 4096, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	must(t, err)
	defer syscall.Munmap(m)
	w.now = time.Now()
	done := make(chan bool, 1)
	go func() {
		for range 100000 {
			w.a.mu.Lock()
			hit := len(w.a.jobs) > 0 && strings.HasPrefix(w.a.jobs[0].Step, "저장합니다")
			w.a.mu.Unlock()
			if hit {
				m[0] = 'A'
				done <- true
				return
			}
			time.Sleep(200 * time.Microsecond)
		}
		done <- false
	}()
	if r := w.backup(); !<-done || r.Result != core.ResPartial {
		t.Fatalf("도중에 바뀐 것을 모른다: %+v", r)
	}
	m[0] = 'B'
	w.now = time.Now()
	r := w.backup()
	j := w.wait(w.a.Restore(w.item, "", r.Snapshot, "주문.txt", t.TempDir()))
	b, err := os.ReadFile(filepath.Join(j.Result.(Restored).Path, "주문.txt"))
	if err != nil || b[0] != 'B' {
		t.Fatalf("사본에 옛 내용이 들어 있다: %v %q", err, b[:1])
	}
	if d := w.drillOf(r.Snapshot); d.Result != core.ResOK {
		t.Fatalf("되살려 보기: %s %+v", d.Result, d.Files)
	}
}
