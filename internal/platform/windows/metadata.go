//go:build windows

package windows

import (
	"crypto/sha256"
	"errors"
	"os"
	"unsafe"

	win "golang.org/x/sys/windows"
)

// Metadata는 소유자와 접근 권한의 비교값만 돌려준다. 권한을 옮기지 않는다.
// 이름을 따라가며 스트림을 열지 않고 같은 핸들에 추가 스트림이 있는지 묻는다.
func Metadata(root *os.Root, name string) (acl [32]byte, extra bool, err error) {
	file, err := root.Open(name)
	if err != nil {
		return acl, false, err
	}
	defer file.Close()
	raw, err := file.SyscallConn()
	if err != nil {
		return acl, false, err
	}
	if e := raw.Control(func(fd uintptr) {
		acl, extra, err = metadata(win.Handle(fd))
	}); e != nil {
		return acl, false, e
	}
	return acl, extra, err
}

func metadata(h win.Handle) (acl [32]byte, extra bool, err error) {
	var info win.ByHandleFileInformation
	if err := win.GetFileInformationByHandle(h, &info); err != nil {
		return acl, false, err
	}
	if info.FileAttributes&win.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return acl, false, ErrMoved
	}
	sd, err := win.GetSecurityInfo(h, win.SE_FILE_OBJECT, win.OWNER_SECURITY_INFORMATION|win.GROUP_SECURITY_INFORMATION|win.DACL_SECURITY_INFORMATION)
	if err != nil {
		return acl, false, err
	}
	text := sd.String()
	if text == "" {
		return acl, false, win.ERROR_INVALID_SECURITY_DESCR
	}
	acl = sha256.Sum256([]byte(text))
	// FILE_STREAM_INFO의 첫 두 필드는 다음 항목까지 거리와 이름 길이(바이트)다.
	// 이름 없는 기본 데이터 한 개만 있으면 24바이트 머리와 "::$DATA"만 있으면 된다.
	var b struct {
		Next, NameBytes  uint32
		Size, Allocation int64
		Name             [52]uint16
	}
	e := win.GetFileInformationByHandleEx(h, win.FileStreamInfo, (*byte)(unsafe.Pointer(&b)), uint32(unsafe.Sizeof(b)))
	switch {
	case errors.Is(e, win.ERROR_HANDLE_EOF) && info.FileAttributes&win.FILE_ATTRIBUTE_DIRECTORY != 0:
		return acl, false, nil
	case errors.Is(e, win.ERROR_MORE_DATA):
		return acl, true, nil
	case e != nil:
		return acl, false, e
	}
	n := b.NameBytes
	if n == 0 && info.FileAttributes&win.FILE_ATTRIBUTE_DIRECTORY != 0 {
		return acl, false, nil
	}
	if n == 0 {
		return acl, false, win.ERROR_INVALID_DATA
	}
	return acl, b.Next != 0 || n != 14 || win.UTF16ToString(b.Name[:7]) != "::$DATA", nil
}
