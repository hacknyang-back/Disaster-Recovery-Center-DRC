//go:build noahmeasure

package app

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	win "golang.org/x/sys/windows"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"
)

type pulse struct {
	Phase, Failed                    string
	I, Pid, Tmp, Work                int
	Cancel, Fault, Restart           bool
	Elapsed, Skew                    int64
	Nodes, Listeners, Heap, NodeHeap int64
}

func TestWindowsBinarySmoke(t *testing.T)     { exerciseBinary(t, true) }
func TestWindowsBinaryEndurance(t *testing.T) { exerciseBinary(t, false) }
func exerciseBinary(t *testing.T, smoke bool) {
	base := os.Getenv("DRC_TEST_BROWSER_DIR")
	if !filepath.IsAbs(base) {
		t.Skip("NOT RUN: browser")
	}
	q := localMinio(t)
	cfg := struct {
		Dir, Bin, Engine string
		Far              FarSpec
		Smoke            bool
	}{t.TempDir(), base, os.Getenv("DRC_TEST_KOPIA"), q, smoke}
	upstream, e := url.Parse("http://" + q.Endpoint)
	must(t, e)
	forward := httputil.NewSingleHostReverseProxy(upstream)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pause := filepath.Join(cfg.Dir, "pause")
		if _, e := os.Stat(pause); e == nil {
			if err := os.WriteFile(filepath.Join(cfg.Dir, "paused"), nil, 0600); err != nil {
				t.Error("hold marker")
			}
			tick := time.NewTicker(100 * time.Millisecond)
			defer tick.Stop()
			for {
				select {
				case <-r.Context().Done():
					return
				case <-tick.C:
					if _, e := os.Stat(pause); e != nil {
						w.WriteHeader(503)
						return
					}
				}
			}
		}
		forward.ServeHTTP(w, r)
	}))
	defer proxy.Close()
	cfg.Far.Endpoint = proxy.Listener.Addr().String()
	b, e := json.Marshal(cfg)
	must(t, e)
	cmd := exec.CommandContext(t.Context(), "node", filepath.Join("..", "..", "packaging", "windows", "screen", "endurance.cjs"))
	cmd.Stdin = bytes.NewReader(b)
	out, e := cmd.StdoutPipe()
	must(t, e)
	meter := startProcessMeter(true)
	defer meter(stopMeter)
	must(t, cmd.Start())
	var last pulse
	var prior int
	start := time.Now()
	scanner := bufio.NewScanner(out)
	for scanner.Scan() {
		var p pulse
		if json.Unmarshal(scanner.Bytes(), &p) != nil {
			t.Error("invalid sample")
			continue
		}
		if p.Failed != "" {
			t.Error("binary step", p.Failed)
			continue
		}
		if smoke && p.Phase == "probe" {
			t.Log(scanner.Text())
			continue
		}
		if p.Phase != "work" && p.Phase != "idle" {
			t.Error("phase")
			continue
		}
		if p.Phase == "work" {
			if prior != 0 && (prior != p.Pid) != p.Restart {
				t.Error("unexpected process restart")
			}
			prior = p.Pid
			if p.I > 0 && p.Elapsed-last.Elapsed > 255000 {
				t.Error("long sampling gap")
			}
			last = p
		}
		row, _ := json.Marshal(meter(active))
		kinds := binaryKinds(t, p.Pid, filepath.Join(base, "drc.exe"))
		t.Logf("cycle=%d phase=%s elapsed=%d mono=%.1f skew=%d tmp=%d work=%d restart=%t fault=%t cancel=%t nodes=%d listeners=%d heap=%d nodeheap=%d %s metrics=%s", p.I, p.Phase, p.Elapsed, time.Since(start).Seconds(), p.Skew, p.Tmp, p.Work, p.Restart, p.Fault, p.Cancel, p.Nodes, p.Listeners, p.Heap, p.NodeHeap, kinds, row)
	}
	must(t, scanner.Err())
	if err := cmd.Wait(); err != nil {
		t.Fatal("binary flow failed")
	}
	if !smoke && (last.I != 60 || last.Elapsed < 7200000 || time.Since(start) < 2*time.Hour) {
		t.Fatal("short run")
	}
	if smoke && last.I != 2 {
		t.Fatal("short smoke")
	}
}

