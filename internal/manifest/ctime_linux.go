package manifest

import (
	"io/fs"
	"os"
	"syscall"
)

// ctime 은 파일의 상태가 바뀐 시각이다. 내용을 바꾸고 바뀐 시각을 되돌려 놓아도 이것은 되돌리지 못한다.
func ctime(i fs.FileInfo) int64 {
	if s, ok := i.Sys().(*syscall.Stat_t); ok {
		return s.Ctim.Nano()
	}
	return 0
}

// openPlain 은 링크를 따라가지 않고, 파이프를 만나도 멈추지 않는다.
func openPlain(p string) (*os.File, error) {
	return os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}
