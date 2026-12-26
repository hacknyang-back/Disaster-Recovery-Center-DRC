//go:build windows

package windows

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"unsafe"

	win "golang.org/x/sys/windows"
)

// 자리를 확인한 때와 쓰는 때 사이에 누가 그 자리를 바꿔칠 수 있다. 서비스는 힘이 세서, 바꿔친 곳이 어디든 읽고 쓴다.
// 그래서 이름을 다시 믿지 않는다. 연 폴더를 쥐고 있는 동안에는 그 폴더와 윗폴더들의 이름을 바꾸거나 지울 수 없다.

const (
	holdAccess = win.FILE_LIST_DIRECTORY | win.FILE_READ_ATTRIBUTES
	holdShare  = win.FILE_SHARE_READ | win.FILE_SHARE_WRITE // 지우기와 이름 바꾸기(FILE_SHARE_DELETE)는 나누지 않는다
)

// ErrMoved 는 폴더가 이제 다른 곳을 가리킨다는 말이다.
var ErrMoved = errors.New("이 폴더는 이제 다른 곳을 가리킵니다")

// Hold 는 폴더를 링크를 따라가지 않고 열어 쥔다. 적힌 경로와 진짜 경로가 다르면 ErrMoved다.
func Hold(p string) (*Grip, error) {
	h, i, err := openSelf(p, holdAccess, holdShare)
	if err != nil {
		return nil, err
	}
	g := &Grip{h: h}
	if g.Path, err = finalOf(h); err == nil {
		switch {
		case i.FileAttributes&win.FILE_ATTRIBUTE_REPARSE_POINT != 0 || !strings.EqualFold(g.Path, filepath.Clean(p)):
			err = fmt.Errorf("%w: %s", ErrMoved, p)
		case i.FileAttributes&win.FILE_ATTRIBUTE_DIRECTORY == 0:
			err = fmt.Errorf("폴더가 아닙니다: %s", p)
		}
	}
	if err != nil {
		_ = g.Close()
		return nil, err
	}
	return g, nil
}

func openSelf(p string, access, share uint32) (win.Handle, win.ByHandleFileInformation, error) {
	var i win.ByHandleFileInformation
	n, err := win.UTF16PtrFromString(raw(filepath.Clean(p)))
	if err != nil {
		return 0, i, err
	}
	h, err := win.CreateFile(n, access, share, nil, win.OPEN_EXISTING, win.FILE_FLAG_BACKUP_SEMANTICS|win.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err == nil {
		if err = win.GetFileInformationByHandle(h, &i); err != nil {
			_ = win.CloseHandle(h)
		}
	}
	if err != nil {
		return 0, i, &fs.PathError{Op: "open", Path: p, Err: err}
	}
	return h, i, nil
}

// Same 은 붙잡은 사본 속의 폴더가 쥐고 있는 바로 그 폴더인지 파일 번호로 본다. 사본 속에서도 번호는 같다.
func (g *Grip) Same(frozen string) error {
	var a win.ByHandleFileInformation
	if err := win.GetFileInformationByHandle(g.h, &a); err != nil {
		return err
	}
	h, b, err := openSelf(frozen, win.FILE_READ_ATTRIBUTES, holdShare|win.FILE_SHARE_DELETE)
	if err != nil {
		return err
	}
	_ = win.CloseHandle(h)
	if a.FileIndexHigh != b.FileIndexHigh || a.FileIndexLow != b.FileIndexLow || b.FileAttributes&win.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("%w: %s", ErrMoved, g.Path)
	}
	return nil
}

// NewPrivate 은 쥐고 있는 폴더 안에, 처음부터 우리(시스템, 관리자)만 쓰는 새 폴더를 만들어 쥔다. 경로가 아니라 쥐고 있는 것에 대고 만들어서,
// 그사이 윗폴더가 무엇으로 바뀌었든 확인한 그 폴더 안에 생긴다. 이미 있으면 fs.ErrExist다.
func (g *Grip) NewPrivate(name string) (*Grip, error) {
	if name == "" || name != filepath.Base(name) || strings.ContainsAny(name, `\/:`) {
		return nil, fmt.Errorf("폴더 이름이 아닙니다: %q", name)
	}
	sd, err := privateSD()
	if err != nil {
		return nil, err
	}
	n, err := win.NewNTUnicodeString(name)
	if err != nil {
		return nil, err
	}
	oa := win.OBJECT_ATTRIBUTES{RootDirectory: g.h, ObjectName: n, Attributes: win.OBJ_CASE_INSENSITIVE, SecurityDescriptor: sd}
	oa.Length = uint32(unsafe.Sizeof(oa))
	var st win.IO_STATUS_BLOCK
	out := &Grip{}
	err = win.NtCreateFile(&out.h, holdAccess|win.SYNCHRONIZE, &oa, &st, nil, win.FILE_ATTRIBUTE_NORMAL, holdShare, win.FILE_CREATE,
		win.FILE_DIRECTORY_FILE|win.FILE_OPEN_REPARSE_POINT|win.FILE_SYNCHRONOUS_IO_NONALERT, 0, 0)
	if err != nil {
		if errors.Is(err, win.STATUS_OBJECT_NAME_COLLISION) {
			err = fs.ErrExist
		}
		return nil, &fs.PathError{Op: "mkdir", Path: filepath.Join(g.Path, name), Err: err}
	}
	if out.Path, err = finalOf(out.h); err == nil && !strings.EqualFold(out.Path, filepath.Join(g.Path, name)) {
		err = fmt.Errorf("%w: %s", ErrMoved, g.Path)
	}
	if err != nil {
		_ = out.Close()
		return nil, err
	}
	return out, nil
}
