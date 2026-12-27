package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"

	win "golang.org/x/sys/windows"
)

const idYes = 6

var (
	shell32   = win.NewLazySystemDLL("shell32.dll")
	ole32     = win.NewLazySystemDLL("ole32.dll")
	execEx    = shell32.NewProc("ShellExecuteExW")
	createObj = ole32.NewProc("CoCreateInstance")
)

type execInfo struct {
	size, mask            uint32
	hwnd                  uintptr
	verb, file, args, dir *uint16
	show                  int32
	inst, idList          uintptr
	class                 *uint16
	key                   uintptr
	hotKey                uint32
	icon                  uintptr
	process               win.Handle
}

// runAs 는 Windows의 확인 창을 거쳐 관리자로 켜고, 끝날 때까지 기다린다.
func runAs(exe, args string) (uint32, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	_ = win.CoInitializeEx(0, win.COINIT_APARTMENTTHREADED|win.COINIT_DISABLE_OLE1DDE)
	i := execInfo{mask: 0x40 | 0x400, show: win.SW_SHOWNORMAL} // 프로세스를 돌려받는다, 오류 창을 띄우지 않는다
	i.size = uint32(unsafe.Sizeof(i))
	i.verb, _ = win.UTF16PtrFromString("runas")
	i.file, _ = win.UTF16PtrFromString(exe)
	i.args, _ = win.UTF16PtrFromString(args)
	if r, _, err := execEx.Call(uintptr(unsafe.Pointer(&i))); r == 0 {
		return 0, err
	}
	if i.process == 0 {
		return 0, errors.New("관리자로 켜지 못했습니다")
	}
	defer win.CloseHandle(i.process)
	if _, err := win.WaitForSingleObject(i.process, win.INFINITE); err != nil {
		return 0, err
	}
	var code uint32
	err := win.GetExitCodeProcess(i.process, &code)
	return code, err
}

func start(exe string) error {
	verb, _ := win.UTF16PtrFromString("open")
	file, err := win.UTF16PtrFromString(exe)
	if err != nil {
		return err
	}
	return win.ShellExecute(0, verb, file, nil, nil, win.SW_SHOWNORMAL)
}

type com struct{ vt *[24]uintptr }

func (c *com) call(fn int, a ...uintptr) error {
	r, _, _ := syscall.SyscallN(c.vt[fn], append([]uintptr{uintptr(unsafe.Pointer(c))}, a...)...)
	runtime.KeepAlive(c)
	if int32(r) < 0 {
		return fmt.Errorf("0x%08X", uint32(r))
	}
	return nil
}

// shortcut 은 시작 메뉴에 바로 가기를 만든다. 모든 사용자의 메뉴라서 관리자만 고칠 수 있다.
func shortcut(exe string) error {
	at, err := menu()
	if err != nil {
		return err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := win.CoInitializeEx(0, win.COINIT_APARTMENTTHREADED); err == nil {
		defer win.CoUninitialize()
	}
	class := win.GUID{Data1: 0x00021401, Data4: [8]byte{0xC0, 7: 0x46}}
	link := win.GUID{Data1: 0x000214F9, Data4: [8]byte{0xC0, 7: 0x46}}
	file := win.GUID{Data1: 0x0000010B, Data4: [8]byte{0xC0, 7: 0x46}}
	var l, f *com
	if r, _, _ := createObj.Call(uintptr(unsafe.Pointer(&class)), 0, 1, uintptr(unsafe.Pointer(&link)), uintptr(unsafe.Pointer(&l))); int32(r) < 0 || l == nil {
		return fmt.Errorf("0x%08X", uint32(r))
	}
	defer func() { _ = l.call(2) }()
	for _, s := range []struct {
		fn   int
		text string
	}{{20, exe}, {9, filepath.Dir(exe)}, {7, "백업하고, 되살려서 확인합니다"}} { // SetPath, SetWorkingDirectory, SetDescription
		p, err := win.UTF16PtrFromString(s.text)
		if err != nil {
			return err
		}
		if err := l.call(s.fn, uintptr(unsafe.Pointer(p))); err != nil {
			return err
		}
	}
	if err := l.call(0, uintptr(unsafe.Pointer(&file)), uintptr(unsafe.Pointer(&f))); err != nil {
		return err
	}
	defer func() { _ = f.call(2) }()
	p, err := win.UTF16PtrFromString(at)
	if err != nil {
		return err
	}
	return f.call(6, uintptr(unsafe.Pointer(p)), 1) // Save
}
