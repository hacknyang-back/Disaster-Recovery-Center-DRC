package proc

import (
	"os/exec"
	"syscall"
)

// group 은 프로그램과 그 자식을 한 묶음으로 만든다. 멈출 때 함께 멈추고, 우리가 죽으면 함께 죽는다.
func group(x *exec.Cmd) {
	x.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	x.Cancel = func() error { return syscall.Kill(-x.Process.Pid, syscall.SIGKILL) }
}