// 자기 시험에서 시작한 drc.exe인지 경로를 대조하고 종류별 수만 구한다.
// 다른 프로세스의 이름이나 핸들 값을 기록하지 않는다.
func binaryKinds(t *testing.T, pid int, exe string) string {
	h, err := win.OpenProcess(win.PROCESS_QUERY_INFORMATION, false, uint32(pid))
	if err != nil {
		t.Error("process query")
		return "probe=unavailable"
	}
	defer win.CloseHandle(h)
	var path [32768]uint16
	n := uint32(len(path))
	if win.QueryFullProcessImageName(h, 0, &path[0], &n) != nil || !strings.EqualFold(win.UTF16ToString(path[:n]), exe) {
		t.Error("unexpected executable")
		return "probe=unavailable"
	}
	f, err := os.Open(exe)
	must(t, err)
	defer f.Close()
	th, err := win.OpenThread(win.THREAD_QUERY_LIMITED_INFORMATION, false, win.GetCurrentThreadId())
	must(t, err)
	defer win.CloseHandle(th)
	event, err := win.CreateEvent(nil, 0, 0, nil)
	must(t, err)
	defer win.CloseHandle(event)
	a, _, _ := win.NewLazySystemDLL("kernel32.dll").NewProc("CreateWaitableTimerW").Call(0, 0, 0)
	if a == 0 {
		t.Error("timer")
		return "probe=unavailable"
	}
	defer win.CloseHandle(win.Handle(a))
	type entry struct {
		Handle                         win.Handle
		Refs, Ptrs                     uintptr
		Granted, Kind, Flags, Reserved uint32
	}
	var table struct {
		N, Reserved uintptr
		Rows        [4096]entry
	}
	read := func(h win.Handle) []entry {
		status, _, _ := win.NewLazySystemDLL("ntdll.dll").NewProc("NtQueryInformationProcess").Call(uintptr(h), 51, uintptr(unsafe.Pointer(&table)), unsafe.Sizeof(table), 0)
		if status != 0 || table.N > uintptr(len(table.Rows)) {
			t.Error("handle sample unavailable")
			return nil
		}
		return table.Rows[:table.N]
	}
	kinds := map[win.Handle]uint32{}
	for _, r := range read(win.CurrentProcess()) {
		kinds[r.Handle] = r.Kind
	}
	counts := map[uint32]int{}
	for _, r := range read(h) {
		counts[r.Kind]++
	}
	get := func(k win.Handle) int {
		if kinds[k] == 0 {
			t.Error("missing probe")
		}
		return counts[kinds[k]]
	}
	return fmt.Sprintf("total=%d file=%d proc=%d thread=%d event=%d timer=%d tcp=%d", table.N, get(win.Handle(f.Fd())), get(h), get(th), get(event), get(win.Handle(a)), binaryConnections(uint32(pid)))
}
func binaryConnections(pid uint32) int {
	var b []byte
	var size uint32
	proc := win.NewLazySystemDLL("iphlpapi.dll").NewProc("GetExtendedTcpTable")
	for range 3 {
		var ptr uintptr
		if len(b) > 0 {
			ptr = uintptr(unsafe.Pointer(&b[0]))
		}
		code, _, _ := proc.Call(ptr, uintptr(unsafe.Pointer(&size)), 0, win.AF_INET, 5, 0)
		if code == uintptr(win.ERROR_INSUFFICIENT_BUFFER) && size <= 16<<20 {
			b = make([]byte, size)
			continue
		}
		if code != 0 || len(b) < 4 {
			return -1
		}
		count := 0
		for i := 0; i < int(binary.LittleEndian.Uint32(b)) && 4+(i+1)*24 <= len(b); i++ {
			row := b[4+i*24:]
			if binary.LittleEndian.Uint32(row[20:]) == pid && binary.LittleEndian.Uint32(row) == 5 {
				count++
			}
		}
		return count
	}
	return -1
}
