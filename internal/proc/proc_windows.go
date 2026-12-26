package proc

import (
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// together 는 우리 프로세스를 작업 묶음(Job Object)에 한 번 넣는다. 여기서 켠 것은 저절로 같은 묶음에 들고,
// 우리가 어떻게 죽든 마지막 손잡이가 닫히면서 Windows가 묶음 전체를 멈춘다. 엔진이 혼자 남아 저장소를 쓰는 일이 없다.
var together = sync.OnceValue(func() error {
	j, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return err
	}
	var i windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	i.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE | windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK
	if _, err := windows.SetInformationJobObject(j, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&i)), uint32(unsafe.Sizeof(i))); err != nil {
		_ = windows.CloseHandle(j)
		return err
	}
	return windows.AssignProcessToJobObject(j, windows.CurrentProcess()) // 손잡이는 일부러 닫지 않는다. 우리가 죽을 때 닫힌다
})

// group 은 프로그램을 우리와 한 묶음으로, 창 없이, 울타리가 있으면 그 안에서 켜지게 한다.
func group(x *exec.Cmd) {
	_ = together()
	x.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW, Token: takeFence(x)}
	if x.SysProcAttr.Token != 0 { // 울타리 안에서는 콘솔을 만들 권한도 없다. 만들게 하면 켜지지 않으므로 아예 붙이지 않는다
		x.SysProcAttr.CreationFlags = windows.DETACHED_PROCESS
	}
	x.Env = append(x.Env, needed(x.Env)...)
	if strings.EqualFold(filepath.Base(x.Path), "kopia.exe") {
		for i, a := range x.Args {
			if a == "--no-use-keyring" { // 같은 설정의 Windows 이름이다. 없는 이름을 주면 Kopia가 켜지지 않는다
				x.Args[i] = "--no-use-credential-manager"
			}
		}
	}
}

// needed 는 Windows의 프로그램이 켜지는 데 꼭 있어야 하는 값이다. 사람의 폴더는 가리키지 않고, 적어 준 HOME과 TMPDIR 안에 머물게 한다.
func needed(env []string) (out []string) {
	have := map[string]string{}
	for _, e := range env {
		if k, v, ok := strings.Cut(e, "="); ok {
			have[strings.ToUpper(k)] = v
		}
	}
	add := func(k, v string) {
		if _, ok := have[strings.ToUpper(k)]; !ok && v != "" {
			out = append(out, k+"="+v)
		}
	}
	if root, err := windows.GetSystemWindowsDirectory(); err == nil { // 환경 변수가 아니라 Windows에게 묻는다
		add("SystemRoot", root)
		add("windir", root)
	}
	add("TEMP", have["TMPDIR"])
	add("TMP", have["TMPDIR"])
	add("USERPROFILE", have["HOME"])
	add("LOCALAPPDATA", have["HOME"])
	add("APPDATA", have["HOME"])
	return
}

// Detach 는 쓰지 않는다. Windows에서는 서비스가 일꾼이다.
func Detach(string, []string, string) error {
	return errors.New("Windows에서는 서비스가 일합니다. 노아를 설치하면 저절로 켜집니다")
}

// PrivateFiles 는 하는 일이 없다. Windows의 파일은 만든 폴더의 권한(ACL)을 물려받고, 그 권한은 CheckInstall이 본다.
func PrivateFiles() {}
