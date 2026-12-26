//go:build !linux

package proc

import "os/exec"

// Windows 자리가 작업 묶음(Job Object)으로 바꾼다. 그 전에는 켠 프로그램 하나만 멈춘다.
func group(x *exec.Cmd) {}
