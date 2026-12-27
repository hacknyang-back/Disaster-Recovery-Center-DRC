package proc

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	advapi            = windows.NewLazySystemDLL("advapi32.dll")
	createRestricted  = advapi.NewProc("CreateRestrictedToken")
	fences            sync.Map // 스레드 번호 → 울타리를 친 토큰
	errFenceNotOnDisk = errors.New("울타리를 적을 수 없습니다")
)

const (
	writeRestricted = 0x8 // 쓰기만 두 번 확인한다. 읽기는 그대로다
	isAppContainer  = 29  // TokenIsAppContainer
)

// fence 는 여기서 켤 프로그램이 적어 준 곳에만 쓰게 한다. 관리자나 시스템 계정이어도 다른 폴더에는 쓰지 못한다. 두 가지를 겹친다.
//  1. 쓰기 제한 토큰: 이번 한 번만 쓰는 이름(SID)을 만들어 그 폴더에만 허락하고, 토큰에 "쓰려면 이 이름으로도 허락돼야 한다"고 적는다.
//     이것만으로는 지우기, 옮기기, 권한 바꾸기를 막지 못한다(시험에서 드러났다).
//  2. 낮은 무결성: 낮음으로 표시한 폴더 말고는 지우기와 권한 바꾸기까지 Windows가 막는다. 읽기는 그대로다.
//
// 되살린 폴더에는 "낮음" 표시와 이번 이름이 남는다. 되살리기를 끝낸 쪽이 폴더의 권한을 새로 적으면서 지운다.
// FAT, exFAT처럼 권한이 없는 디스크에서는 막아 주지 못한다. 그 디스크 안에서는 사본 속 이름을 먼저 확인하는 것만 남는다.
func fence(write []string) error {
	var caged, got uint32
	if windows.GetTokenInformation(windows.GetCurrentProcessToken(), isAppContainer, (*byte)(unsafe.Pointer(&caged)), 4, &got) == nil && caged == 1 {
		return ErrNoFence // 우리가 이미 시험 칸 안이다. 칸이 더 좁은 울타리라서(시험 폴더 말고는 못 쓴다) 또 치지 않는다
	}
	var r [16]byte
	if _, err := rand.Read(r[:]); err != nil {
		return err
	}
	n := func(i int) uint32 { return binary.LittleEndian.Uint32(r[i:]) }
	sid, err := windows.StringToSid(fmt.Sprintf("S-1-9-%d-%d-%d-%d", n(0), n(4), n(8), n(12)))
	if err != nil {
		return err
	}
	for _, p := range write {
		if err := allow(p, sid); err != nil {
			return fmt.Errorf("%w: %w", errFenceNotOnDisk, err)
		}
	}
	tok, err := narrow(sid)
	if err != nil {
		return fmt.Errorf("쓰기 울타리를 치지 못했습니다: %w", err)
	}
	fences.Store(windows.GetCurrentThreadId(), tok)
	return nil
}

// takeFence 는 이 스레드에 친 울타리를 꺼내 프로그램에 건다. 부르는 쪽(Run)은 스레드를 묶어 둔 채로 fence와 group을 잇따라 부른다.
func takeFence(x *exec.Cmd) syscall.Token {
	v, ok := fences.LoadAndDelete(windows.GetCurrentThreadId())
	if !ok {
		return 0
	}
	t := v.(windows.Token)
	runtime.AddCleanup(x, func(t windows.Token) { _ = t.Close() }, t)
	return syscall.Token(t)
}

func hasACL(p string) (bool, error) {
	at := make([]uint16, windows.MAX_LONG_PATH)
	name, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return false, err
	}
	if err := windows.GetVolumePathName(name, &at[0], uint32(len(at))); err != nil {
		return false, err
	}
	var flags uint32
	if err := windows.GetVolumeInformation(&at[0], nil, 0, nil, nil, &flags, nil, 0); err != nil {
		return false, err
	}
	return flags&windows.FILE_PERSISTENT_ACLS != 0, nil
}

