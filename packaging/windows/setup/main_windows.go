// noah-setup 은 노아를 설치하고, 새 판으로 바꾸고, 지운다. 설치할 파일은 이 프로그램의 끝에 zip으로 붙어 있고, 그 zip의 크기와 SHA-256이 안에 적혀 있다.
//
// 보통 권한으로 켜지면 주인(지금 로그인한 사람)을 알아 둔 다음, Windows의 확인 창을 거쳐 스스로를 관리자로 다시 켠다.
package main

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unsafe"

	win "golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform/windows"
)

// 만들 때 -ldflags -X 로 넣는다(packaging/windows/build). 설치된 폴더에 남는 것에는 묶음이 없어서 지우기만 한다.
var version, payloadSize, payloadSHA string

const (
	service = "Noah"
	regKey  = `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\Noah`
	openExe = "noah-open.exe"
	selfExe = "noah-setup.exe"
	title   = "노아"
)

type options struct {
	quiet, remove bool
	owner         string
}

func main() {
	_ = win.SetDefaultDllDirectories(win.LOAD_LIBRARY_SEARCH_SYSTEM32) // 받은 폴더에 함께 놓인 가짜 DLL을 부르지 않는다
	_ = win.SetDllDirectory("")
	var o options
	args := os.Args[1:]
	for len(args) > 0 {
		switch args[0] {
		case "--quiet":
			o.quiet = true
		case "uninstall":
			o.remove = true
		case "--owner":
			if len(args) < 2 {
				finish(o, errors.New("--owner 뒤에 계정의 SID를 적어 주세요"))
			}
			o.owner, args = args[1], args[1:]
		default:
			finish(o, fmt.Errorf("모르는 말입니다: %s\nnoah-setup.exe [uninstall] [--quiet] [--owner SID]", args[0]))
		}
		args = args[1:]
	}
	if payloadSHA == "" {
		o.remove = true
	}
	if !win.GetCurrentProcessToken().IsElevated() {
		finish(o, raise(o))
	}
	finish(o, elevated(o))
}

func finish(o options, err error) {
	if err == nil {
		os.Exit(0)
	}
	if errors.Is(err, errQuiet) {
		os.Exit(1)
	}
	if o.quiet {
		fmt.Fprintln(os.Stderr, "안 됐습니다:", err)
	} else {
		show(win.MB_ICONERROR, "안 됐습니다.\n\n"+err.Error())
	}
	os.Exit(1)
}

var errQuiet = errors.New("이미 알렸습니다")

func show(kind uint32, text string) int32 {
	t, _ := win.UTF16PtrFromString(text)
	c, _ := win.UTF16PtrFromString(title)
	r, _ := win.MessageBox(0, t, c, kind|win.MB_SETFOREGROUND)
	return r
}

