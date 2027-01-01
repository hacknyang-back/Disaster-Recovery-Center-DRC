//go:build !windows

package fixture

import "os"

// 다른 파일 시스템에서 NTFS 추가 스트림을 확인했다고 표시하지 않는다.
func streams(*os.Root, string, *Entry) error { return nil }
