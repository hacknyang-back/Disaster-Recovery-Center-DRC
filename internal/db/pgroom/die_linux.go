package pgroom

import (
	"os/exec"
	"syscall"
)

// die 는 우리가 죽으면 켜 둔 DB도 함께 끄게 한다.
func die(x *exec.Cmd) {
	x.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGQUIT}
}
