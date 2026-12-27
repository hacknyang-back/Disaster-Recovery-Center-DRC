package manifest

import (
	"errors"
	"io/fs"
	"os"
	"syscall"
	"time"
)

// ctime 은 파일의 상태가 바뀐 시각이다. 내용을 바꾸고 바뀐 시각을 되돌려 놓아도 이것은 되돌리지 못한다.
func ctime(i fs.FileInfo) int64 {
	if s, ok := i.Sys().(*syscall.Stat_t); ok {
		return s.Ctim.Nano()
	}
	return 0
}

// openPlain 은 링크를 따라가지 않고, 파이프를 만나도 멈추지 않는다.
// 다른 프로그램이 쓰기 임대(lease)를 쥐고 있으면 커널은 놓으라고 알리면서 우리에게는 곧바로 "나중에"라고 답한다. 읽을 수 없는 파일이 아니므로 잠깐 기다린다.
func openPlain(p string) (f *os.File, err error) {
	for range 20 {
		if f, err = os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0); !errors.Is(err, syscall.EAGAIN) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	return
}
