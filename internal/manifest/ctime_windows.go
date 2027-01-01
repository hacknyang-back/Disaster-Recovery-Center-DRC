package manifest

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

var openByID = windows.NewLazySystemDLL("kernel32.dll").NewProc("OpenFileById")

// watched 는 지금 훑는 원본이 있는 디스크다. ctime은 파일 번호만 받으므로 어느 디스크인지 따로 알아야 한다.
var watched struct {
	sync.RWMutex
	root   windows.Handle
	serial uint32
}

// WatchChangeTime 은 root가 있는 디스크의 파일은 상태가 바뀐 시각(NTFS의 ChangeTime)까지 보게 한다. 돌려준 함수를 부르면 그만 본다.
// 부르지 않아도 usual의 디스크는 안다. 그 밖의 디스크이거나, 파일 번호로 열 수 없는 디스크(FAT, exFAT, 공유 폴더)에서는 ctime이 0(모름)이어서 매번 다시 읽는다. 시각을 아는 파일도 30번에 한 번 다시 읽는다.
func WatchChangeTime(root string) (stop func(), err error) {
	h, serial, err := diskOf(root)
	if err != nil {
		return nil, err
	}
	watched.Lock()
	defer watched.Unlock()
	if watched.root != 0 {
		_ = windows.CloseHandle(h)
		return nil, errors.New("한 번에 한 폴더만 봅니다")
	}
	watched.root, watched.serial = h, serial
	return func() {
		watched.Lock()
		defer watched.Unlock()
		_ = windows.CloseHandle(watched.root)
		watched.root, watched.serial = 0, 0
	}, nil
}

func diskOf(root string) (windows.Handle, uint32, error) {
	p, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return 0, 0, err
	}
	h, err := windows.CreateFile(p, windows.FILE_READ_ATTRIBUTES, share, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return 0, 0, &fs.PathError{Op: "open", Path: root, Err: err}
	}
	var i windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &i); err != nil {
		_ = windows.CloseHandle(h)
		return 0, 0, err
	}
	return h, i.VolumeSerialNumber, nil
}

// usual 은 부르지 않아도 아는 디스크다: Windows가 있는 곳, 이 프로그램이 있는 곳, 임시 폴더가 있는 곳. 디스크를 훑어 찾지는 않는다.
var usual = sync.OnceValue(func() map[uint32]windows.Handle {
	all := map[uint32]windows.Handle{}
	sys, _ := windows.GetSystemWindowsDirectory()
	me, _ := os.Executable()
	for _, p := range []string{sys, me, os.TempDir()} {
		rememberVolume(all, p)
	}
	return all
})

func rememberVolume(all map[uint32]windows.Handle, p string) {
	h, n, err := diskOf(p)
	if err != nil {
		return
	}
	if all[n] != 0 {
		_ = windows.CloseHandle(h)
		return
	}
	all[n] = h
}

const share = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE

// ctime 은 파일의 상태가 바뀐 시각이다. 수정 시각을 되돌려 놓는 흔한 도구는 이것을 되돌리지 못한다. 모르면 0이다.
// (SetFileInformationByHandle로 일부러 되돌릴 수는 있다. 그래서 30번에 한 번 다시 읽는 것을 그만두지 않는다.)
func ctime(i fs.FileInfo) int64 {
	watched.RLock()
	defer watched.RUnlock()
	if i == nil {
		return 0
	}
	vol, id, at, ok := fileID(i)
	var h windows.Handle
	switch disk := watched.root; {
	case !ok:
		return 0
	case id == 0 && at != "":
		f, err := openFlags(at, windows.FILE_READ_ATTRIBUTES, windows.FILE_FLAG_OPEN_REPARSE_POINT)
		if err != nil {
			return 0
		}
		h = f
	default:
		if disk == 0 || vol != watched.serial {
			if disk = usual()[vol]; disk == 0 {
				return 0
			}
		}
		d := struct {
			size, kind uint32
			id         [2]uint64 // FILE_ID_DESCRIPTOR의 union은 16바이트다
		}{size: 24, id: [2]uint64{id}}
		r, _, _ := openByID.Call(uintptr(disk), uintptr(unsafe.Pointer(&d)), windows.FILE_READ_ATTRIBUTES, share, 0, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT)
		if h = windows.Handle(r); h == windows.InvalidHandle {
			return 0
		}
	}
	defer windows.CloseHandle(h)
	var b struct{ Creation, Access, Write, Change, Attrs int64 }
	if windows.GetFileInformationByHandleEx(h, windows.FileBasicInfo, (*byte)(unsafe.Pointer(&b)), uint32(unsafe.Sizeof(b))) != nil || b.Change <= 0 {
		return 0
	}
	t := windows.Filetime{LowDateTime: uint32(b.Change), HighDateTime: uint32(b.Change >> 32)}
	return t.Nanoseconds()
}