// raise 는 보통 권한에서 하는 일이다: 물어보고, 관리자로 다시 켜고, 끝나면 화면을 연다. 화면은 관리자 권한으로 열지 않는다.
func raise(o options) error {
	u, err := win.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	args := "--owner " + u.User.Sid.String()
	if o.remove {
		args = "uninstall"
	}
	if o.quiet {
		args += " --quiet"
	} else if o.remove {
		if show(win.MB_ICONQUESTION|win.MB_YESNO, "노아를 이 PC에서 지울까요?\n\n프로그램만 지웁니다. 백업한 사본과 노아의 설정, 기록은 그대로 남습니다.\n복구 종이를 버리지 마세요. 사본은 그 종이로 엽니다.") != idYes {
			return errQuiet
		}
	} else if show(win.MB_ICONQUESTION|win.MB_YESNO, "노아 "+version+"을(를) 설치할까요?\n\n폴더를 외장 디스크나 공유 폴더에 백업하고, 되살려서 확인합니다. PC를 켜면 저절로 돕니다.\n\n다음 창에 \"게시자: 알 수 없음\"이라고 나옵니다. 아직 서명을 하지 않아서입니다. 받은 곳이 노아의 GitHub 릴리스가 맞는지 확인하고 계속하세요.") != idYes {
		return errQuiet
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	code, err := runAs(self, args)
	if errors.Is(err, win.ERROR_CANCELLED) {
		return errors.New("관리자 확인을 하지 않아서 멈췄습니다. 바뀐 것은 없습니다")
	}
	if err != nil {
		return err
	}
	if code != 0 {
		return errQuiet // 관리자로 켠 쪽이 까닭을 이미 보여 주었다
	}
	if !o.remove && !o.quiet {
		dir, err := programs()
		if err != nil {
			return err
		}
		return start(filepath.Join(dir, openExe))
	}
	return nil
}

func programs() (string, error) {
	d, err := win.KnownFolderPath(win.FOLDERID_ProgramFiles, 0)
	return filepath.Join(d, "Noah"), err
}

func elevated(o options) error {
	// 새로 만드는 것의 주인을 관리자 묶음으로 한다. 사람이 주인이면 보통 권한으로도 권한을 고쳐 쓸 수 있다
	ba, err := win.CreateWellKnownSid(win.WinBuiltinAdministratorsSid)
	if err != nil {
		return err
	}
	var tok win.Token
	if err := win.OpenProcessToken(win.CurrentProcess(), win.TOKEN_ADJUST_DEFAULT|win.TOKEN_QUERY, &tok); err != nil {
		return err
	}
	defer tok.Close()
	if err := win.SetTokenInformation(tok, win.TokenOwner, (*byte)(unsafe.Pointer(&ba)), uint32(unsafe.Sizeof(ba))); err != nil {
		return fmt.Errorf("새 파일의 주인을 정하지 못했습니다: %w", err)
	}
	runtime.KeepAlive(ba)
	dir, err := programs()
	if err != nil {
		return err
	}
	if o.remove {
		if err := uninstall(dir); err != nil {
			return err
		}
		if !o.quiet {
			show(win.MB_ICONINFORMATION, "노아를 지웠습니다.\n\n백업한 사본은 그대로 있습니다. 복구 종이로 열 수 있습니다.\n설정과 기록도 C:\\ProgramData\\Noah 에 남아 있습니다. 다시 설치하면 이어서 씁니다.")
		}
		return nil
	}
	u, err := tok.GetTokenUser()
	if err != nil {
		return err
	}
	name, err := install(dir, o.owner, u.User.Sid.String())
	if err != nil {
		return err
	}
	if !o.quiet {
		show(win.MB_ICONINFORMATION, "노아를 설치했습니다. 화면에 들어갈 수 있는 사람(노아의 주인)은 "+name+"입니다.\n\n시작 메뉴의 \"노아\"로 화면을 엽니다. 폴더와 보관할 곳을 고르고, 복구 종이를 꼭 인쇄하세요.")
	}
	return nil
}

// payload 는 이 프로그램의 끝에 붙은 묶음을 메모리에 읽어 확인한다. 디스크에서 두 번 읽지 않으므로, 확인한 다음에 바꿔치기할 틈이 없다.
func payload() (*zip.Reader, error) {
	n, err := strconv.ParseInt(payloadSize, 10, 64)
	if err != nil || n <= 0 || n > 1<<30 {
		return nil, errors.New("설치할 파일이 들어 있지 않습니다. 릴리스에서 설치 파일을 다시 받아 주세요")
	}
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	f, err := os.Open(self)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if _, err := f.Seek(-n, io.SeekEnd); err != nil {
		return nil, errors.New("설치 파일이 잘렸습니다. 다시 받아 주세요")
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(f, b); err != nil {
		return nil, err
	}
	if h := sha256.Sum256(b); hex.EncodeToString(h[:]) != payloadSHA {
		return nil, errors.New("설치 파일이 받는 도중에 깨졌거나 바뀌었습니다. 설치하지 않았습니다. 다시 받아 주세요")
	}
	return zip.NewReader(bytes.NewReader(b), n)
}

// install 은 설치하고 주인의 이름을 준다. owner가 비었으면 전의 주인을, 그것도 없으면 me를 주인으로 한다.
func install(dir, owner, me string) (name string, err error) {
	if runtime.GOARCH != "amd64" {
		return "", errors.New("64비트 인텔/AMD Windows용입니다")
	}
	if v := win.RtlGetVersion(); v.MajorVersion < 10 || v.BuildNumber < 17763 {
		return "", fmt.Errorf("Windows 10 1809(빌드 17763)나 그 뒤여야 합니다. 이 PC는 빌드 %d입니다", v.BuildNumber)
	}
	old, versionErr := installedVersion()
	if versionErr != nil {
		return "", fmt.Errorf("설치된 노아의 버전을 읽지 못해 기존 설치를 유지합니다: %w", versionErr)
	}
	if older(version, old) {
		return "", errors.New("이미 더 새 노아가 설치되어 있거나 버전 순서를 확인할 수 없습니다. 설치를 중지했습니다. 설치 파일과 기존 버전을 확인하세요. 설정과 사본은 그대로 두세요")
	}
	z, err := payload()
	if err != nil {
		return "", err
	}
	data, err := win.KnownFolderPath(win.FOLDERID_ProgramData, 0)
	if err != nil {
		return "", err
	}
	state := filepath.Join(data, "Noah")
	if err := windows.NewPrivateDir(state); err != nil { // ProgramData에는 아무나 폴더를 만들 수 있다. 남이 먼저 만들어 두었으면 멈춘다
		return "", fmt.Errorf("%w\n설정을 둘 폴더를 믿을 수 없어 멈췄습니다. 노아가 만든 것이 아니면 관리자가 그 폴더를 다른 이름으로 옮긴 다음 다시 하세요", err)
	}
	// 전의 주인은 폴더를 믿어도 된다는 것을 확인한 다음에 읽는다. 먼저 읽으면, 남이 만들어 둔 폴더에 적힌 사람이 주인이 될 틈이 있다
	if owner == "" {
		owner = windows.Owner(state)
	}
	if owner == "" {
		owner = me
	}
	who, err := win.StringToSid(owner)
	if err != nil {
		return "", fmt.Errorf("주인의 SID를 읽지 못했습니다: %w", err)
	}
	name, domain, kind, err := who.LookupAccount("")
	if err != nil || kind != win.SidTypeUser {
		return "", errors.New("노아의 주인은 이 PC의 사용자 계정이어야 합니다. 전의 주인 계정을 지웠다면, 새 주인으로 로그인해서 설치 파일을 다시 실행하거나 --owner 뒤에 새 주인의 SID를 적어 주세요")
	}

	m, err := mgr.Connect()
	if err != nil {
		return "", err
	}
	defer m.Disconnect()
	was, err := stop(m)
	if err != nil {
		return "", err
	}
	put, err := place(z, dir)
	if err != nil {
		put.undo()
		if was {
			err = errors.Join(err, run(m))
		}
		return "", fmt.Errorf("파일을 놓지 못해 되돌렸습니다: %w", err)
	}
	ownerFile := filepath.Join(state, windows.OwnerFile)
	oldOwner, _ := os.ReadFile(ownerFile)
	if err := settle(m, dir, ownerFile, who.String()); err != nil { // 새것을 다 갖추지 못했으면 옛것으로 돌아간다. 백업이 멈춘 채로 두지 않는다
		_, e := stop(m)
		put.undo()
		if oldOwner != nil {
			e = errors.Join(e, os.WriteFile(ownerFile, oldOwner, 0o600))
		}
		if len(put.olds) == 0 { // 처음 설치였다. 없는 프로그램을 가리키는 서비스를 남기지 않는다
			if s, err := m.OpenService(service); err == nil {
				e = errors.Join(e, s.Delete(), s.Close())
			}
		}
		if was {
			e = errors.Join(e, run(m))
		}
		return "", errors.Join(fmt.Errorf("설치를 마치지 못해 되돌렸습니다: %w", err), e)
	}
	put.done()
	return domain + `\` + name, nil
}

// settle 은 파일을 놓은 다음의 일이다.
func settle(m *mgr.Mgr, dir, ownerFile, owner string) error {
	if err := windows.GuardStore(filepath.Join(dir, "engine")); err != nil { // 시험 칸(앱 칸)의 프로그램이 엔진을 읽지 못하게 한다
		return err
	}
	if err := os.WriteFile(ownerFile, []byte(owner+"\n"), 0o600); err != nil {
		return err
	}
	if err := register(m, filepath.Join(dir, "noah-service.exe")); err != nil {
		return fmt.Errorf("서비스를 등록하지 못했습니다: %w", err)
	}
	if err := listed(dir); err != nil {
		return err
	}
	if err := shortcut(filepath.Join(dir, openExe)); err != nil {
		return fmt.Errorf("시작 메뉴에 넣지 못했습니다: %w", err)
	}
	return run(m)
}

type placed struct{ news, olds [][2]string }

// place 는 새 파일을 옆에 다 풀어 놓은 다음 이름만 바꾼다. 켜져 있는 파일도 이름은 바꿀 수 있어서, 창 하나가 열려 있어도 새 판으로 바뀐다.
func place(z *zip.Reader, dir string) (p placed, err error) {
	if err := windows.Plain(filepath.Dir(dir)); err != nil {
		return p, err
	}
	var r [4]byte
	if _, err := rand.Read(r[:]); err != nil {
		return p, err
	}
	tag := hex.EncodeToString(r[:])
	var todo []string
	for _, f := range z.File {
		if strings.HasSuffix(f.Name, "/") || !filepath.IsLocal(f.Name) {
			return p, fmt.Errorf("묶음에 이상한 이름이 있습니다: %q", f.Name)
		}
		to := filepath.Join(dir, filepath.FromSlash(f.Name))
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return p, err
		}
		if err := windows.Plain(filepath.Dir(to)); err != nil {
			return p, err
		}
		in, err := f.Open()
		if err != nil {
			return p, err
		}
		tmp := to + ".new-" + tag
		p.news = append(p.news, [2]string{tmp, ""})
		out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755)
		if err == nil {
			_, err = io.Copy(out, in)
			err = errors.Join(err, out.Sync(), out.Close())
		}
		if err = errors.Join(err, in.Close()); err != nil {
			return p, err
		}
		todo = append(todo, to)
	}
	for i, to := range todo {
		if _, err := os.Lstat(to); err == nil {
			old := to + ".old-" + tag
			if err := os.Rename(to, old); err != nil {
				return p, err
			}
			p.olds = append(p.olds, [2]string{old, to})
		}
		if err := os.Rename(p.news[i][0], to); err != nil {
			return p, err
		}
		p.news[i][1] = to
	}
	return p, nil
}

func (p placed) undo() {
	for _, n := range p.news {
		_ = os.Remove(n[0])
		if n[1] != "" {
			_ = os.Remove(n[1])
		}
	}
	for _, o := range p.olds {
		_ = os.Rename(o[0], o[1])
	}
}

func (p placed) done() {
	for _, o := range p.olds {
		removeOrLater(o[0])
	}
}

// removeOrLater 는 지금 못 지우면(켜져 있으면) 다음에 켤 때 Windows가 지우게 한다.
func removeOrLater(p string) {
	if os.Remove(p) == nil {
		return
	}
	if n, err := win.UTF16PtrFromString(p); err == nil {
		_ = win.MoveFileEx(n, nil, win.MOVEFILE_DELAY_UNTIL_REBOOT)
	}
}

func stop(m *mgr.Mgr) (was bool, err error) {
	s, err := m.OpenService(service)
	if errors.Is(err, win.ERROR_SERVICE_DOES_NOT_EXIST) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer s.Close()
	st, err := s.Query()
	if err != nil || st.State == svc.Stopped {
		return false, err
	}
	if _, err := s.Control(svc.Stop); err != nil && !errors.Is(err, win.ERROR_SERVICE_NOT_ACTIVE) {
		return true, fmt.Errorf("돌고 있는 노아를 멈추지 못했습니다: %w", err)
	}
	return true, wait(s, svc.Stopped)
}

func wait(s *mgr.Service, want svc.State) error {
	for range 300 {
		st, err := s.Query()
		if err != nil {
			return err
		}
		if st.State == want {
			return nil
		}
		if want == svc.Running && st.State == svc.Stopped {
			return errors.New("노아 서비스가 켜지다가 멈췄습니다. 까닭은 관리자로 C:\\ProgramData\\Noah\\service.log 를 열어 보세요")
		}
		time.Sleep(200 * time.Millisecond)
	}
	return errors.New("노아 서비스가 1분 안에 답하지 않습니다")
}

func run(m *mgr.Mgr) error {
	s, err := m.OpenService(service)
	if err != nil {
		return err
	}
	defer s.Close()
	if err := s.Start(); err != nil && !errors.Is(err, win.ERROR_SERVICE_ALREADY_RUNNING) {
		return fmt.Errorf("노아 서비스를 켜지 못했습니다: %w", err)
	}
	return wait(s, svc.Running)
}

func register(m *mgr.Mgr, exe string) error {
	c := mgr.Config{ServiceType: win.SERVICE_WIN32_OWN_PROCESS, StartType: mgr.StartAutomatic, ErrorControl: mgr.ErrorNormal, DisplayName: "노아 백업",
		Description: "고른 폴더를 백업하고, 되살려서 원본과 견줍니다. 끄면 백업이 멈춥니다.", ServiceStartName: "LocalSystem"}
	s, err := m.OpenService(service)
	switch {
	case errors.Is(err, win.ERROR_SERVICE_DOES_NOT_EXIST):
		if s, err = m.CreateService(service, exe, c); err != nil {
			return err
		}
	case err != nil:
		return err
	default:
		c.BinaryPathName = `"` + exe + `"`
		if err := s.UpdateConfig(c); err != nil {
			_ = s.Close()
			return err
		}
	}
	defer s.Close()
	again := func(sec int) mgr.RecoveryAction {
		return mgr.RecoveryAction{Type: mgr.ServiceRestart, Delay: time.Duration(sec) * time.Second}
	}
	if err := s.SetRecoveryActions([]mgr.RecoveryAction{again(5), again(30), again(120)}, 86400); err != nil {
		return err
	}
	return s.SetRecoveryActionsOnNonCrashFailures(true)
}

func installedVersion() (string, error) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, regKey, registry.QUERY_VALUE|registry.WOW64_64KEY)
	if errors.Is(err, registry.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer k.Close()
	v, _, err := k.GetStringValue("DisplayVersion")
	if err == nil && v == "" {
		err = errors.New("설치 버전이 비어 있습니다")
	}
	return v, err
}

// older는 옛 판이거나 순서를 확인할 수 없는 교체를 거절한다.
func older(a, b string) bool {
	num := func(s string) (out []int) {
		s = strings.TrimSuffix(s, "-windows-dev")
		for _, p := range strings.Split(s, ".") {
			n, err := strconv.Atoi(p)
			if err != nil || n < 0 || strconv.Itoa(n) != p {
				return nil
			}
			out = append(out, n)
		}
		return
	}
	x, y := num(a), num(b)
	if len(x) != 3 || b != "" && len(y) != 3 {
		return true
	}
	order := slices.Compare(x, y)
	return order < 0 || order == 0 && strings.HasSuffix(a, "-windows-dev") && !strings.HasSuffix(b, "-windows-dev")
}

// listed 는 Windows 설정의 "설치된 앱"에 넣는다.
func listed(dir string) error {
	k, _, err := registry.CreateKey(registry.LOCAL_MACHINE, regKey, registry.SET_VALUE|registry.WOW64_64KEY)
	if err != nil {
		return err
	}
	defer k.Close()
	self := `"` + filepath.Join(dir, selfExe) + `" uninstall`
	for _, v := range [][2]string{{"DisplayName", "노아 (Noah)"}, {"DisplayVersion", version}, {"Publisher", "HackNyang"}, {"InstallLocation", dir}, {"UninstallString", self}, {"QuietUninstallString", self + " --quiet"},
		{"URLInfoAbout", "https://github.com/hacknyang-back/Disaster-Recovery-Center-DRC"}, {"Comments", "지워도 백업한 사본과 설정은 남습니다"}} {
		if err := k.SetStringValue(v[0], v[1]); err != nil {
			return err
		}
	}
	return errors.Join(k.SetDWordValue("NoModify", 1), k.SetDWordValue("NoRepair", 1))
}

func menu() (string, error) {
	d, err := win.KnownFolderPath(win.FOLDERID_CommonPrograms, 0)
	return filepath.Join(d, "노아.lnk"), err
}

func uninstall(dir string) error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	if _, err := stop(m); err != nil {
		return err
	}
	if s, err := m.OpenService(service); err == nil {
		err = s.Delete()
		_ = s.Close()
		if err != nil && !errors.Is(err, win.ERROR_SERVICE_MARKED_FOR_DELETE) {
			return err
		}
	}
	if l, err := menu(); err == nil {
		_ = os.Remove(l)
	}
	if err := registry.DeleteKey(registry.LOCAL_MACHINE, regKey); err != nil && !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	if err := windows.Plain(dir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	// 켜져 있는 자기 자신은 지울 수 없다. 이름을 바꿔 두고, 다음에 켤 때 Windows가 지우게 한다
	if self, err := os.Executable(); err == nil && strings.EqualFold(filepath.Dir(self), dir) {
		_ = os.Rename(self, filepath.Join(dir, fmt.Sprintf("delete-me-%d.exe", time.Now().UnixNano())))
	}
	var left []string
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil {
			left = append(left, p)
		}
		return nil
	})
	slices.Reverse(left) // 안의 것부터
	for _, p := range left {
		removeOrLater(p)
	}
	return nil
}
