//go:build !linux && !windows

package manifest

import (
	"io/fs"
	"os"
)

// Windows 자리가 ChangeTime으로 바꾼다. 0이면 내용만 몰래 바뀐 파일을 30번에 한 번만 알아챈다.
func ctime(fs.FileInfo) int64 { return 0 }

func openPlain(p string) (*os.File, error) { return os.Open(p) }