// fileID 는 Go가 폴더를 읽을 때 함께 얻은 디스크와 파일의 번호다. 번호 대신 경로(at)를 갖고 있을 때도 있다. Go는 이것을 밖으로 내주지 않아 이름으로 찾는다.
// Go가 이름을 바꾸면 ok가 거짓이 되고 ctime은 0(모름)이 된다. 그러면 시험이 떨어져 알려 준다.
func fileID(i fs.FileInfo) (vol uint32, id uint64, at string, ok bool) {
	v := reflect.ValueOf(i)
	if v.Kind() != reflect.Pointer || v.Elem().Kind() != reflect.Struct {
		return
	}
	var n [3]uint64
	for k, name := range []string{"vol", "idxhi", "idxlo"} {
		f := v.Elem().FieldByName(name)
		if !f.IsValid() || f.Kind() != reflect.Uint32 {
			return
		}
		n[k] = f.Uint()
	}
	if p, more := v.Elem().FieldByName("path"), v.Elem().FieldByName("appendNameToPath"); p.IsValid() && p.Kind() == reflect.String && more.IsValid() && more.Kind() == reflect.Bool {
		if at = p.String(); at != "" && more.Bool() {
			at = filepath.Join(at, i.Name())
		}
	}
	id = n[1]<<32 | n[2]
	return uint32(n[0]), id, at, id != 0 || at != ""
}

// openPlain 은 링크와 정션을 따라가지 않고 연다. 훑은 뒤에 파일이 링크로 바뀌어 있으면 오류다.
// 다른 이름을 가리키지 않는 표시(OneDrive의 빈 껍데기, 중복 제거)는 보통 파일이므로 그대로 연다.
func openPlain(p string) (*os.File, error) {
	f, err := open(p, windows.FILE_FLAG_OPEN_REPARSE_POINT)
	if err != nil {
		return nil, err
	}
	var t struct{ Attrs, Tag uint32 }
	if err := windows.GetFileInformationByHandleEx(windows.Handle(f.Fd()), windows.FileAttributeTagInfo, (*byte)(unsafe.Pointer(&t)), uint32(unsafe.Sizeof(t))); err != nil {
		t.Attrs = 0 // 이 물음에 답하지 못하는 디스크에는 링크도 없다
	}
	if t.Attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0 {
		return f, nil
	}
	_ = f.Close()
	if t.Tag&0x20000000 != 0 { // 다른 이름을 대신하는 것: 심볼릭 링크, 정션
		return nil, &fs.PathError{Op: "open", Path: p, Err: errors.New("링크입니다")}
	}
	return open(p, 0)
}

func open(p string, flags uint32) (*os.File, error) {
	h, err := openFlags(p, windows.GENERIC_READ, windows.FILE_FLAG_SEQUENTIAL_SCAN|flags)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: p, Err: err}
	}
	return os.NewFile(uintptr(h), p), nil
}

func openFlags(p string, access, flags uint32) (windows.Handle, error) {
	if len(p) > 2 && p[1] == ':' { // 긴 경로와 "CON", 끝의 점을 Windows가 고쳐 읽지 않게 있는 그대로의 이름으로 연다
		p = `\\?\` + p
	}
	n, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return 0, err
	}
	return windows.CreateFile(n, access, share, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|flags, 0)
}
