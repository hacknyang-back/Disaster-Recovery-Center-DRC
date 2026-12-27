package proc

import (
	"bytes"
	"errors"
	"io"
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
	if x.Stdin == nil { // 비워 두면 Go가 NUL을 여는데, 어떤 Windows(Server 2025)에서는 앱 칸 안에서 NUL도 열지 못한다. 빈 통로를 준다
		x.Stdin = strings.NewReader("")
	}
	if strings.EqualFold(filepath.Base(x.Path), "kopia.exe") {
		for i, a := range x.Args {
			if a == "--no-use-keyring" { // 같은 설정의 Windows 이름이다. 없는 이름을 주면 Kopia가 켜지지 않는다
				x.Args[i] = "--no-use-credential-manager"
			}
		}
		x.Stderr = &plainer{to: x.Stderr}
	}
}

// same 은 Windows의 오류 번호와, 같은 일을 리눅스에서 부르는 말이다. 엔진의 말을 가르는 곳(internal/engine/kopia)은 리눅스의 말만 안다.
var same = []struct {
	no   syscall.Errno
	word string
}{
	{windows.ERROR_DISK_FULL, "no space left on device"}, {windows.ERROR_HANDLE_DISK_FULL, "no space left on device"}, {1295, "disk quota exceeded"},
	{windows.ERROR_ACCESS_DENIED, "permission denied"}, {windows.ERROR_WRITE_PROTECT, "read-only"},
	{windows.WSAECONNREFUSED, "connection refused"}, {windows.WSAETIMEDOUT, "i/o timeout"}, {windows.WSAENETUNREACH, "network is unreachable"},
	{windows.WSAEHOSTUNREACH, "no route to host"}, {windows.WSAECONNRESET, "connection reset"}, {windows.WSAHOST_NOT_FOUND, "no such host"},
	// 디스크가 뽑혔거나 공유 폴더에 닿지 못한다
	{windows.ERROR_NOT_READY, gone}, {windows.ERROR_BAD_NETPATH, gone}, {windows.ERROR_BAD_NET_NAME, gone}, {windows.ERROR_NETNAME_DELETED, gone}, {windows.ERROR_DEV_NOT_EXIST, gone},
	{windows.ERROR_NO_SUCH_DEVICE, gone}, {windows.ERROR_DEVICE_NOT_CONNECTED, gone}, {windows.ERROR_DEVICE_REMOVED, gone}, {windows.ERROR_FILE_INVALID, gone}, {windows.ERROR_NETWORK_UNREACHABLE, gone},
	{windows.ERROR_BAD_NETPATH, gone}, {windows.ERROR_NO_NET_OR_BAD_PATH, gone}, {windows.ERROR_UNEXP_NET_ERR, gone}, {windows.ERROR_SEM_TIMEOUT, gone}, {windows.ERROR_LOGON_FAILURE, "permission denied"},
}

const gone = "cannot access storage path"

// words 는 이 PC의 말로 된 오류 문장이다. 한국어 Windows에서는 한국어로 나오므로, 문장을 적어 두지 않고 번호로 물어 만든다. 엔진도 Go라서 똑같이 묻는다.
var words = sync.OnceValue(func() map[string]string {
	m := map[string]string{}
	for _, s := range same {
		if t := s.no.Error(); len(t) > 8 {
			m[t] = s.word
		}
	}
	return m
})

// plainer 는 엔진이 한 말은 그대로 두고, 아는 Windows 오류가 있으면 그 줄 뒤에 같은 뜻의 말을 덧붙인다.
type plainer struct {
	to   io.Writer
	last []byte
}

func (p *plainer) Write(b []byte) (int, error) {
	if _, err := p.to.Write(b); err != nil {
		return 0, err
	}
	p.last = append(p.last, b...)
	i := bytes.LastIndexByte(p.last, '\n')
	if i < 0 && len(p.last) < 64<<10 {
		return len(b), nil
	}
	text := string(p.last[:i+1])
	p.last = append(p.last[:0], p.last[i+1:]...)
	for t, w := range words() {
		if strings.Contains(text, t) {
			if _, err := io.WriteString(p.to, "("+w+")\n"); err != nil {
				return 0, err
			}
		}
	}
	return len(b), nil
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
