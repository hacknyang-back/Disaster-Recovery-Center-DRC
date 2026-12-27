//go:build windows

package windows

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"unsafe"

	win "golang.org/x/sys/windows"
)

var (
	mpr       = win.NewLazySystemDLL("mpr.dll")
	addShare  = mpr.NewProc("WNetAddConnection2W")
	dropShare = mpr.NewProc("WNetCancelConnection2W")
)

// ShareOf 는 경로가 공유 폴더에 있으면 \\서버\이름 까지를, 아니면 빈 글을 준다.
func ShareOf(p string) string {
	if v := filepath.VolumeName(filepath.Clean(p)); strings.HasPrefix(v, `\\`) && !strings.HasPrefix(v, `\\?\`) && !strings.HasPrefix(v, `\\.\`) && strings.Count(v, `\`) == 3 {
		return v
	}
	return ""
}

// JoinShare 는 이 프로그램이 도는 동안만 공유 폴더에 잇는다. 계정을 Windows에 저장하지 않는다. 드라이브 글자도 붙이지 않는다.
func JoinShare(share, user, pass string) error {
	at, err1 := win.UTF16PtrFromString(share)
	u, err2 := win.UTF16PtrFromString(user)
	p, err3 := win.UTF16PtrFromString(pass)
	if err := errors.Join(err1, err2, err3); err != nil {
		return err
	}
	r := struct {
		Scope, Type, Display, Usage      uint32
		Local, Remote, Comment, Provider *uint16
	}{Type: 1, Remote: at}
	const temporary = 0x4
	code, _, _ := addShare.Call(uintptr(unsafe.Pointer(&r)), uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(u)), temporary)
	if e := win.Errno(code); code != 0 && e != win.ERROR_ALREADY_ASSIGNED {
		return fmt.Errorf("공유 폴더 %s 에 들어가지 못했습니다: %w", share, e)
	}
	return nil
}

// LeaveShare 는 잇던 것을 끊는다. 계정을 바꿀 때 쓴다.
func LeaveShare(share string) {
	if at, err := win.UTF16PtrFromString(share); err == nil {
		_, _, _ = dropShare.Call(uintptr(unsafe.Pointer(at)), 0, 1)
	}
}

// HasRights 는 이 자리의 디스크가 폴더 권한을 아는지다. FAT, exFAT은 모른다.
func HasRights(p string) (bool, error) { return aclDisk(p) }