// allow 는 폴더에 "이 이름은 쓸 수 있다"를 더한다. 안에 새로 생기는 것도 물려받는다. 있던 권한은 그대로 둔다.
func allow(p string, sid *windows.SID) error {
	if !filepath.IsAbs(p) {
		return ErrNotAbsolute
	}
	if ok, err := hasACL(p); err != nil || !ok {
		return err
	}
	sd, err := windows.GetNamedSecurityInfo(p, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	old, _, err := sd.DACL()
	if err != nil {
		return err
	}
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.STANDARD_RIGHTS_ALL | windows.SPECIFIC_RIGHTS_ALL, AccessMode: windows.GRANT_ACCESS, Inheritance: windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
		Trustee: windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeType: windows.TRUSTEE_IS_UNKNOWN, TrusteeValue: windows.TrusteeValueFromSID(sid)}}}, old)
	if err != nil {
		return err
	}
	if err := windows.SetNamedSecurityInfo(p, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		return err
	}
	low, err := windows.SecurityDescriptorFromString("S:(ML;OICI;NW;;;LW)")
	if err != nil {
		return err
	}
	label, _, err := low.SACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(p, windows.SE_FILE_OBJECT, windows.LABEL_SECURITY_INFORMATION, nil, nil, nil, label)
}

var skipForTest string // 어느 겹이 막는지 시험이 하나씩 빼 본다

// narrow 는 우리 토큰에서 쓰기를 sid로 묶고, 특권을 버린 새 토큰을 만든다. 남기는 특권은 폴더를 지나가는 것과 링크를 만드는 것뿐이다.
func narrow(sid *windows.SID) (windows.Token, error) {
	var me windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_DUPLICATE|windows.TOKEN_ASSIGN_PRIMARY|windows.TOKEN_QUERY|windows.TOKEN_ADJUST_DEFAULT, &me); err != nil {
		return 0, err
	}
	defer me.Close()
	drop, err := privileges(me)
	if err != nil {
		return 0, err
	}
	for _, name := range []string{"SeChangeNotifyPrivilege", "SeCreateSymbolicLinkPrivilege"} {
		var l windows.LUID
		p, _ := windows.UTF16PtrFromString(name)
		if err := windows.LookupPrivilegeValue(nil, p, &l); err != nil {
			return 0, err
		}
		drop = slices.DeleteFunc(drop, func(a windows.LUIDAndAttributes) bool { return a.Luid == l })
	}
	var first unsafe.Pointer
	if len(drop) > 0 {
		first = unsafe.Pointer(&drop[0])
	}
	only := windows.SIDAndAttributes{Sid: sid}
	how, count := uintptr(writeRestricted), uintptr(1)
	if skipForTest == "restrict" {
		how, count = 0, 0
	}
	var out windows.Token
	r, _, e := createRestricted.Call(uintptr(me), how, 0, 0, uintptr(len(drop)), uintptr(first), count, uintptr(unsafe.Pointer(&only)), uintptr(unsafe.Pointer(&out)))
	runtime.KeepAlive(sid)
	if r == 0 {
		return 0, e
	}
	low, err := windows.CreateWellKnownSid(windows.WinLowLabelSid)
	if err == nil && skipForTest != "low" {
		l := windows.Tokenmandatorylabel{Label: windows.SIDAndAttributes{Sid: low, Attributes: windows.SE_GROUP_INTEGRITY}}
		err = windows.SetTokenInformation(out, windows.TokenIntegrityLevel, (*byte)(unsafe.Pointer(&l)), l.Size())
	}
	if err != nil {
		_ = out.Close()
		return 0, err
	}
	return out, nil
}

func privileges(t windows.Token) ([]windows.LUIDAndAttributes, error) {
	var n uint32
	_ = windows.GetTokenInformation(t, windows.TokenPrivileges, nil, 0, &n)
	if n == 0 {
		return nil, errors.New("특권을 읽지 못했습니다")
	}
	b := make([]byte, n)
	if err := windows.GetTokenInformation(t, windows.TokenPrivileges, &b[0], n, &n); err != nil {
		return nil, err
	}
	return slices.Clone((*windows.Tokenprivileges)(unsafe.Pointer(&b[0])).AllPrivileges()), nil
}
