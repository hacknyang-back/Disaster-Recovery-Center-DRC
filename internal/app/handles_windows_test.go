//go:build noahmeasure

package app

import (
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/s3"
	win "golang.org/x/sys/windows"
	"os"
	"testing"
	"unsafe"
)

// 자기 프로세스에서 열어 둔 표본과 같은 종류의 핸들만 센다.
// File에는 파이프와 소켓도 포함된다. 타이머는 커널 핸들만 센다.
func handleKinds(t *testing.T) (file, process, thread, timer int) {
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
	return count(win.Handle(f.Fd())), count(p), count(h), count(win.Handle(a))
}

func logKinds(t *testing.T, i int, when string) {
	f, p, h, a := handleKinds(t)
	opened, closed := s3.BodyCounts()
	t.Logf("handles_at=%d phase=%s file=%d process=%d thread=%d timer=%d s3opened=%d s3live=%d", i, when, f, p, h, a, opened, opened-closed)
}
func TestWindowsSelfHandles(t *testing.T) { logKinds(t, 0, "probe") }
