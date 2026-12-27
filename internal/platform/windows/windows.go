//go:build windows

// Package windows 는 운영체제 약속의 Windows 쪽이다. 못 하는 것을 된 척하지 않는다: 떼어 놓지 못하면 ErrNoIsolation이고,
// 한 순간을 붙잡지 못하면 ErrNoFreeze다. 화면에는 "모름"이나 "못 읽음"으로 나온다.
package windows

import (
	"context"
	"os"
	"runtime"
	"unsafe"

	win "golang.org/x/sys/windows"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform"
)

type Windows struct {
	Secrets     string // 비밀을 두는 폴더
	noIsolation bool
}

// WithoutIsolation 은 시험에서만 쓴다. 격리를 끄면 정말 시작하지 않는지 보려고 일부러 끈다.
func WithoutIsolation(w Windows) Windows { w.noIsolation = true; return w }

func (Windows) Describe() platform.HostInfo {
	h := platform.HostInfo{OS: "windows", CPUs: runtime.NumCPU()}
	h.Name, _ = os.Hostname()
	m := struct {
		length, load              uint32
		total, avail              uint64
		pageTotal, pageAvail      uint64
		virtTotal, virtAvail, ext uint64
	}{length: 64}
	if r, _, _ := win.NewLazySystemDLL("kernel32.dll").NewProc("GlobalMemoryStatusEx").Call(uintptr(unsafe.Pointer(&m))); r != 0 {
		h.MemoryMB = int64(m.total >> 20)
	}
	return h
}

// LiveDBPaths 는 켜진 DB를 찾지 않는다. DB의 폴더는 모양으로 거른다(internal/manifest). Windows의 DB 백업은 0.3에 없다.
func (Windows) LiveDBPaths(context.Context) []platform.DBPath { return nil }
