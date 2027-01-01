//go:build windows

package windows

import (
	"context"
	"errors"
	"fmt"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/workload"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	win "golang.org/x/sys/windows"
)

// raw 는 긴 경로와 "CON", 끝의 점을 Windows가 고쳐 읽지 않게 하는 이름이다.
func raw(p string) string {
	switch {
	case strings.HasPrefix(p, `\\?\`) || strings.HasPrefix(p, `\\.\`):
		return p
	case strings.HasPrefix(p, `\\`):
		return `\\?\UNC\` + p[2:]
	}
	return `\\?\` + p
}

// finalPath 는 링크와 정션과 짧은 이름을 모두 푼 진짜 경로다. Go의 EvalSymlinks는 정션을 풀지 않아 Windows에게 직접 묻는다.
func finalPath(p string) (string, error) {
	n, err := win.UTF16PtrFromString(raw(filepath.Clean(p)))
	if err != nil {
		return "", err
	}
	h, err := win.CreateFile(n, 0, win.FILE_SHARE_READ|win.FILE_SHARE_WRITE|win.FILE_SHARE_DELETE, nil, win.OPEN_EXISTING, win.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", &fs.PathError{Op: "open", Path: p, Err: err}
	}
	defer win.CloseHandle(h)
	s, err := finalOf(h)
	if err != nil {
		return "", &fs.PathError{Op: "final path", Path: p, Err: err}
	}
	return s, nil
}

func finalOf(h win.Handle) (string, error) {
	b := make([]uint16, win.MAX_LONG_PATH)
	k, err := win.GetFinalPathNameByHandle(h, &b[0], uint32(len(b)), 0)
	if err != nil || int(k) >= len(b) {
		return "", errors.Join(err, errors.New("진짜 경로를 알 수 없습니다"))
	}
	s := win.UTF16ToString(b[:k])
	if u, ok := strings.CutPrefix(s, `\\?\UNC\`); ok {
		return `\\` + u, nil
	}
	return strings.TrimPrefix(s, `\\?\`), nil
}

// Written 은 파일의 진짜 크기와, 그 가운데 정말로 쓰인 데까지의 길이다. 뒤는 아직 아무것도 쓰지 않아 0으로 읽힌다.
// 폴더 목록은 누가 열어 둔 파일의 크기를 옛 값으로 알려 주므로 파일을 열어서 묻는다. 물을 수 없으면 written은 -1이다(FAT, 공유 폴더에는 묻는 기능이 없다).
func Written(p string) (size, written int64, err error) {
	return writtenSize(p)
}

// LiveSize는 붙잡지 못한 원본을 다시 열어 크기를 확인한다.
// 이 경로에서는 VSS 전용으로 쓰는 유효 영역 조사가 필요 없다.
func LiveSize(ctx context.Context, p string, chg int64) (int64, error) {
	opened := workload.Time(ctx, "size_open_ns")
	h, i, err := openSelf(p, win.FILE_READ_ATTRIBUTES, holdShare|win.FILE_SHARE_DELETE)
	opened()
	if err != nil {
		return 0, err
	}
	defer func() { defer workload.Time(ctx, "size_close_ns")(); win.CloseHandle(h) }()
	if chg != 0 {
		var b struct{ Creation, Access, Write, Change, Attrs int64 }
		queried := workload.Time(ctx, "last_change_ns")
		err = win.GetFileInformationByHandleEx(h, win.FileBasicInfo, (*byte)(unsafe.Pointer(&b)), uint32(unsafe.Sizeof(b)))
		queried()
		if err != nil {
			return 0, err
		}
		changed := win.Filetime{LowDateTime: uint32(b.Change), HighDateTime: uint32(b.Change >> 32)}
		if changed.Nanoseconds() != chg {
			return 0, ErrMoved
		}
	}
	return int64(i.FileSizeHigh)<<32 | int64(i.FileSizeLow), nil
}
func writtenSize(p string) (size, written int64, err error) {
	h, i, err := openSelf(p, win.FILE_READ_ATTRIBUTES, holdShare|win.FILE_SHARE_DELETE)
	if err != nil {
		return 0, 0, err
	}
	defer win.CloseHandle(h)
	size = int64(i.FileSizeHigh)<<32 | int64(i.FileSizeLow)

	const queryRegions, inUse = 0x90284, 1 // FSCTL_QUERY_FILE_REGIONS, FILE_REGION_USAGE_VALID_CACHED_DATA
	ask := struct {
		from, length int64
		usage, _     uint32
	}{0, size, inUse, 0}
	var out struct {
		flags, total, n, _ uint32
		at                 [16]struct {
			from, length int64
			usage, _     uint32
		}
	}
	var got uint32
	if size == 0 {
		return 0, 0, nil
	}
	if win.DeviceIoControl(h, queryRegions, (*byte)(unsafe.Pointer(&ask)), uint32(unsafe.Sizeof(ask)), (*byte)(unsafe.Pointer(&out)), uint32(unsafe.Sizeof(out)), &got, nil) != nil {
		return size, -1, nil
	}
	for _, r := range out.at[:min(out.n, uint32(len(out.at)))] {
		if r.usage&inUse != 0 {
			written = max(written, min(r.from+r.length, size))
		}
	}
	return size, written, nil
}

// Final 은 진짜 경로다. 알 수 없으면 적은 그대로 준다.
func Final(p string) string {
	if q, err := finalPath(p); err == nil {
		return q
	}
	return filepath.Clean(p)
}

func (Windows) FreeBytes(path string) (int64, error) { free, _, err := space(path); return free, err }

func (Windows) DiskBytes(path string) (int64, error) { _, total, err := space(path); return total, err }

func space(path string) (free, total int64, err error) {
	p, err := win.UTF16PtrFromString(path)
	if err != nil {
		return 0, 0, err
	}
	var f, t, all uint64
	if err := win.GetDiskFreeSpaceEx(p, &f, &t, &all); err != nil {
		return 0, 0, err
	}
	return int64(f), int64(t), nil
}

// Forget 은 폴더의 파일을 디스크에 다 내려 쓰고, 메모리에 남은 것을 버리게 한다. 버퍼를 쓰지 않겠다고 파일을 열면 Windows가 그 파일의 메모리 사본을 비운다.
// 다른 프로그램이 그 파일을 열고 있으면 비워지지 않는다. 디스크 자체의 기억(쓰기 캐시)은 여기서 비울 수 없다.
func (Windows) Forget(ctx context.Context, dir string) {
	const share = win.FILE_SHARE_READ | win.FILE_SHARE_WRITE | win.FILE_SHARE_DELETE
	_ = filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil || !e.Type().IsRegular() {
			return nil
		}
		n, err := win.UTF16PtrFromString(raw(p))
		if err != nil {
			return nil
		}
		if h, err := win.CreateFile(n, win.GENERIC_READ|win.GENERIC_WRITE, share, nil, win.OPEN_EXISTING, win.FILE_FLAG_OPEN_REPARSE_POINT, 0); err == nil {
			_ = win.FlushFileBuffers(h)
			_ = win.CloseHandle(h)
		}
		if h, err := win.CreateFile(n, win.GENERIC_READ, share, nil, win.OPEN_EXISTING, win.FILE_FLAG_NO_BUFFERING|win.FILE_FLAG_OPEN_REPARSE_POINT, 0); err == nil {
			_ = win.CloseHandle(h)
		}
		return nil
	})
}

// SameDisk 는 두 자리가 같은 디스크에 있는지다. 같은 디스크의 다른 칸(C:, D:)도 "같음"이다: 디스크가 고장 나면 함께 사라진다. 모르면 unknown이다.
func (Windows) SameDisk(a, b string) string {
	_, x, err1 := volumeOf(a)
	_, y, err2 := volumeOf(b)
	if err1 != nil || err2 != nil {
		return "unknown"
	}
	if x == y {
		return "yes"
	}
	m, err1 := disksOf(x)
	n, err2 := disksOf(y)
	if err1 != nil || err2 != nil {
		return "unknown"
	}
	for d := range m {
		if n[d] {
			return "yes"
		}
	}
	return "no"
}

const ioctlVolumeGetDiskExtents = 0x560000

// disksOf 는 이 칸이 놓인 물리 디스크의 번호들이다. 내용은 읽지 않으므로 권한이 필요 없다.
func disksOf(guid string) (map[uint32]bool, error) {
	n, err := win.UTF16PtrFromString(strings.TrimSuffix(guid, `\`))
	if err != nil {
		return nil, err
	}
	h, err := win.CreateFile(n, 0, win.FILE_SHARE_READ|win.FILE_SHARE_WRITE, nil, win.OPEN_EXISTING, 0, 0)
	if err != nil {
		return nil, err
	}
	defer win.CloseHandle(h)
	var b struct {
		Count   uint32
		Extents [64]struct {
			Disk       uint32
			Start, Len int64
		}
	}
	var got uint32
	if err := win.DeviceIoControl(h, ioctlVolumeGetDiskExtents, nil, 0, (*byte)(unsafe.Pointer(&b)), uint32(unsafe.Sizeof(b)), &got, nil); err != nil {
		return nil, err
	}
	out := map[uint32]bool{}
	for i := range min(b.Count, uint32(len(b.Extents))) {
		out[b.Extents[i].Disk] = true
	}
	return out, nil
}

// Plain 은 이 자리가 링크나 정션이 아닌 진짜 폴더인지 본다.
func Plain(dir string) error {
	st, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !st.IsDir() || st.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
		return fmt.Errorf("%s 이(가) 진짜 폴더가 아닙니다", dir)
	}
	return nil
}
