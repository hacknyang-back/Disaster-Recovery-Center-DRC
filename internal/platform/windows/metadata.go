//go:build windows

package windows

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/workload"
	"os"
	"strings"
	"unsafe"

	win "golang.org/x/sys/windows"
)

// Metadata는 소유자와 접근 권한의 비교값만 돌려준다. 권한을 옮기지 않는다.
// 이름을 따라가며 스트림을 열지 않고 같은 핸들에 추가 스트림이 있는지 묻는다.
func Metadata(root *os.Root, name string) ([32]byte, bool, error) {
	m, err := Inspect(root, name)
	return m.ACL, m.Extra, err
}

type Properties struct {
	ACL, Owner, Group, Access, Inherited         [32]byte
	Created, Modified                            int64
	ReadOnly                                     bool
	Hidden, Hard, Sparse, Encrypted, Extra, Zone bool
}

func Inspect(root *os.Root, name string) (m Properties, err error) {
	var reader Inspector
	return reader.Read(context.Background(), root, name)
}

// Inspector는 일꾼 하나가 현재 순회 동안만 보유한다. 각 핸들에서 보안
// 설명자를 다시 읽고 바이트가 동일할 때만 문자열 변환과 요약 계산을 재사용한다.
type Inspector struct {
	key      string
	previous Properties
}

func (r *Inspector) Read(ctx context.Context, root *os.Root, name string) (m Properties, err error) {
	started := workload.Time(ctx, "meta_open_ns")
	file, err := root.Open(name)
	started()
	if err != nil {
		return m, err
	}
	defer func() { defer workload.Time(ctx, "meta_close_ns")(); file.Close() }()
	raw, err := file.SyscallConn()
	if err != nil {
		return m, err
	}
	if e := raw.Control(func(fd uintptr) {
		m.ACL, m.Extra, err = r.metadata(ctx, win.Handle(fd), &m)
	}); e != nil {
		return m, e
	}
	return m, err
}

