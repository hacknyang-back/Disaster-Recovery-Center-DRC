//go:build noahmeasure

package app

import (
	win "golang.org/x/sys/windows"
	"os"
	"strings"
	"testing"
	"time"
	"unsafe"
)

// 시험 프로세스와 자손만 센다. 짧게 실행되어 표본 사이에 끝난 자손은 빠질 수 있다.
var (
	processMemory  = win.NewLazySystemDLL("psapi.dll").NewProc("GetProcessMemoryInfo")
	processIO      = win.NewLazySystemDLL("kernel32.dll").NewProc("GetProcessIoCounters")
	processHandles = win.NewLazySystemDLL("kernel32.dll").NewProc("GetProcessHandleCount")
)

type counts struct{ CPUms, Read, Write, Peak, Handles, Current uint64 }
type childMeter struct {
	h                win.Handle
	group            string
	created          int64
	cpu, read, write uint64
}
type meter struct {
	splitGUI bool
	children map[uint32]*childMeter
	total    map[string]counts
}

// Windows는 부모가 종료되면 그 PID를 다른 프로세스에 줄 수 있다.
// 단순히 부모 번호를 따라가면 시험 이전부터 실행 중인 다른 프로세스도 섞인다.
func family(parent *childMeter, name string, created int64) string {
	if parent == nil || parent.created > created {
		return ""
	}
	switch name {
	case "app.test.exe":
		return "reader"
	case "node.exe", "chrome-headless-shell.exe":
		return "gui"
	case "minio.exe":
		return "minio"
	case "kopia.exe":
		return "kopia"
	case "drc.exe":
		return "drc"
	case "drc-drill.exe", "drc-fetch.exe":
		return "helper"
	case "old-end02.exe":
		return "legacy"
	}
	return "child"
}

func TestMeterReusedParent(t *testing.T) {
	p := &childMeter{group: "kopia", created: 300}
	if family(nil, "node.exe", 301) != "" || family(p, "kopia.exe", 299) != "" || family(p, "kopia.exe", 301) != "kopia" || family(p, "other.exe", 302) != "child" {
		t.Fatal("부모가 생기기 전의 프로세스 또는 다른 프로그램을 잘못 셈")
	}
}

