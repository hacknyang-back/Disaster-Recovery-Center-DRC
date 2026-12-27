//go:build windows

package windows

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"unsafe"

	win "golang.org/x/sys/windows"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/proc"
)

// 시험 칸은 AppContainer로 만든다. 웹 브라우저가 못 믿을 페이지를 가두는 데 쓰는 Windows의 기능이다. 칸 안의 프로그램은
// 우리 계정이 볼 수 있는 것 가운데 "이 칸에도 허락한다"고 적힌 것만 볼 수 있고, 네트워크는 허락하지 않으면 같은 컴퓨터에도 닿지 못한다.
// 리눅스처럼 빈 뿌리를 만드는 것이 아니라서 Windows 폴더와 Program Files는 읽힌다. 정말 막혔는지는 안에서 일부러 해 보고 확인한다(Probe).
// 하나라도 안 되면 켜지 않는다. 칸 없이 켜는 길은 없다.

var (
	userenv     = win.NewLazySystemDLL("userenv.dll")
	deriveSID   = userenv.NewProc("DeriveAppContainerSidFromAppContainerName")
	lowBox      = win.NewLazySystemDLL("ntdll.dll").NewProc("NtCreateLowBoxToken")
	attrJobList = uintptr(0x0002000D) // PROC_THREAD_ATTRIBUTE_JOB_LIST
)

const (
	mayRead  = 0x1200A9 // 읽기와 실행
	mayWrite = 0x1F01FF // 시험 폴더 안에서는 무엇이든
)

// roomSID 는 칸의 이름이다. 프로그램과 붙일 자리마다 이름이 달라서, 한 칸에 허락한 엔진과 저장소가 다른 칸에는 보이지 않는다.
// 허락은 저장소에 남으므로 이름이 하나뿐이면, 도중에 꺼져 거두지 못한 저장소가 다음 칸에도 보인다(시험에서 드러났다).
func roomSID(program string, ro []platform.Bind) (*win.SID, error) {
	h := sha256.New()
	for _, r := range ro {
		fmt.Fprintf(h, "%s\x00", strings.ToLower(Final(r.Host)))
	}
	name := "HackNyang.Noah." + strings.TrimSuffix(strings.ToLower(filepath.Base(program)), ".exe")
	n, err := win.UTF16PtrFromString(fmt.Sprintf("%.40s.%x", name, h.Sum(nil)[:10]))
	if err != nil {
		return nil, err
	}
	var s *win.SID
	if r, _, _ := deriveSID.Call(uintptr(unsafe.Pointer(n)), uintptr(unsafe.Pointer(&s))); r != 0 {
		return nil, hr("칸의 이름 만들기", uint32(r))
	}
	defer win.FreeSid(s)
	return s.Copy()
}

// LeaveRoom 은 폴더에 적힌 칸의 이름을 모두 거둔다. 노아의 것인 자리(저장소, 엔진, 프로그램)에만 쓴다.
// 남겨 두면 안 된다. 어떤 앱 칸의 이름이 적힌 폴더는 Windows가 무결성이 낮은 프로그램에게 읽기까지 막는다. 되살리는 엔진이 바로 그렇게 돌아서,
// 되살려 보기를 한 다음부터 되살리기가 끝나지 않았다(시험에서 드러났다). 칸은 쓰고 나서 거두고, 도중에 꺼져 남은 것은 다음 일을 하기 전에 거둔다.
func LeaveRoom(p string) error { return leave(p, nil) }

