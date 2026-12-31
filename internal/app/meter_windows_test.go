//go:build noahmeasure

package app

import (
	win "golang.org/x/sys/windows"
	"os"
	"strings"
	"time"
	"unsafe"
)

// 시험 프로세스와 자손만 센다. 짧게 실행되어 표본 사이에 끝난 자손은 빠질 수 있다.
var (
	processMemory  = win.NewLazySystemDLL("psapi.dll").NewProc("GetProcessMemoryInfo")
	processIO      = win.NewLazySystemDLL("kernel32.dll").NewProc("GetProcessIoCounters")
	processHandles = win.NewLazySystemDLL("kernel32.dll").NewProc("GetProcessHandleCount")
)

type counts struct{ CPUms, Read, Peak, Handles uint64 }
type childMeter struct {
	h         win.Handle
	group     string
	cpu, read uint64
}
type meter struct {
	children map[uint32]*childMeter
	total    map[string]counts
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
	for pid := range parents {
		if m.children[pid] != nil {
			continue
		}
		group := "child"
		up := pid
		for i := 0; up != root && up != 0 && i < 20; i++ {
			if group == "child" {
				switch names[up] {
				case "node.exe", "chrome-headless-shell.exe":
					group = "gui"
				case "minio.exe":
					group = "minio"
				case "kopia.exe":
					group = "kopia"
				case "drc.exe":
					group = "drc"
				case "drc-drill.exe", "drc-fetch.exe":
					group = "helper"
				case "old-end02.exe":
					group = "legacy"
				}
			}
			up = parents[up]
		}
		if up != root {
			continue
		}
		if pid == root {
			group = "agent"
		}
		h, e := win.OpenProcess(win.PROCESS_QUERY_LIMITED_INFORMATION|win.PROCESS_VM_READ, false, pid)
		if e != nil {
			h, e = win.OpenProcess(win.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
		}
		if e == nil {
			m.children[pid] = &childMeter{h: h, group: group}
		}
	}
	mem := map[string]uint64{}
	for pid, c := range m.children {
		var start, end, k, u win.Filetime
		if win.GetProcessTimes(c.h, &start, &end, &k, &u) != nil {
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
		if pid == root {
			var n uint32
			processHandles.Call(uintptr(c.h), uintptr(unsafe.Pointer(&n)))
			v.Handles = uint64(n)
		}
		mem[c.group] += uint64(pm.Current)
		v.Peak = max(v.Peak, mem[c.group])
		v.CPUms += cpu - c.cpu
		if io[3] >= c.read {
			v.Read += io[3] - c.read
			c.read = io[3]
		}
		c.cpu = cpu
		m.total[c.group] = v
		if _, ok := parents[pid]; !ok {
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
	m := meter{map[uint32]*childMeter{}, map[string]counts{}}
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
