//go:build windows

package windows

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	win "golang.org/x/sys/windows"
)

// 서비스는 이 PC의 모든 것을 읽고 쓸 수 있다. 화면을 연 사람이 고른 폴더를 그 힘으로 열면, 그 사람이 볼 수 없는 것을 노아를 시켜 볼 수 있게 된다.
// 그래서 사람이 고른 자리는 언제나 그 사람의 권한으로 먼저 열어 본다.

var impersonate = win.NewLazySystemDLL("advapi32.dll").NewProc("ImpersonateNamedPipeClient")

// Caller 는 통로 너머에서 부탁한 사람이다.
type Caller struct {
	tok win.Token
	SID string
	// Admin 은 관리자 권한으로 켠 창에서 온 부탁인지다. 관리자 계정이어도 보통 창에서 왔으면 거짓이다.
	Admin bool
}

// CallerOf 는 통로에서 부탁을 하나 읽은 뒤에 부른다. 그 전에는 Windows가 누구인지 알려 주지 않는다.
func CallerOf(c net.Conn) (*Caller, error) {
	p, ok := c.(pipeConn)
	if !ok {
		return nil, errors.New("노아의 통로로 온 부탁이 아닙니다")
	}
	rc, err := p.File.SyscallConn()
	if err != nil {
		return nil, err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var tok win.Token
	if cerr := rc.Control(func(fd uintptr) {
		if r, _, e := impersonate.Call(fd); r == 0 {
			err = e
			return
		}
		err = win.OpenThreadToken(win.CurrentThread(), win.TOKEN_QUERY|win.TOKEN_IMPERSONATE|win.TOKEN_DUPLICATE, true, &tok)
		mustRevert()
	}); cerr != nil {
		return nil, cerr
	}
	if err != nil {
		return nil, fmt.Errorf("누가 부탁했는지 알 수 없습니다: %w", err)
	}
	return newCaller(tok)
}

func newCaller(tok win.Token) (*Caller, error) {
	u, err := tok.GetTokenUser()
	if err != nil {
		_ = tok.Close()
		return nil, err
	}
	admins, err := win.StringToSid(sidAdmins)
	if err != nil {
		_ = tok.Close()
		return nil, err
	}
	in, err := tok.IsMember(admins) // 보통 창에서는 관리자 묶음이 꺼져 있어 거짓이다
	c := &Caller{tok: tok, SID: u.User.Sid.String(), Admin: err == nil && in}
	runtime.AddCleanup(c, func(t win.Token) { _ = t.Close() }, tok)
	return c, nil
}

// mustRevert 는 우리 권한으로 돌아온다. 돌아오지 못한 스레드로 일을 이어 가면 누구의 권한인지 알 수 없으므로 멈춘다.
func mustRevert() {
	if err := win.RevertToSelf(); err != nil {
		panic(err)
	}
}

// Do 는 f를 부탁한 사람의 권한으로 한다. f 안에서 새로 시작한 일(goroutine)에는 이 권한이 가지 않는다.
func (c *Caller) Do(f func() error) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := win.SetThreadToken(nil, c.tok); err != nil {
		return fmt.Errorf("부탁한 사람의 권한으로 바꾸지 못했습니다: %w", err)
	}
	defer runtime.KeepAlive(c)
	defer mustRevert()
	return f()
}

// Home 은 부탁한 사람의 폴더다.
func (c *Caller) Home() string {
	d, _ := c.tok.GetUserProfileDirectory()
	runtime.KeepAlive(c)
	return d
}

// ErrSystem 은 Windows의 폴더라는 말이다. 보통 창에서 지키게 하거나 거기에 쓰게 하면, 볼 수 없는 것(암호 파일)이 사본으로 나온다.
var ErrSystem = errors.New("Windows나 프로그램의 폴더가 들어 있는 자리입니다. 자료가 있는 폴더를 고르세요. 꼭 필요하면 관리자 권한으로 연 창에서 drc 명령을 쓰세요. 그 폴더의 내용은 노아의 주인이 모두 볼 수 있게 됩니다")

