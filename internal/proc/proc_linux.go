package proc

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

// group 은 프로그램과 그 자식을 한 묶음으로 만든다. 멈출 때 함께 멈추고, 우리가 죽으면 함께 죽는다.
func group(x *exec.Cmd) {
	x.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	x.Cancel = func() error { return syscall.Kill(-x.Process.Pid, syscall.SIGKILL) }
}

// Detach 는 우리 프로그램을 뒤에서 계속 돌게 켠다. 터미널을 닫아도 남는다. 환경 변수는 꼭 필요한 이름만 물려준다.
func Detach(path string, args []string, log string) error {
	if !filepath.IsAbs(path) {
		return ErrNotAbsolute
	}
	f, err := os.OpenFile(log, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	x := exec.Command(path, args...)
	x.Dir, x.Stdout, x.Stderr = "/", f, f
	for _, k := range []string{"HOME", "USER", "PATH", "LANG", "DRC_HOME", "DRC_ENGINE", "XDG_DATA_HOME"} {
		if v, ok := os.LookupEnv(k); ok {
			x.Env = append(x.Env, k+"="+v)
		}
	}
	x.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := x.Start(); err != nil {
		return err
	}
	return x.Process.Release()
}

// PrivateFiles 는 앞으로 만드는 파일을 이 사용자만 볼 수 있게 한다.
func PrivateFiles() { syscall.Umask(0o077) }
