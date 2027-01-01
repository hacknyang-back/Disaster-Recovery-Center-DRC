//go:build noahmeasure

package app

import (
	"crypto/rand"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/s3"
	win "golang.org/x/sys/windows"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
	"unsafe"
)

// 자기 프로세스에서 열어 둔 표본과 같은 종류의 핸들만 센다.
// File에는 파이프와 소켓도 포함된다. 타이머는 커널 핸들만 센다.
func handleKinds(t *testing.T, events ...*int) (file, process, thread, timer int) {
	type entry struct {
		Handle                         win.Handle
		Count, Pointers                uintptr
		Granted, Kind, Flags, Reserved uint32
	}
	var table struct {
		N, Reserved uintptr
		Entries     [2048]entry
	}
	f, err := os.Open(os.Args[0])
	must(t, err)
	defer f.Close()
	p, err := win.OpenProcess(win.PROCESS_QUERY_LIMITED_INFORMATION, false, win.GetCurrentProcessId())
	must(t, err)
	defer win.CloseHandle(p)
	h, err := win.OpenThread(win.THREAD_QUERY_LIMITED_INFORMATION, false, win.GetCurrentThreadId())
	must(t, err)
	defer win.CloseHandle(h)
	a, _, err := win.NewLazySystemDLL("kernel32.dll").NewProc("CreateWaitableTimerW").Call(0, 0, 0)
	if a == 0 {
		t.Fatal(err)
	}
	defer win.CloseHandle(win.Handle(a))
	var event win.Handle
	if len(events) > 0 {
		event, err = win.CreateEvent(nil, 0, 0, nil)
		must(t, err)
		defer win.CloseHandle(event)
	}
	status, _, _ := win.NewLazySystemDLL("ntdll.dll").NewProc("NtQueryInformationProcess").Call(uintptr(win.CurrentProcess()), 51, uintptr(unsafe.Pointer(&table)), unsafe.Sizeof(table), 0)
	if status != 0 || table.N > uintptr(len(table.Entries)) {
		t.Fatalf("self handles: %x", status)
	}
	kinds := map[win.Handle]uint32{}
	n := map[uint32]int{}
	for _, e := range table.Entries[:table.N] {
		kinds[e.Handle] = e.Kind
		n[e.Kind]++
	}
	count := func(v win.Handle) int {
		if kinds[v] == 0 {
			t.Fatal("missing probe")
		}
		return n[kinds[v]] - 1
	}
	if event != 0 {
		*events[0] = count(event)
	}
	return count(win.Handle(f.Fd())), count(p), count(h), count(win.Handle(a))
}

func logKinds(t *testing.T, i int, when string) {
	f, p, h, a := handleKinds(t)
	opened, closed := s3.BodyCounts()
	t.Logf("handles_at=%d phase=%s file=%d process=%d thread=%d timer=%d s3opened=%d s3live=%d", i, when, f, p, h, a, opened, opened-closed)
}
func TestWindowsSelfHandles(t *testing.T) { logKinds(t, 0, "probe") }

// 정상 연속 시험과 분리해, 일꾼과 화면을 닫은 뒤에도 늘어나는 종류를 확인한다.
// 마지막 강제 회수 값은 평소 유휴 값과 합치지 않는다.
func TestWindowsHandleRecovery(t *testing.T) {
	if os.Getenv("DRC_TEST_BROWSER_DIR") == "" {
		t.Skip("NOT RUN: browser")
	}
	q := localMinio(t)
	o := newOffice(t)
	src := t.TempDir()
	file := filepath.Join(src, "sample.bin")
	change := func() { data := make([]byte, 1<<20); rand.Read(data); must(t, os.WriteFile(file, data, 0600)) }
	change()
	run := as[core.Run](t, measuredJob(t, o, "setup", map[string]string{"folder": src, "store": filepath.Join(t.TempDir(), "repo")}).Result)
	far := measureFar(t, o, q, 0)
	measuredJob(t, o, "far/copy", nil)
	snapshot := func(i int, phase string) {
		var handles uint32
		if ok, _, _ := processHandles.Call(uintptr(win.CurrentProcess()), uintptr(unsafe.Pointer(&handles))); ok == 0 {
			t.Fatal("handle count")
		}
		var event int
		f, p, h, a := handleKinds(t, &event)
		opened, closed := s3.BodyCounts()
		t.Logf("sample=%d phase=%s total=%d file=%d process=%d thread=%d timer=%d event=%d other=%d goroutines=%d live=%d", i, phase, handles, f, p, h, a, event, int(handles)-f-p-h-a-event, runtime.NumGoroutine(), opened-closed)
	}
	snapshot(0, "start")
	for i := 1; i <= 8; i++ {
		closeScreen := soakScreen(t, o)
		change()
		run = as[core.Run](t, measuredJob(t, o, "backup", map[string]string{"item": run.Item}).Result)
		measuredJob(t, o, "far/copy", nil)
		r := as[Restored](t, measuredJob(t, o, "restore", map[string]string{"item": run.Item, "store": far, "snapshot": run.Snapshot, "parent": t.TempDir()}).Result)
		closeScreen()
		if !r.OK || r.Files.HashEqual != 1 {
			t.Fatal("restore")
		}
		snapshot(i, "work")
		o.stop()
		time.Sleep(3 * time.Second)
		snapshot(i, "stopped")
		if i < 8 {
			o.open()
		}
	}
	time.Sleep(15 * time.Second)
	snapshot(8, "idle")
	runtime.GC()
	time.Sleep(2 * time.Second)
	snapshot(8, "gc")
	opened, closed := s3.BodyCounts()
	if opened != closed {
		t.Fatal("response still open")
	}
}
