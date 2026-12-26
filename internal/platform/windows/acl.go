//go:build windows

package windows

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unsafe"

	win "golang.org/x/sys/windows"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform"
)

// me 는 지금 도는 계정이다. 서비스에서는 LocalSystem(S-1-5-18)이다.
func me() (string, error) {
	u, err := win.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	return u.User.Sid.String(), nil
}

// IsSystem 은 서비스로 돌고 있는지다. 이때만 우리의 힘이 부탁한 사람보다 세다.
func IsSystem() bool { s, err := me(); return err != nil || s == sidSystem }

const (
	sidSystem = "S-1-5-18"
	sidAdmins = "S-1-5-32-544"
)

// ours 는 노아의 파일을 읽고 쓸 수 있어도 되는 이름인지다: 시스템, 관리자, 지금 도는 계정.
func ours(sid, me string) bool {
	return sid == sidSystem || sid == sidAdmins || sid == me ||
		sid == "S-1-3-0" || sid == "S-1-3-4" || // 만든 사람, 주인의 권리: 주인을 따로 확인한다
		strings.HasPrefix(sid, "S-1-9-") // 되살릴 때 한 번 쓰고 버린 이름(internal/proc의 울타리). 이 이름을 가진 프로그램은 이제 없다
}

// checkOwned 는 남이 끼어들 수 있으면 까닭을 말한다: 링크이거나, 주인이 남이거나, 남에게 읽기나 쓰기가 허락돼 있다.
func checkOwned(p string) error {
	st, err := os.Lstat(p)
	if err != nil {
		return err
	}
	if st.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
		return fmt.Errorf("%s 이(가) 다른 곳을 가리키는 링크입니다", p)
	}
	who, err := me()
	if err != nil {
		return err
	}
	sd, err := win.GetNamedSecurityInfo(p, win.SE_FILE_OBJECT, win.OWNER_SECURITY_INFORMATION|win.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	if o, _, err := sd.Owner(); err != nil || o == nil || !ours(o.String(), who) || strings.HasPrefix(o.String(), "S-1-3-") {
		return fmt.Errorf("%s 의 주인이 다른 사용자입니다", p)
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil { // 권한이 아예 없는 것은 모두에게 열린 것이다. FAT, exFAT 디스크도 여기에 걸린다
		return fmt.Errorf("%s 에 폴더 권한이 없습니다. 권한이 있는 디스크(NTFS)여야 합니다", p)
	}
	for i := range uint32(acl.AceCount) {
		var a *win.ACCESS_ALLOWED_ACE
		if err := win.GetAce(acl, i, &a); err != nil {
			return err
		}
		if a.Header.AceType == win.ACCESS_DENIED_ACE_TYPE {
			continue
		}
		if a.Header.AceType != win.ACCESS_ALLOWED_ACE_TYPE {
			return fmt.Errorf("%s 에 모르는 종류의 권한이 있습니다", p)
		}
		if s := (*win.SID)(unsafe.Pointer(&a.SidStart)); !ours(s.String(), who) {
			return fmt.Errorf("%s 을(를) 다른 사용자(%s)가 볼 수 있습니다", p, name(s))
		}
	}
	return nil
}

func name(s *win.SID) string {
	if a, d, _, err := s.LookupAccount(""); err == nil {
		return strings.TrimPrefix(d+`\`+a, `\`)
	}
	return s.String()
}

// CheckInstall 은 남이 우리 폴더에 끼어들 수 있는지 본다. 하나라도 있으면 켜지 않는다.
func (w Windows) CheckInstall(stateDir string) (out []platform.Problem) {
	for _, d := range []string{stateDir, w.Secrets} {
		if err := checkOwned(d); err != nil && !errors.Is(err, fs.ErrNotExist) {
			out = append(out, platform.Problem{Code: "acl", Text: err.Error()})
		}
	}
	return
}

// Private 는 폴더와 그 안의 것을 시스템과 관리자(와 more에 적은 이름)만 쓸 수 있게 한다. 윗폴더에서 물려받던 것은 끊고, 되살리는 엔진 때문에 남은
// "낮음" 표시와 한 번 쓴 이름(S-1-9-…)도 지운다. 하나하나 열어서, 연 것이 정말 이 폴더 안에 있는지 보고 고친다.
//
// 안쪽 것부터 고치고 맨 위를 마지막에 연다. 그 사람이 들어올 수 있는 폴더는 이미 다 고친 폴더뿐이라, 고치는 도중에 끼어들 자리가 없다.
func Private(dir string, more ...string) error { return rights(dir, more, nil, false) }

const users = "S-1-5-32-545"

// GuardStore 는 보관하는 폴더를 시스템과 관리자만 고칠 수 있게 한다. 읽는 것은 막지 않는다. 자료는 암호로 잠겨 있고, 이 PC가 사라졌을 때
// 다른 PC에서 종이만으로 열 수 있어야 하기 때문이다. 랜섬웨어가 보통 권한으로 돌면 사본을 지우지 못한다.
// 폴더의 주인도 관리자로 바꾼다. 만든 사람이 주인으로 남으면 권한을 언제든 도로 고칠 수 있다.
func GuardStore(dir string) error { return rights(dir, nil, []string{users}, true) }

// Guarded 는 GuardStore가 끝까지 되었는지다. 맨 위의 읽기 허락을 마지막에 적으므로 그것이 있으면 끝난 것이다.
func Guarded(dir string) (bool, error) {
	h, _, err := openSelf(dir, win.READ_CONTROL|win.FILE_READ_ATTRIBUTES, holdShare|win.FILE_SHARE_DELETE)
	if err != nil {
		return false, err
	}
	defer win.CloseHandle(h)
	sd, err := win.GetSecurityInfo(h, win.SE_FILE_OBJECT, win.OWNER_SECURITY_INFORMATION|win.DACL_SECURITY_INFORMATION)
	if err != nil {
		return false, err
	}
	who, err := me()
	if err != nil {
		return false, err
	}
	c, _, err := sd.Control()
	if err != nil {
		return false, err
	}
	o, _, err := sd.Owner()
	if err != nil || o == nil || o.String() != sidSystem && o.String() != sidAdmins && o.String() != who || c&win.SE_DACL_PROTECTED == 0 {
		return false, err
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil {
		return false, err
	}
	open := false
	for i := range uint32(acl.AceCount) {
		var a *win.ACCESS_ALLOWED_ACE
		if err := win.GetAce(acl, i, &a); err != nil {
			return false, err
		}
		s := (*win.SID)(unsafe.Pointer(&a.SidStart)).String()
		switch {
		case a.Header.AceType != win.ACCESS_ALLOWED_ACE_TYPE:
			return false, nil
		case s == sidSystem || s == sidAdmins || s == who || strings.HasPrefix(s, "S-1-15-2-"):
		case s == users && a.Mask&^(win.FILE_GENERIC_READ|win.FILE_GENERIC_EXECUTE) == 0:
			open = true
		default:
			return false, nil
		}
	}
	return open, nil
}

func rights(dir string, more, read []string, own bool) error {
	who, err := me()
	if err != nil {
		return err
	}
	base, owner := []string{sidSystem, sidAdmins}, ""
	if who == sidSystem || win.GetCurrentProcessToken().IsElevated() {
		if own {
			owner = sidAdmins
		}
	} else {
		base = append(base, who)
	}
	for _, m := range more {
		if _, err := win.StringToSid(m); err != nil {
			return err
		}
	}
	top, err := openToGuard(dir)
	if err != nil {
		return err
	}
	defer win.CloseHandle(top)
	home, err := finalOf(top)
	if err != nil {
		return err
	}
	if !strings.EqualFold(home, filepath.Clean(dir)) {
		return fmt.Errorf("%w: %s", ErrMoved, dir)
	}
	if err := setRights(top, true, true, owner, base, nil); err != nil { // 먼저 닫는다
		return err
	}
	all := append(slices.Clone(base), more...)
	var in []string
	if err := filepath.WalkDir(raw(home), func(p string, _ fs.DirEntry, err error) error {
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err == nil && p != raw(home) {
			in = append(in, p)
		}
		return nil
	}); err != nil {
		return err
	}
	for _, p := range slices.Backward(in) { // 안쪽 것부터
		if err := func() error {
			h, err := openToGuard(p)
			if err != nil {
				return err
			}
			defer win.CloseHandle(h)
			if at, err := finalOf(h); err != nil || !inside(at, home) {
				return errors.Join(fmt.Errorf("%s 이(가) 폴더 밖을 가리킵니다", p), err)
			}
			var i win.ByHandleFileInformation
			if err := win.GetFileInformationByHandle(h, &i); err != nil {
				return err
			}
			dir := i.FileAttributes&win.FILE_ATTRIBUTE_DIRECTORY != 0
			if !dir && i.NumberOfLinks > 1 { // 이름은 폴더 안에 있어도 권한은 바깥의 다른 이름과 함께 쓴다
				return fmt.Errorf("%s 은(는) 다른 자리에도 이름이 있는 파일입니다", p)
			}
			return setRights(h, dir, false, owner, all, read)
		}(); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return setRights(top, true, true, owner, all, read) // 다 고친 다음에 연다
}

// openToGuard 는 링크를 따라가지 않고 권한만 고치려고 연다.
func openToGuard(p string) (win.Handle, error) {
	n, err := win.UTF16PtrFromString(raw(p))
	if err != nil {
		return 0, err
	}
	h, err := win.CreateFile(n, win.READ_CONTROL|win.WRITE_DAC|win.WRITE_OWNER|win.FILE_READ_ATTRIBUTES, win.FILE_SHARE_READ|win.FILE_SHARE_WRITE|win.FILE_SHARE_DELETE, nil, win.OPEN_EXISTING, win.FILE_FLAG_BACKUP_SEMANTICS|win.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return 0, &fs.PathError{Op: "open", Path: p, Err: err}
	}
	return h, nil
}

// setRights 는 연 것 하나의 권한을 새로 적는다. 아래로 퍼뜨리지 않는다. Windows가 퍼뜨리게 하면 안에 있는 링크를 어떻게 다루는지 우리가 알 수 없다.
func setRights(h win.Handle, dir, top bool, owner string, who, read []string) error {
	s, flags := "D:AI", "ID"
	if top {
		s, flags = "D:PAI", ""
	}
	if owner != "" {
		s = "O:" + owner + s
	}
	if dir {
		flags = "OICI" + flags
	}
	for _, w := range who {
		s += "(A;" + flags + ";FA;;;" + w + ")"
	}
	for _, w := range read {
		s += "(A;" + flags + ";FRFX;;;" + w + ")"
	}
	s += "S:(ML;" + strings.TrimSuffix(flags, "ID") + ";NW;;;ME)"
	sd, err := win.SecurityDescriptorFromString(s)
	if err != nil {
		return err
	}
	info := win.SECURITY_INFORMATION(win.DACL_SECURITY_INFORMATION | win.LABEL_SECURITY_INFORMATION)
	if owner != "" {
		info |= win.OWNER_SECURITY_INFORMATION
	}
	if top {
		info |= win.PROTECTED_DACL_SECURITY_INFORMATION
	} else {
		info |= win.UNPROTECTED_DACL_SECURITY_INFORMATION
	}
	return win.SetKernelObjectSecurity(h, info, sd)
}

func privateSD(more ...string) (*win.SECURITY_DESCRIPTOR, error) {
	s := "O:BAD:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"
	if !win.GetCurrentProcessToken().IsElevated() {
		who, err := me()
		if err != nil {
			return nil, err
		}
		if who != sidSystem {
			s = "D:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;" + who + ")"
		}
	}
	for _, m := range more {
		s += "(A;OICI;FA;;;" + m + ")"
	}
	return win.SecurityDescriptorFromString(s)
}

// NewPrivateDir 은 처음부터 남이 볼 수 없는 폴더를 만든다. 만들고 나서 잠그면 그 사이에 남이 끼어들 수 있다. 이미 있으면 주인과 권한을 확인한다.
func NewPrivateDir(dir string, more ...string) error {
	sd, err := privateSD(more...)
	if err != nil {
		return err
	}
	p, err := win.UTF16PtrFromString(raw(dir))
	if err != nil {
		return err
	}
	sa := win.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))
	err = win.CreateDirectory(p, &sa)
	if errors.Is(err, win.ERROR_ALREADY_EXISTS) {
		return checkOwned(dir)
	}
	return err
}

// NewPrivateFile 은 처음부터 나만 읽을 수 있는 새 파일을 만든다. Windows에서 0600은 남의 읽기를 막지 않는다.
func NewPrivateFile(path string) (*os.File, error) {
	who, err := me()
	if err != nil {
		return nil, err
	}
	sd, err := win.SecurityDescriptorFromString("D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;" + who + ")")
	if err != nil {
		return nil, err
	}
	p, err := win.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	sa := win.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))
	h, err := win.CreateFile(p, win.GENERIC_WRITE, 0, &sa, win.CREATE_NEW, win.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &fs.PathError{Op: "create", Path: path, Err: err}
	}
	return os.NewFile(uintptr(h), path), nil
}