func (m *meter) sample() {
	snap, err := win.CreateToolhelp32Snapshot(win.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return
	}
	defer win.CloseHandle(snap)
	p := win.ProcessEntry32{}
	p.Size = uint32(unsafe.Sizeof(p))
	root := uint32(os.Getpid())
	parents := map[uint32]uint32{}
	names := map[uint32]string{}
	for err = win.Process32First(snap, &p); err == nil; err = win.Process32Next(snap, &p) {
		parents[p.ProcessID] = p.ParentProcessID
		names[p.ProcessID] = strings.ToLower(win.UTF16ToString(p.ExeFile[:]))
	}
	// 뿌리부터 확인된 부모의 자식만 연다. 이전 표본의 핸들은 종료 시각까지
	// 집계하기 위해 아래에서 닫으며, 관계를 증명하는 데는 쓰지 않는다.
	accepted := map[uint32]*childMeter{}
	for depth := 0; depth < 20; depth++ {
		before := len(accepted)
		for pid, parent := range parents {
			if accepted[pid] != nil || pid != root && accepted[parent] == nil {
				continue
			}
			if c := m.children[pid]; c != nil {
				if pid == root || family(accepted[parent], names[pid], c.created) != "" {
					accepted[pid] = c
				}
				continue
			}
			h, e := win.OpenProcess(win.PROCESS_QUERY_LIMITED_INFORMATION|win.PROCESS_VM_READ, false, pid)
			if e != nil {
				h, e = win.OpenProcess(win.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
			}
			if e != nil {
				continue
			}
			var start, end, k, u win.Filetime
			if win.GetProcessTimes(h, &start, &end, &k, &u) != nil {
				win.CloseHandle(h)
				continue
			}
			created := start.Nanoseconds()
			group := "agent"
			if pid != root {
				group = family(accepted[parent], names[pid], created)
				if group == "" {
					win.CloseHandle(h)
					continue
				}
			}
			// 연속 시험에서는 Playwright 제어기와 실제 브라우저를 합산하지 않는다.
			if m.splitGUI && group == "gui" {
				group = "chrome"
				if names[pid] == "node.exe" {
					group = "node"
				}
			}
			c := &childMeter{h: h, group: group, created: created}
			m.children[pid], accepted[pid] = c, c
		}
		if len(accepted) == before {
			break
		}
	}
	mem := map[string]uint64{}
	for group, v := range m.total {
		v.Current, v.Handles = 0, 0
		m.total[group] = v
	}
	for pid, c := range m.children {
		var start, end, k, u win.Filetime
		if win.GetProcessTimes(c.h, &start, &end, &k, &u) != nil {
			win.CloseHandle(c.h)
			delete(m.children, pid)
			continue
		}
		cpu := ((uint64(k.HighDateTime)+uint64(u.HighDateTime))<<32 + uint64(k.LowDateTime) + uint64(u.LowDateTime)) / 10000
		var io [6]uint64
		processIO.Call(uintptr(c.h), uintptr(unsafe.Pointer(&io)))
		var pm struct {
			Size, Faults  uint32
			Peak, Current uintptr
			Other         [6]uintptr
		}
		pm.Size = uint32(unsafe.Sizeof(pm))
		processMemory.Call(uintptr(c.h), uintptr(unsafe.Pointer(&pm)), uintptr(pm.Size))
		v := m.total[c.group]
		if pid == root || m.splitGUI {
			var n uint32
			processHandles.Call(uintptr(c.h), uintptr(unsafe.Pointer(&n)))
			v.Handles += uint64(n)
		}
		mem[c.group] += uint64(pm.Current)
		v.Current = mem[c.group]
		v.Peak = max(v.Peak, mem[c.group])
		v.CPUms += cpu - c.cpu
		if io[3] >= c.read {
			v.Read += io[3] - c.read
			c.read = io[3]
		}
		if io[4] >= c.write {
			v.Write += io[4] - c.write
			c.write = io[4]
		}
		c.cpu = cpu
		m.total[c.group] = v
		if _, ok := parents[pid]; !ok || end.HighDateTime != 0 || end.LowDateTime != 0 {
			win.CloseHandle(c.h)
			delete(m.children, pid)
		}
	}
}

type sampleMode int

const (
	active sampleMode = iota
	idlePeriod
	stopMeter
)

// 호출하면 직전 호출 이후의 CPU 시간, 읽기 전송량과 최대 표본 작업 집합을 돌려준다.
func startMeter() func(sampleMode) map[string]counts {
	return startProcessMeter(false)
}
func startProcessMeter(splitGUI bool) func(sampleMode) map[string]counts {
	m := meter{splitGUI, map[uint32]*childMeter{}, map[string]counts{}}
	m.sample()
	m.total = map[string]counts{}
	ask := make(chan sampleMode)
	answer := make(chan map[string]counts)
	go func() {
		timer := time.NewTicker(200 * time.Millisecond)
		defer timer.Stop()
		for {
			select {
			case <-timer.C:
				m.sample()
			case mode := <-ask:
				m.sample()
				answer <- m.total
				m.total = map[string]counts{}
				// 유휴 CPU 시간은 시작과 끝의 차이로 잰다. 측정기가 200 ms마다 깨어나지 않게 한다.
				if mode == idlePeriod {
					timer.Stop()
				} else {
					timer.Reset(200 * time.Millisecond)
				}
				if mode == stopMeter {
					for _, c := range m.children {
						win.CloseHandle(c.h)
					}
					return
				}
			}
		}
	}()
	return func(mode sampleMode) map[string]counts { ask <- mode; return <-answer }
}
