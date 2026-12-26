//go:build !linux

package manifest

import "io/fs"

func ctime(fs.FileInfo) int64 { return 0 }
