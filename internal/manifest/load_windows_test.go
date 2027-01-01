package manifest

import (
	"crypto/sha256"
	"fmt"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"golang.org/x/sys/windows"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
	"unsafe"
)

func TestTinyHashBudget(t *testing.T) {
	f := filepath.Join(t.TempDir(), "작은 파일")
	if err := os.WriteFile(f, []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	expected := fmt.Sprintf("%x", sha256.Sum256([]byte("data")))
	var a, b runtime.MemStats
	runtime.ReadMemStats(&a)
	for range 64 {
		if h, e := hashFile(t.Context(), f); e != nil || h != expected {
			t.Fatal(e)
		}
	}
	runtime.ReadMemStats(&b)
	t.Log("alloc bytes", b.TotalAlloc-a.TotalAlloc)
	if b.TotalAlloc-a.TotalAlloc > 16<<20 {
		t.Error("작은 파일마다 대용량 버퍼 할당")
	}
}

func TestReplaceDuringSnapshot(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "x")
	mustOK := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	at := time.Now().Add(-time.Hour)
	write := func(s string) { mustOK(os.WriteFile(p, []byte(s), 0600)); mustOK(os.Chtimes(p, at, at)) }
	write("aaa")
	head := core.ManifestHead{Scope: core.Scope{Path: root}, AsOf: time.Now()}
	before, _, err := Build(t.Context(), root, head, Options{})
	mustOK(err)
	write("bbb")
	now, n, err := Build(t.Context(), root, head, Options{Prev: before})
	mustOK(err)
	if len(n.Silent) != 1 || now.Entries[0].Hash == before.Entries[0].Hash {
		t.Fatal("같은 크기와 시각의 변경 누락")
	}
	mustOK(os.Remove(p))
	write("ccc")
	mustOK(now.Settle(t.Context(), root, nil))
	if now.Entries[0].Why != WhyChanging {
		t.Fatal("백업 도중 교체를 놓침")
	}
	next, _, err := Build(t.Context(), root, head, Options{Prev: now})
	mustOK(err)
	if next.Entries[0].Hash != fmt.Sprintf("%x", sha256.Sum256([]byte("ccc"))) {
		t.Fatal("다음 백업에 옛 내용이 남음")
	}
}

func TestUsualReleasesDuplicateVolumes(t *testing.T) {
	// 같은 디스크의 디렉터리를 거듭 열어도 이미 가진 디스크 핸들은 한 개만 유지한다.
	root := t.TempDir()
	all := map[uint32]windows.Handle{}
	defer func() {
		for _, h := range all {
			windows.CloseHandle(h)
		}
	}()
	rememberVolume(all, root)
	if len(all) != 1 {
		t.Fatal(len(all))
	}
	handleCount := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetProcessHandleCount")
	count := func() uint32 {
		var n uint32
		if ok, _, err := handleCount.Call(uintptr(windows.CurrentProcess()), uintptr(unsafe.Pointer(&n))); ok == 0 {
			t.Fatal(err)
		}
		return n
	}
	before := count()
	for range 64 {
		rememberVolume(all, root)
	}
	if got := count(); got > before+8 {
		t.Fatalf("디스크 핸들 누수 %d -> %d", before, got)
	}
}

func TestVolumeWatchLifecycle(t *testing.T) {
	root := t.TempDir()
	var start, end uint32
	count := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetProcessHandleCount")
	read := func(dst *uint32) {
		if ok, _, err := count.Call(uintptr(windows.CurrentProcess()), uintptr(unsafe.Pointer(dst))); ok == 0 {
			t.Fatal(err)
		}
	}
	read(&start)
	for range 128 {
		stop, err := WatchChangeTime(root)
		if err != nil {
			t.Fatal(err)
		}
		if again, e := WatchChangeTime(root); e == nil {
			again()
			stop()
			t.Fatal("동시 디스크 감시")
		}
		stop()
		if watched.root != 0 || watched.serial != 0 {
			t.Fatal("디스크 반환 누락")
		}
	}
	read(&end)
	t.Logf("volume watch + duplicate rejection ×128: %d -> %d", start, end)
	if end > start+8 {
		t.Fatal("반복 감시 핸들 누적")
	}
}
