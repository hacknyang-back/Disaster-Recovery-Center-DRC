//go:build windows

package windows

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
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

// Private 는 폴더와 그 안의 것을 시스템과 관리자(와 more에 적은 이름)만 쓸 수 있게 한다. 윗폴더에서 물려받던 것은 끊는다.
// 안에 있던 것의 권한도 새로 물려받게 한다. 링크는 따라가지 않는다.
func Private(dir string, more ...string) error {
	who, err := me()
	if err != nil {
		return err
	}
	s := "D:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"
	if who != sidSystem && !win.GetCurrentProcessToken().IsElevated() {
		s += "(A;OICI;FA;;;" + who + ")"
	}
	for _, m := range more {
		if _, err := win.StringToSid(m); err != nil {
			return err
		}
		s += "(A;OICI;FA;;;" + m + ")"
	}
	sd, err := win.SecurityDescriptorFromString(s)
	if err != nil {
		return err
	}
	acl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	if st, err := os.Lstat(dir); err != nil || !st.IsDir() {
		return fmt.Errorf("폴더가 아닙니다: %s", dir)
	}
	if err := win.SetNamedSecurityInfo(raw(dir), win.SE_FILE_OBJECT, win.DACL_SECURITY_INFORMATION|win.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		return err
	}
	label, err := win.SecurityDescriptorFromString("S:(ML;OICI;NW;;;ME)") // 되살리는 엔진 때문에 "낮음"이던 표시를 보통으로 되돌린다
	if err != nil {
		return err
	}
	sacl, _, err := label.SACL()
	if err != nil {
		return err
	}
	empty, err := win.ACLFromEntries(nil, nil)
	if err != nil {
		return err
	}
	return filepath.WalkDir(raw(dir), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
			return nil
		}
		if err := win.SetNamedSecurityInfo(p, win.SE_FILE_OBJECT, win.LABEL_SECURITY_INFORMATION, nil, nil, nil, sacl); err != nil {
			return err
		}
		if p == raw(dir) {
			return nil
		}
		return win.SetNamedSecurityInfo(p, win.SE_FILE_OBJECT, win.DACL_SECURITY_INFORMATION|win.UNPROTECTED_DACL_SECURITY_INFORMATION, nil, nil, empty, nil)
	})
}

// NewPrivateDir 은 처음부터 남이 볼 수 없는 폴더를 만든다. 만들고 나서 잠그면 그 사이에 남이 끼어들 수 있다. 이미 있으면 주인과 권한을 확인한다.
func NewPrivateDir(dir string, more ...string) error {
	s := "O:BAD:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"
	if !win.GetCurrentProcessToken().IsElevated() {
		who, err := me()
		if err != nil {
			return err
		}
		if who != sidSystem {
			s = "D:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;" + who + ")"
		}
	}
	for _, m := range more {
		s += "(A;OICI;FA;;;" + m + ")"
	}
	sd, err := win.SecurityDescriptorFromString(s)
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
