//go:build !linux && !windows

package proc

import (
	"errors"
	"os/exec"
)

// Windows 자리가 작업 묶음(Job Object)으로 바꾼다. 그 전에는 켠 프로그램 하나만 멈춘다.
func group(x *exec.Cmd) {}

// Detach 는 Windows에서는 서비스가 대신한다(0.3).
func Detach(string, []string, string) error {
	return errors.New("이 운영체제에서는 서비스로 켭니다")
}

// PrivateFiles 는 Windows에서는 폴더 권한(ACL)이 대신한다(0.3).
func PrivateFiles() {}
