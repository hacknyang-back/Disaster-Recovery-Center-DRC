package app

import (
	"bytes"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
)

// 메모리에 붙여 쓰는 프로그램은 여러 번 써도 시각이 한 번만 바뀐다.
func TestWrittenThroughMemory(t *testing.T) {
	w := newWorld(t)
	p := filepath.Join(w.src, "주문.txt")
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	must(t, err)
	defer f.Close()
	m, err := syscall.Mmap(int(f.Fd()), 0, 4096, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	must(t, err)
	defer syscall.Munmap(m)
	m[0] = 'A'
	w.now = time.Now()
	w.backup()
	m[0] = 'B' // 시각은 그대로일 수 있다
	w.now = time.Now()
	r := w.backup()
	if d := w.drillOf(r.Snapshot); d.Result != core.ResOK {
		t.Fatalf("%+v", d.Files)
	}
	j := w.wait(w.a.Restore(w.item, "", r.Snapshot, "주문.txt", t.TempDir()))
	if b, _ := os.ReadFile(filepath.Join(j.Result.(Restored).Path, "주문.txt")); !bytes.HasPrefix(b, []byte("B")) {
		t.Fatal("초록인데 사본에는 옛 내용이 들어 있다")
	}
}

