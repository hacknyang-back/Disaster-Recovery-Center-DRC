//go:build windows

package windows

import (
	"errors"
	"fmt"
	"runtime"
	"unsafe"

	win "golang.org/x/sys/windows"
)

// 날마다 도는 백업은 폴더를 더한 사람이 없을 때 시스템의 힘으로 읽는다. 그대로 두면 그 사람이 볼 수 없는 파일까지 사본에 담기고, 되살리면 볼 수 있게 된다.
// 그래서 더한 사람이 누구이고 어느 묶음에 드는지 적어 두었다가, 파일마다 "이 사람이 읽을 수 있나"를 Windows에게 묻는다.

var (
	authz        = win.NewLazySystemDLL("authz.dll")
	authzManager = authz.NewProc("AuthzInitializeResourceManager")
	authzSid     = authz.NewProc("AuthzInitializeContextFromSid")
	authzAdd     = authz.NewProc("AuthzAddSidsToContext")
	authzCheck   = authz.NewProc("AuthzAccessCheck")
	authzFree    = authz.NewProc("AuthzFreeContext")
	authzClose   = authz.NewProc("AuthzFreeResourceManager")
)

// Group 은 사람이 드는 묶음이다. Attrs에는 "거절할 때만 본다"(보통 창의 관리자 묶음)는 표시가 들어 있다.
type Group struct {
	SID   string
	Attrs uint32
}

// Person 은 폴더를 더한 사람이다.
type Person struct {
	SID    string
	Groups []Group
	Admin  bool // 관리자 권한으로 연 창에서 더했다. 시스템이 읽을 수 있는 것을 모두 담는다
}

// Person 은 이 부탁을 한 사람을 적어 둘 수 있는 모양으로 준다.
func (c *Caller) Person() (Person, error) {
	p, err := personOf(c.tok)
	runtime.KeepAlive(c)
	p.Admin = c.Admin
	return p, err
}

func personOf(tok win.Token) (Person, error) {
	u, err := tok.GetTokenUser()
	if err != nil {
		return Person{}, err
	}
	g, err := tok.GetTokenGroups()
	if err != nil {
		return Person{}, err
	}
	p := Person{SID: u.User.Sid.String()}
	for _, x := range g.AllGroups() {
		if x.Attributes&win.SE_GROUP_INTEGRITY == 0 {
			p.Groups = append(p.Groups, Group{x.Sid.String(), x.Attributes & (win.SE_GROUP_ENABLED | win.SE_GROUP_USE_FOR_DENY_ONLY)})
		}
	}
	return p, nil
}

// Reader 는 그 사람이 파일을 읽을 수 있는지 답한다.
type Reader struct {
	rm, ctx uintptr
	known   map[string]bool // 권한의 글 → 답. 한 폴더의 파일은 거의 모두 권한이 같다
}

func NewReader(p Person) (*Reader, error) {
	who, err := win.StringToSid(p.SID)
	if err != nil {
		return nil, fmt.Errorf("폴더를 더한 사람을 알 수 없습니다: %w", err)
	}
	all := make([]win.SIDAndAttributes, 0, len(p.Groups))
	for _, g := range p.Groups {
		s, err := win.StringToSid(g.SID)
		if err != nil {
			return nil, err
		}
		all = append(all, win.SIDAndAttributes{Sid: s, Attributes: g.Attrs})
	}
	r := &Reader{known: map[string]bool{}}
	const noAudit, skipGroups = 1, 2
	if ok, _, e := authzManager.Call(noAudit, 0, 0, 0, 0, uintptr(unsafe.Pointer(&r.rm))); ok == 0 {
		return nil, e
	}
	var bare uintptr
	if ok, _, e := authzSid.Call(skipGroups, uintptr(unsafe.Pointer(who)), r.rm, 0, 0, 0, uintptr(unsafe.Pointer(&bare))); ok == 0 {
		r.Close()
		return nil, e
	}
	defer authzFree.Call(bare)
	var first unsafe.Pointer
	if len(all) > 0 {
		first = unsafe.Pointer(&all[0])
	}
	ok, _, e := authzAdd.Call(bare, uintptr(first), uintptr(len(all)), 0, 0, uintptr(unsafe.Pointer(&r.ctx)))
	runtime.KeepAlive(who)
	runtime.KeepAlive(all)
	if ok == 0 {
		r.Close()
		return nil, e
	}
	return r, nil
}

func (r *Reader) Close() {
	if r.ctx != 0 {
		_, _, _ = authzFree.Call(r.ctx)
	}
	if r.rm != 0 {
		_, _, _ = authzClose.Call(r.rm)
	}
	r.ctx, r.rm = 0, 0
}

// Can 은 그 사람이 이 파일을 읽거나 이 폴더를 열어 볼 수 있는지다. 링크는 링크 자신을 본다. 알 수 없으면 읽을 수 없는 것으로 친다.
func (r *Reader) Can(p string) (bool, error) {
	h, _, err := openSelf(p, win.READ_CONTROL|win.FILE_READ_ATTRIBUTES, holdShare|win.FILE_SHARE_DELETE)
	if err != nil {
		return false, err
	}
	defer win.CloseHandle(h)
	sd, err := win.GetSecurityInfo(h, win.SE_FILE_OBJECT, win.OWNER_SECURITY_INFORMATION|win.GROUP_SECURITY_INFORMATION|win.DACL_SECURITY_INFORMATION)
	if err != nil {
		return false, err
	}
	key := string(unsafe.Slice((*byte)(unsafe.Pointer(sd)), sd.Length()))
	if ok, had := r.known[key]; had {
		return ok, nil
	}
	ask := struct {
		access    uint32
		self      uintptr
		types     uintptr
		typeCount uint32
		more      uintptr
	}{access: win.FILE_READ_DATA} // 폴더에서는 같은 값이 "안을 열어 보기"다
	var got, fail uint32
	reply := struct {
		n                  uint32
		granted, sacl, bad unsafe.Pointer
	}{1, unsafe.Pointer(&got), nil, unsafe.Pointer(&fail)}
	k, _, e := authzCheck.Call(0, r.ctx, uintptr(unsafe.Pointer(&ask)), 0, uintptr(unsafe.Pointer(sd)), 0, 0, uintptr(unsafe.Pointer(&reply)), 0)
	runtime.KeepAlive(sd)
	if k == 0 {
		return false, errors.Join(errors.New("권한을 확인하지 못했습니다"), e)
	}
	ok := fail == 0 && got&win.FILE_READ_DATA != 0
	if len(r.known) < 100_000 {
		r.known[key] = ok
	}
	return ok, nil
}