func (c *Caller) system(p string) error {
	if c.Admin {
		return nil
	}
	for _, id := range []*win.KNOWNFOLDERID{win.FOLDERID_Windows, win.FOLDERID_ProgramFiles, win.FOLDERID_ProgramFilesX86, win.FOLDERID_ProgramData} {
		if d, err := win.KnownFolderPath(id, win.KF_FLAG_DONT_VERIFY); err == nil && (within(p, d) || within(d, p)) {
			return ErrSystem
		}
	}
	top, _, _ := strings.Cut(strings.TrimPrefix(p[len(filepath.VolumeName(p)):], `\`), `\`)
	for _, n := range []string{"Windows.old", "$Recycle.Bin", "Recovery", "System Volume Information", "$WinREAgent"} { // 옛 Windows의 암호 파일, 남의 휴지통
		if strings.EqualFold(top, n) {
			return ErrSystem
		}
	}
	if d, err := win.KnownFolderPath(win.FOLDERID_UserProfiles, win.KF_FLAG_DONT_VERIFY); err == nil && within(d, p) {
		return ErrSystem
	}
	return nil
}

// within 은 큰 글자와 작은 글자를 가리지 않고 p가 dir 안인지 본다.
func within(p, dir string) bool {
	return inside(strings.ToLower(filepath.Clean(p)), strings.ToLower(filepath.Clean(dir)))
}

// Readable 은 부탁한 사람이 이 폴더를 열어 볼 수 있는지 보고, 큰 글자와 작은 글자까지 디스크에 적힌 진짜 경로를 준다.
func (c *Caller) Readable(p string) (string, error) { return readable(p, c.Do, c.system) }

// ShareReadable 은 맡긴 계정이 공유 폴더의 이 자리를 열어 볼 수 있는지 본다. ShareWritable과 같은 까닭으로 부탁한 사람의 로그인으로는 묻지 않는다.
func ShareReadable(p string) (string, error) {
	if ShareOf(p) == "" {
		return "", errors.New("공유 폴더가 아닙니다")
	}
	at, err := readable(p, func(f func() error) error { return f() }, func(at string) error {
		if ShareOf(at) == "" {
			return errors.New("공유 폴더가 아닙니다")
		}
		return nil
	})
	if share := ShareOf(at); err == nil && strings.EqualFold(strings.TrimRight(at, `\`), share) {
		at = share + `\` // 맨 위는 두 가지로 적힌다. 링크를 푸는 쪽(filepath.EvalSymlinks)이 쓰는 모양으로 하나로 맞춘다
	}
	return at, err
}

func readable(p string, do func(func() error) error, allowed func(string) error) (at string, err error) {
	if err := full(p); err != nil {
		return "", err
	}
	err = do(func() error {
		f, err := os.Open(p)
		if err != nil {
			return refused(p, err)
		}
		defer f.Close()
		if st, err := f.Stat(); err != nil || !st.IsDir() {
			return fmt.Errorf("폴더가 아닙니다: %s", p)
		}
		if at, err = finalPath(p); err != nil {
			return refused(p, err)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if err := straight(p, at); err != nil {
		return "", err
	}
	return at, allowed(at)
}

// Grip 은 부탁한 사람이 새 폴더를 만들 수 있는 윗폴더를 붙잡고 있는 것이다. 놓을 때까지 이 폴더와 그 윗폴더들은 이름을 바꾸거나 다른 것으로 바꿔칠 수 없다.
type Grip struct {
	Path string
	h    win.Handle
}

func (g *Grip) Close() error { return win.CloseHandle(g.h) }

// Writable 은 부탁한 사람이 이 폴더 안에 새 폴더를 만들 수 있는지 보고 붙잡는다.
func (c *Caller) Writable(p string) (*Grip, error) { return writable(p, c.Do, c.system) }

// ShareWritable 은 맡긴 계정이 공유 폴더의 이 자리에 새 폴더를 만들 수 있는지 보고 붙잡는다.
// 부탁한 사람의 로그인에는 그 계정이 없으므로 그 사람의 권한으로 물으면 늘 안 된다고 나온다. 여기서는 맡긴 계정이 할 수 있는 것이 전부다.
func ShareWritable(p string) (*Grip, error) {
	if ShareOf(p) == "" {
		return nil, errors.New("공유 폴더가 아닙니다")
	}
	return writable(p, func(f func() error) error { return f() }, func(at string) error {
		if ShareOf(at) == "" {
			return errors.New("공유 폴더가 아닙니다")
		}
		return nil
	})
}

func writable(p string, do func(func() error) error, allowed func(string) error) (*Grip, error) {
	if err := full(p); err != nil {
		return nil, err
	}
	n, err := win.UTF16PtrFromString(raw(filepath.Clean(p)))
	if err != nil {
		return nil, err
	}
	g := &Grip{}
	if err := do(func() error {
		const add = win.FILE_APPEND_DATA | win.FILE_LIST_DIRECTORY | win.FILE_READ_ATTRIBUTES // 폴더에서 0x4는 "안에 폴더 만들기"다
		if g.h, err = win.CreateFile(n, add, win.FILE_SHARE_READ|win.FILE_SHARE_WRITE, nil, win.OPEN_EXISTING, win.FILE_FLAG_BACKUP_SEMANTICS, 0); err != nil {
			return refused(p, err)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if g.Path, err = finalOf(g.h); err == nil {
		if err = straight(p, g.Path); err == nil {
			err = allowed(g.Path)
		}
	}
	if err != nil {
		_ = g.Close()
		return nil, err
	}
	return g, nil
}

func full(p string) error {
	if v := filepath.VolumeName(p); !filepath.IsAbs(p) || strings.HasPrefix(p, `\\?\`) || strings.HasPrefix(p, `\\.\`) || strings.HasPrefix(p, `//`) && !strings.HasPrefix(v, `\\`) && !strings.HasPrefix(v, `//`) {
		return errors.New(`전체 경로를 적어 주세요. 예: C:\회사\문서`)
	}
	return nil
}

// straight 는 고른 경로와 진짜 경로가 같은지다. 링크, 정션, 연결한 드라이브(Z:)는 나중에 다른 곳을 가리킬 수 있고, 서비스에는 그 드라이브가 보이지 않는다.
func straight(p, at string) error {
	if strings.EqualFold(strings.TrimRight(filepath.Clean(p), `\`), strings.TrimRight(at, `\`)) { // 공유 폴더의 맨 위는 끝에 \가 붙기도 하고 안 붙기도 한다
		return nil
	}
	return fmt.Errorf("이 경로는 다른 곳을 가리킵니다(링크이거나 연결한 드라이브이거나 줄인 이름). 진짜 경로를 골라 주세요: %s", at)
}

func refused(p string, err error) error {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("폴더를 찾을 수 없습니다: %s", p)
	case errors.Is(err, fs.ErrPermission):
		return fmt.Errorf("이 폴더를 쓸 권한이 없습니다: %s", p)
	}
	return fmt.Errorf("이 폴더를 열 수 없습니다: %s\n%w", p, err)
}

// Drives 는 이 PC의 드라이브 글자다. 디스크를 읽지 않고 이름만 묻는다.
func Drives() (out []string) {
	m, err := win.GetLogicalDrives()
	for i := range 26 {
		if err == nil && m&(1<<i) != 0 {
			out = append(out, string(rune('A'+i))+":")
		}
	}
	return
}
