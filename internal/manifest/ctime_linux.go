package manifest

import (
	"io/fs"
	"syscall"
)

// ctime 은 파일의 상태가 바뀐 시각이다. 내용을 바꾸고 바뀐 시각을 되돌려 놓아도 이것은 되돌리지 못한다.
func ctime(i fs.FileInfo) int64 {
	if s, ok := i.Sys().(*syscall.Stat_t); ok {
		return s.Ctim.Nano()
	}
	return 0
}