func (r *Inspector) metadata(ctx context.Context, h win.Handle, m *Properties) (acl [32]byte, extra bool, err error) {
	var info win.ByHandleFileInformation
	if err := win.GetFileInformationByHandle(h, &info); err != nil {
		return acl, false, err
	}
	if info.FileAttributes&win.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return acl, false, ErrMoved
	}
	read := workload.Time(ctx, "acl_read_ns")
	sd, err := win.GetSecurityInfo(h, win.SE_FILE_OBJECT, win.OWNER_SECURITY_INFORMATION|win.GROUP_SECURITY_INFORMATION|win.DACL_SECURITY_INFORMATION)
	if err != nil {
		return acl, false, err
	}
	key := string(unsafe.Slice((*byte)(unsafe.Pointer(sd)), sd.Length()))
	read()
	if key != "" && r.key == key {
		v := r.previous
		acl, m.Owner, m.Group, m.Access, m.Inherited = v.ACL, v.Owner, v.Group, v.Access, v.Inherited
		if record := workload.Get(ctx).Measure; record != nil {
			record("acl_reuse", 1)
		}
	} else {
		convert := workload.Time(ctx, "acl_parse_ns")
		text := sd.String()
		if text == "" {
			return acl, false, win.ERROR_INVALID_SECURITY_DESCR
		}
		acl = sha256.Sum256([]byte(text))
		owner, rest, ok := strings.Cut(text, "G:")
		group, dacl, found := strings.Cut(rest, "D:")
		if !ok || !found {
			return acl, false, win.ERROR_INVALID_SECURITY_DESCR
		}
		m.Owner = sha256.Sum256([]byte(owner))
		m.Group = sha256.Sum256([]byte(group))
		m.Access = sha256.Sum256([]byte(dacl))
		// DACL 보호/자동 상속 표시 및 상속된 ACE만 따로 비교한다.
		parts := strings.Split(dacl, "(")
		inherited := parts[0]
		for _, ace := range parts[1:] {
			fields := strings.SplitN(ace, ";", 3)
			if len(fields) == 3 && strings.Contains(fields[1], "ID") {
				inherited += "(" + ace
			}
		}
		m.Inherited = sha256.Sum256([]byte(inherited))
		r.key = key
		r.previous = *m
		r.previous.ACL = acl
		convert()
	}
	m.Modified = info.LastWriteTime.Nanoseconds()
	m.ReadOnly = info.FileAttributes&win.FILE_ATTRIBUTE_READONLY != 0
	m.Created = info.CreationTime.Nanoseconds()
	m.Hidden = info.FileAttributes&win.FILE_ATTRIBUTE_HIDDEN != 0
	m.Hard = info.NumberOfLinks > 1 && info.FileAttributes&win.FILE_ATTRIBUTE_DIRECTORY == 0
	m.Sparse = info.FileAttributes&win.FILE_ATTRIBUTE_SPARSE_FILE != 0
	m.Encrypted = info.FileAttributes&win.FILE_ATTRIBUTE_ENCRYPTED != 0
	// FILE_STREAM_INFO의 첫 두 필드는 다음 항목까지 거리와 이름 길이(바이트)다.
	// 이름 없는 기본 데이터 한 개만 있으면 24바이트 머리와 "::$DATA"만 있으면 된다.
	var b struct {
		Next, NameBytes  uint32
		Size, Allocation int64
		Name             [52]uint16
	}
	defer workload.Time(ctx, "streams_ns")()
	e := win.GetFileInformationByHandleEx(h, win.FileStreamInfo, (*byte)(unsafe.Pointer(&b)), uint32(unsafe.Sizeof(b)))
	switch {
	case errors.Is(e, win.ERROR_HANDLE_EOF) && info.FileAttributes&win.FILE_ATTRIBUTE_DIRECTORY != 0:
		return acl, false, nil
	case errors.Is(e, win.ERROR_MORE_DATA):
		return acl, true, nil
	case e != nil:
		return acl, false, e
	}
	raw := unsafe.Slice((*byte)(unsafe.Pointer(&b)), int(unsafe.Sizeof(b)))
	for len(raw) > 24 {
		next := binary.LittleEndian.Uint32(raw)
		size := binary.LittleEndian.Uint32(raw[4:])
		if size > uint32(len(raw)-24) || size%2 != 0 {
			break
		}
		name := win.UTF16ToString(unsafe.Slice((*uint16)(unsafe.Pointer(&raw[24])), int(size/2)))
		if strings.EqualFold(name, ":Zone.Identifier:$DATA") {
			m.Zone = true
		}
		if next < 24 || next > uint32(len(raw)) || next%8 != 0 {
			break
		}
		raw = raw[next:]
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

// RestoreCreated는 검산을 마친 새 일반 파일에만 쓴다. 읽기 전용을 풀거나
// 링크를 따라 다른 곳의 파일, 여러 이름으로 연결된 파일을 바꾸지 않는다.
func RestoreCreated(root *os.Root, name string, created int64) error {
	if created <= 0 {
		return win.ERROR_INVALID_DATA
	}
	st, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Mode().Perm()&0200 == 0 {
		return ErrMoved
	}
	f, err := root.OpenFile(name, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	current, err := f.Stat()
	if err != nil || !os.SameFile(st, current) {
		return ErrMoved
	}
	h := win.Handle(f.Fd())
	var info win.ByHandleFileInformation
	if err := win.GetFileInformationByHandle(h, &info); err != nil {
		return err
	}
	if info.NumberOfLinks != 1 || info.FileAttributes&(win.FILE_ATTRIBUTE_DIRECTORY|win.FILE_ATTRIBUTE_REPARSE_POINT|win.FILE_ATTRIBUTE_ENCRYPTED|win.FILE_ATTRIBUTE_READONLY) != 0 {
		return ErrMoved
	}
	t := win.NsecToFiletime(created)
	return win.SetFileTime(h, &t, nil, nil)
}