// leave 는 only의 이름만 거둔다. 비우면 칸의 이름을 모두 거둔다. 칸이 끝날 때는 자기 이름만 거둔다. 같은 엔진을 쓰는 다른 칸이 돌고 있을 수 있다.
func leave(p string, only *win.SID) error {
	if ok, err := aclDisk(p); err != nil || !ok {
		return err
	}
	sd, err := win.GetNamedSecurityInfo(p, win.SE_FILE_OBJECT, win.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	old, _, err := sd.DACL()
	if err != nil || old == nil {
		return err
	}
	var gone []win.EXPLICIT_ACCESS
	for i := range uint32(old.AceCount) {
		var a *win.ACCESS_ALLOWED_ACE
		if win.GetAce(old, i, &a) != nil || a.Header.AceType != win.ACCESS_ALLOWED_ACE_TYPE || a.Header.AceFlags&win.INHERITED_ACE != 0 {
			continue
		}
		if s := (*win.SID)(unsafe.Pointer(&a.SidStart)); strings.HasPrefix(s.String(), "S-1-15-2-") && s.SubAuthorityCount() == 8 && (only == nil || s.Equals(only)) {
			gone = append(gone, win.EXPLICIT_ACCESS{AccessMode: win.REVOKE_ACCESS,
				Trustee: win.TRUSTEE{TrusteeForm: win.TRUSTEE_IS_SID, TrusteeType: win.TRUSTEE_IS_UNKNOWN, TrusteeValue: win.TrusteeValueFromSID(s)}})
		}
	}
	if len(gone) == 0 {
		return nil
	}
	acl, err := win.ACLFromEntries(gone, old)
	runtime.KeepAlive(sd)
	if err != nil {
		return err
	}
	return win.SetNamedSecurityInfo(p, win.SE_FILE_OBJECT, win.DACL_SECURITY_INFORMATION, nil, nil, acl, nil)
}

func aclDisk(p string) (bool, error) {
	if ShareOf(p) != "" { // 권한은 저쪽 컴퓨터의 것이다. 이 PC에서 정한 이름을 적어도 뜻이 없다
		return false, nil
	}
	mount, guid, err := volumeOf(p)
	if err != nil || guid == "" {
		return false, err
	}
	n, err := win.UTF16PtrFromString(mount)
	if err != nil {
		return false, err
	}
	var flags uint32
	if err := win.GetVolumeInformation(n, nil, 0, nil, nil, &flags, nil, 0); err != nil {
		return false, err
	}
	return flags&win.FILE_PERSISTENT_ACLS != 0, nil
}

// grant 는 칸에 이 자리를 허락한다. 이미 허락돼 있으면 아무것도 고치지 않는다. 폴더면 안에 새로 생기는 것도 물려받는다.
func grant(p string, sid *win.SID, mask win.ACCESS_MASK) error {
	sd, err := win.GetNamedSecurityInfo(p, win.SE_FILE_OBJECT, win.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	old, _, err := sd.DACL()
	if err != nil || old == nil {
		return errors.Join(errors.New("권한을 읽지 못했습니다"), err)
	}
	st, err := os.Lstat(p)
	if err != nil {
		return err
	}
	for i := range uint32(old.AceCount) {
		var a *win.ACCESS_ALLOWED_ACE
		if win.GetAce(old, i, &a) == nil && a.Header.AceType == win.ACCESS_ALLOWED_ACE_TYPE && a.Mask&mask == mask &&
			(!st.IsDir() || a.Header.AceFlags&3 == 3) && a.Header.AceFlags&win.INHERIT_ONLY_ACE == 0 && (*win.SID)(unsafe.Pointer(&a.SidStart)).Equals(sid) {
			return nil
		}
	}
	inherit := uint32(win.NO_INHERITANCE)
	if st.IsDir() {
		inherit = win.SUB_CONTAINERS_AND_OBJECTS_INHERIT
	}
	acl, err := win.ACLFromEntries([]win.EXPLICIT_ACCESS{{AccessPermissions: mask, AccessMode: win.GRANT_ACCESS, Inheritance: inherit,
		Trustee: win.TRUSTEE{TrusteeForm: win.TRUSTEE_IS_SID, TrusteeType: win.TRUSTEE_IS_UNKNOWN, TrusteeValue: win.TrusteeValueFromSID(sid)}}}, old)
	if err != nil {
		return err
	}
	return win.SetNamedSecurityInfo(p, win.SE_FILE_OBJECT, win.DACL_SECURITY_INFORMATION, nil, nil, acl, nil)
}

// rename 은 칸 안에서 부르기로 한 이름(/drc/room)을 진짜 경로로 바꾼다. Windows의 칸은 이름을 바꿔 붙일 수 없어서, 부탁의 글(JSON)에서 바꾼다.
func rename(in []byte, binds []platform.Bind) ([]byte, error) {
	if len(bytes.TrimSpace(in)) == 0 {
		return in, nil
	}
	d := json.NewDecoder(bytes.NewReader(in))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	var walk func(any) any
	walk = func(v any) any {
		switch x := v.(type) {
		case string:
			return renamed(x, binds)
		case []any:
			for i := range x {
				x[i] = walk(x[i])
			}
		case map[string]any:
			for k := range x {
				x[k] = walk(x[k])
			}
		}
		return v
	}
	return json.Marshal(walk(v))
}

func renamed(s string, binds []platform.Bind) string {
	for _, b := range binds {
		if rest, ok := strings.CutPrefix(s, b.In); ok && b.In != "" && b.In != b.Host && (rest == "" || rest[0] == '/') {
			return b.Host + filepath.FromSlash(rest)
		}
	}
	return s
}

// inside 는 p가 dir이거나 그 안인지다. 둘 다 진짜 경로(Final)여야 한다. filepath.Rel은 쓰지 않는다:
// 공유 폴더의 맨 위는 끝에 \가 붙기도 하고 안 붙기도 하는데, Rel(`\\서버\이름`, `\\서버\이름\`)은 끝나지 않는다(Go 1.27.5).
func inside(p, dir string) bool {
	p, dir = strings.TrimRight(filepath.Clean(p), `\`)+`\`, strings.TrimRight(filepath.Clean(dir), `\`)+`\`
	return len(p) >= len(dir) && strings.EqualFold(p[:len(dir)], dir)
}

// Inside 는 화면의 부탁을 확인하는 쪽이 쓴다.
func Inside(p, dir string) bool { return inside(p, dir) }

// Sandbox 는 떼어 놓은 칸에서 프로그램을 켠다. 칸을 만들지 못했으면 ErrNoIsolation이다.
func (w Windows) Sandbox(ctx context.Context, s platform.SandboxSpec) (proc.Result, error) {
	none := proc.Result{Code: -1}
	no := func(f string, a ...any) (proc.Result, error) {
		return none, fmt.Errorf("%w: "+f, append([]any{platform.ErrNoIsolation}, a...)...)
	}
	if w.noIsolation {
		return no("격리를 껐습니다")
	}
	program := s.Program
	if _, err := os.Lstat(program + ".exe"); err == nil { // 부르는 쪽은 "drc-fetch"라고만 적는다
		program += ".exe"
	}
	for _, r := range s.Writable {
		for _, bad := range slices.Concat(s.Probe.Hidden, s.Probe.DenyWrite) {
			if inside(Final(bad), Final(r.Host)) {
				return no("시험 폴더와 지킬 폴더가 겹칩니다")
			}
		}
	}
	for _, r := range s.ReadOnly {
		at, err := finalPath(r.Host)
		if err != nil {
			return no("칸에 붙일 것을 읽지 못했습니다(%v)", err)
		}
		for _, h := range s.Probe.Hidden {
			if inside(Final(h), at) {
				return no("칸에 붙일 폴더 안에 가려야 할 폴더가 있습니다")
			}
		}
	}
	if len(s.Writable) == 0 {
		return no("시험 폴더가 없습니다")
	}
	sid, err := roomSID(program, s.ReadOnly)
	if err != nil {
		return no("%v", err)
	}
	room := s.Writable[0].Host
	ro := slices.Clone(s.ReadOnly)
	for i, r := range ro {
		if ok, err := aclDisk(r.Host); err == nil && ok {
			continue
		}
		// 공유 폴더에는 네트워크를 끊은 칸이 닿지 못하고, FAT와 exFAT에는 "이 칸은 읽기만"이라고 적을 수 없다. 통째로 받아 와서 시험한다
		tmp, err := os.MkdirTemp(filepath.Dir(room), "copy-")
		if err != nil {
			return none, err
		}
		defer os.RemoveAll(tmp)
		if err := Bring(ctx, r.Host, filepath.Join(tmp, "s")); err != nil {
			if ctx.Err() != nil {
				return none, ctx.Err()
			}
			return no("%v", err)
		}
		ro[i].Host = filepath.Join(tmp, "s")
	}
	defer leave(program, sid)
	if err := grant(program, sid, mayRead); err != nil {
		return no("프로그램을 칸에 보여 주지 못했습니다(%v)", err)
	}
	for _, r := range ro {
		defer leave(r.Host, sid)
		if err := grant(r.Host, sid, mayRead); err != nil {
			return no("%s을(를) 칸에 보여 주지 못했습니다(%v)", filepath.Base(r.Host), err)
		}
	}
	for _, r := range s.Writable {
		if err := grant(r.Host, sid, mayWrite); err != nil {
			return no("시험 폴더를 칸에 내주지 못했습니다(%v)", err)
		}
	}
	binds := slices.Concat(ro, s.Writable)
	in, err := rename(s.Stdin, binds)
	if err != nil {
		return none, fmt.Errorf("칸에 줄 부탁을 읽지 못했습니다: %w", err)
	}
	args := slices.Clone(s.Args)
	for i := range args {
		args[i] = renamed(args[i], binds)
	}
	r, err := launch(ctx, sid, program, args, in, room, s.Network)
	if err != nil && ctx.Err() == nil {
		return no("%v", err)
	}
	return r, err
}

// Bring 은 저장소를 우리만 쓰는 폴더로 통째로 받아 온다. 빈자리가 모자라면 하지 않는다. 링크는 따라가지 않고 두고 온다.
func Bring(ctx context.Context, from, to string) error {
	st, err := os.Lstat(from)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return copyOne(from, to, st.Size())
	}
	var need int64
	if err := filepath.WalkDir(from, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		i, err := d.Info()
		if err == nil {
			need += i.Size()
		}
		return err
	}); err != nil {
		return fmt.Errorf("보관한 곳을 읽지 못했습니다: %w", err)
	}
	if free, err := (Windows{}).FreeBytes(filepath.Dir(to)); err != nil || free < need*2+1<<30 {
		return fmt.Errorf("공유 폴더나 exFAT 디스크에 있는 사본은 이 PC로 먼저 받아 와서 되살립니다. 이 PC의 Windows가 있는 디스크에 빈자리가 %dGB쯤 있어야 합니다. 자리가 없으면 복구 종이의 4번 명령으로 바로 되살릴 수 있습니다", need*2>>30+2)
	}
	return filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		rel, err := filepath.Rel(from, p)
		if err != nil {
			return err
		}
		switch at := filepath.Join(to, rel); {
		case d.IsDir():
			return os.Mkdir(at, 0o700)
		case d.Type().IsRegular():
			i, err := d.Info()
			if err != nil {
				return err
			}
			if need -= i.Size(); need < 0 {
				return errGrew
			}
			return copyOne(p, at, i.Size())
		}
		return nil
	})
}

var errGrew = errors.New("받아 오는 도중에 보관한 곳이 커졌습니다. 다시 해 주세요")

// copyOne 은 재어 둔 크기까지만 받는다. 받는 도중에 파일을 끝없이 키워 이 PC의 디스크를 채울 수 없다.
func copyOne(from, to string, size int64) error {
	f, err := os.Open(from)
	if err != nil {
		return err
	}
	defer f.Close()
	o, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	n, err := io.Copy(o, io.LimitReader(f, size+1))
	if err == nil && n > size {
		err = errGrew
	}
	return errors.Join(err, o.Close())
}

// caged 는 우리 토큰을 칸에 가둔 토큰이다. CreateProcess에 칸을 부탁하는 흔한 방법은 칸의 이름을 사람의 프로필에 등록해 두어야 해서,
// 이 PC에 흔적이 남는다. 토큰을 직접 만들면(Chromium이 하는 방법) 등록하지 않아도 된다.
func caged(sid *win.SID, network bool) (win.Token, error) {
	var mine win.Token
	if err := win.OpenProcessToken(win.CurrentProcess(), win.TOKEN_ALL_ACCESS, &mine); err != nil {
		return 0, err
	}
	defer mine.Close()
	var list []win.SIDAndAttributes
	var first unsafe.Pointer
	if network {
		for _, c := range []string{"S-1-15-3-1", "S-1-15-3-3"} { // 인터넷, 사무실 네트워크
			s, err := win.StringToSid(c)
			if err != nil {
				return 0, err
			}
			list = append(list, win.SIDAndAttributes{Sid: s, Attributes: win.SE_GROUP_ENABLED})
		}
		first = unsafe.Pointer(&list[0])
	}
	var out win.Token
	var o win.OBJECT_ATTRIBUTES
	o.Length = uint32(unsafe.Sizeof(o))
	r, _, _ := lowBox.Call(uintptr(unsafe.Pointer(&out)), uintptr(mine), win.TOKEN_ALL_ACCESS, uintptr(unsafe.Pointer(&o)), uintptr(unsafe.Pointer(sid)), uintptr(len(list)), uintptr(first), 0, 0)
	runtime.KeepAlive(list)
	if r != 0 {
		return 0, fmt.Errorf("칸의 토큰을 만들지 못했습니다: %w", win.NTStatus(r))
	}
	return out, nil
}

// pipePair 는 한쪽 끝만 자식에게 물려줄 수 있는 관이다.
func pipePair(childReads bool) (ours *os.File, child win.Handle, err error) {
	sa := win.SecurityAttributes{InheritHandle: 1}
	sa.Length = uint32(unsafe.Sizeof(sa))
	var r, w win.Handle
	if err := win.CreatePipe(&r, &w, &sa, 1<<16); err != nil {
		return nil, 0, err
	}
	mine, child := r, w
	if childReads {
		mine, child = w, r
	}
	if err := win.SetHandleInformation(mine, win.HANDLE_FLAG_INHERIT, 0); err != nil {
		return nil, 0, errors.Join(err, win.CloseHandle(r), win.CloseHandle(w))
	}
	return os.NewFile(uintptr(mine), "pipe"), child, nil
}

// launch 는 AppContainer 안에서 프로그램을 켜고 끝날 때까지 기다린다. 우리가 죽거나 ctx가 끝나면 그 자식까지 함께 멈춘다.
func launch(ctx context.Context, sid *win.SID, program string, args []string, stdin []byte, dir string, network bool) (proc.Result, error) {
	r := proc.Result{Code: -1}
	in, cin, err := pipePair(true)
	if err != nil {
		return r, err
	}
	defer in.Close()
	out, cout, err := pipePair(false)
	if err != nil {
		return r, errors.Join(err, win.CloseHandle(cin))
	}
	defer out.Close()
	said, cerr, err := pipePair(false)
	if err != nil {
		return r, errors.Join(err, win.CloseHandle(cin), win.CloseHandle(cout))
	}
	defer said.Close()
	closeChild := func() { _, _, _ = win.CloseHandle(cin), win.CloseHandle(cout), win.CloseHandle(cerr) }

	job, err := win.CreateJobObject(nil, nil)
	if err != nil {
		closeChild()
		return r, err
	}
	defer win.CloseHandle(job) // 닫히면 안에 남은 것이 모두 멈춘다
	var lim win.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	lim.BasicLimitInformation.LimitFlags = win.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE | win.JOB_OBJECT_LIMIT_DIE_ON_UNHANDLED_EXCEPTION
	if _, err := win.SetInformationJobObject(job, win.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&lim)), uint32(unsafe.Sizeof(lim))); err != nil {
		closeChild()
		return r, err
	}
	tok, err := caged(sid, network)
	if err != nil {
		closeChild()
		return r, err
	}
	defer tok.Close()
	attrs, err := win.NewProcThreadAttributeList(2)
	if err != nil {
		closeChild()
		return r, err
	}
	defer attrs.Delete()
	handles := []win.Handle{cin, cout, cerr}
	err = errors.Join(
		attrs.Update(attrJobList, unsafe.Pointer(&job), unsafe.Sizeof(job)),
		attrs.Update(win.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&handles[0]), uintptr(len(handles))*unsafe.Sizeof(handles[0])))
	if err != nil {
		closeChild()
		return r, err
	}
	si := win.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Flags = win.STARTF_USESTDHANDLES
	si.StdInput, si.StdOutput, si.StdErr = cin, cout, cerr
	path, err := win.UTF16PtrFromString(program)
	if err != nil {
		closeChild()
		return r, err
	}
	line, err := win.UTF16PtrFromString(win.ComposeCommandLine(append([]string{program}, args...)))
	if err != nil {
		closeChild()
		return r, err
	}
	cwd, err := win.UTF16PtrFromString(dir)
	if err != nil {
		closeChild()
		return r, err
	}
	var pi win.ProcessInformation
	err = win.CreateProcessAsUser(tok, path, line, nil, nil, true, win.EXTENDED_STARTUPINFO_PRESENT|win.CREATE_UNICODE_ENVIRONMENT|win.CREATE_NO_WINDOW, &roomEnv(dir)[0], cwd, &si.StartupInfo, &pi)
	runtime.KeepAlive(handles)
	closeChild()
	if err != nil {
		return r, fmt.Errorf("칸에서 프로그램을 켜지 못했습니다: %w", err)
	}
	defer win.CloseHandle(pi.Process)
	defer win.CloseHandle(pi.Thread)
	stop := context.AfterFunc(ctx, func() { _ = win.TerminateJobObject(job, 1) })
	defer stop()
	go func() { _, _ = in.Write(stdin); _ = in.Close() }()
	var o, e proc.Capped
	o.Max, e.Max = 64<<20, 64<<10
	done := make(chan struct{})
	go func() { _, _ = io.Copy(&e, said); close(done) }()
	_, _ = io.Copy(&o, out)
	<-done
	if _, err := win.WaitForSingleObject(pi.Process, win.INFINITE); err != nil {
		return r, err
	}
	var code uint32
	if err := win.GetExitCodeProcess(pi.Process, &code); err != nil {
		return r, err
	}
	r = proc.Result{Code: int(code), Stdout: o.Bytes(), Stderr: e.String(), Over: o.Over}
	return r, ctx.Err()
}

// roomEnv 는 칸에 주는 환경 변수의 전부다. 임시 폴더도 시험 폴더 안이다.
func roomEnv(room string) []uint16 {
	sys, _ := win.GetSystemWindowsDirectory()
	var b []uint16
	for _, e := range []string{"HOME=" + room, "LC_ALL=C.UTF-8", "SystemRoot=" + sys, "TEMP=" + room, "TMP=" + room, "TMPDIR=" + room, "TZ=UTC", "USERPROFILE=" + room, "windir=" + sys} {
		u, err := win.UTF16FromString(e)
		if err == nil {
			b = append(b, u...)
		}
	}
	return append(b, 0)
}
