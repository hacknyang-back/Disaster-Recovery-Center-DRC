//go:build !linux

package manifest

import "errors"

func mkfifo(string) error {
	return errors.New("이 운영체제에는 이름 있는 파이프 파일이 없다")
}
