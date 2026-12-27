//go:build windows

package windows

import (
	"errors"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"

	win "golang.org/x/sys/windows"
)

func setDACL(t *testing.T, p, sddl string) {
	t.Helper()
	sd, err := win.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatal(err)
	}
	n, _ := win.UTF16PtrFromString(raw(p))
	h, err := win.CreateFile(n, win.WRITE_DAC, holdShare|win.FILE_SHARE_DELETE, nil, win.OPEN_EXISTING, win.FILE_FLAG_BACKUP_SEMANTICS|win.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer win.CloseHandle(h)
	if err := win.SetKernelObjectSecurity(h, win.DACL_SECURITY_INFORMATION|win.PROTECTED_DACL_SECURITY_INFORMATION, sd); err != nil {
		t.Fatal(err)
	}
}

// become 은 이미 있는 빈 폴더를 그 자리에서 정션으로 바꾼다. 이름을 바꾸는 것이 아니라서, 폴더를 쥐고 있어도 될 수 있다.
func become(dir, to string) error {
	n, err := win.UTF16PtrFromString(raw(dir))
	if err != nil {
		return err
	}
	h, err := win.CreateFile(n, win.FILE_WRITE_ATTRIBUTES, holdShare|win.FILE_SHARE_DELETE, nil, win.OPEN_EXISTING, win.FILE_FLAG_BACKUP_SEMANTICS|win.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return err
	}
	defer win.CloseHandle(h)
	at, _ := win.UTF16FromString(`\??\` + to)
	k := (len(at) - 1) * 2
	b := make([]byte, 16+k+2+2)
	*(*uint32)(unsafe.Pointer(&b[0])) = win.IO_REPARSE_TAG_MOUNT_POINT
	*(*uint16)(unsafe.Pointer(&b[4])) = uint16(8 + k + 4)
	*(*uint16)(unsafe.Pointer(&b[10])) = uint16(k)
	*(*uint16)(unsafe.Pointer(&b[12])) = uint16(k + 2)
	for i, c := range at[:len(at)-1] {
		*(*uint16)(unsafe.Pointer(&b[16+i*2])) = c
	}
	var got uint32
	return win.DeviceIoControl(h, win.FSCTL_SET_REPARSE_POINT, &b[0], uint32(len(b)), nil, 0, &got, nil)
}

// 확인한 다음에 폴더를 바꿔친다. 어느 때에 바꿔쳐도 남의 자리에는 아무것도 생기지 않는다.
func TestSwapAfterCheck(t *testing.T) {
	victim := filepath.Join(t.TempDir(), "남의 자리")
	must(t, os.Mkdir(victim, 0o700))
	clean := func(when string) {
		t.Helper()
		if l, err := os.ReadDir(victim); err != nil || len(l) != 0 {
			t.Fatalf("%s: 남의 자리에 생겼다: %v %v", when, l, err)
		}
	}
	fresh := func() string {
		d := filepath.Join(t.TempDir(), "고른 폴더")
		must(t, os.Mkdir(d, 0o700))
		return d
	}

	d := fresh() // 쥐기 전에
	must(t, become(d, victim))
	if g, err := Hold(d); !errors.Is(err, ErrMoved) {
		t.Fatalf("정션을 폴더로 쥐었다: %v %v", g, err)
	}
	if err := GuardStore(d); err == nil {
		if at := Final(d); !strings.EqualFold(at, victim) {
			t.Fatal(at)
		}
	}
	clean("쥐기 전")

	d = fresh() // 쥔 다음, 안에 만들기 전에
	g, err := Hold(d)
	must(t, err)
	defer g.Close()
	if os.Rename(d, d+"2") == nil || os.Remove(d) == nil || os.Rename(filepath.Dir(d), filepath.Dir(d)+"2") == nil {
		t.Fatal("쥐고 있는데 이름을 바꾸거나 지웠다")
	}
	swapped := become(d, victim)
	t.Logf("쥔 빈 폴더를 정션으로: %v", swapped)
	in, err := g.NewPrivate("안")
	if swapped == nil && err == nil && !strings.EqualFold(in.Path, filepath.Join(d, "안")) {
		t.Fatalf("다른 자리를 받아들였다: %s", in.Path)
	}
	if err == nil {
		defer in.Close()
	}
	clean("쥔 다음")

	d = fresh() // 안에 만든 다음에
	g2, err := Hold(d)
	must(t, err)
	defer g2.Close()
	in2, err := g2.NewPrivate("안")
	must(t, err)
	defer in2.Close()
	if err := become(d, victim); err == nil {
		t.Fatal("안에 폴더가 있는데 정션이 됐다")
	}
	if os.Rename(in2.Path, in2.Path+"2") == nil || os.Remove(in2.Path) == nil {
		t.Fatal("쥐고 있는 새 폴더를 바꿔쳤다")
	}
	if err := checkOwned(in2.Path); err != nil {
		t.Fatalf("새 폴더를 남이 쓸 수 있다: %v", err)
	}
	if _, err := g2.NewPrivate("안"); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("있는 폴더를 다시 썼다: %v", err)
	}
	must(t, g2.Same(d))
	if g2.Same(victim) == nil {
		t.Fatal("다른 폴더를 같다고 했다")
	}
	clean("안에 만든 다음")
}

// Can의 답은 Windows가 정말 열어 주는지와 언제나 같아야 한다. 권한을 아무렇게나 300번 만들어 견준다.
func TestReaderAgreesWithWindows(t *testing.T) {
	p, err := personOf(win.GetCurrentProcessToken())
	must(t, err)
	r, err := NewReader(p)
	must(t, err)
	defer r.Close()
	who := []string{p.SID, "WD", "BU", "AU", "BA", "SY", "S-1-5-21-1-2-3-1234", "IU"}
	what := []string{"FA", "FR", "FW", "0x1", "0x20", "GR"}
	rng := rand.New(rand.NewPCG(7, 7))
	yes, no := 0, 0
	for n := range 300 {
		s := "D:P(A;;0x160080;;;" + p.SID + ")" // 시험하는 우리가 권한을 읽고 되돌릴 수는 있어야 한다. 읽기(0x1)는 들어 있지 않다
		for range rng.IntN(5) {
			s += "(" + []string{"A", "A", "D"}[rng.IntN(3)] + ";;" + what[rng.IntN(len(what))] + ";;;" + who[rng.IntN(len(who))] + ")"
		}
		f := filepath.Join(t.TempDir(), "x")
		if n%4 == 0 {
			must(t, os.Mkdir(f, 0o700))
		} else {
			must(t, os.WriteFile(f, []byte("x"), 0o600))
		}
		setDACL(t, f, s)
		w, _ := win.UTF16PtrFromString(raw(f))
		h, err := win.CreateFile(w, win.FILE_READ_DATA, holdShare, nil, win.OPEN_EXISTING, win.FILE_FLAG_BACKUP_SEMANTICS, 0)
		if err == nil {
			_ = win.CloseHandle(h)
		}
		can, cerr := r.Can(f)
		setDACL(t, f, "D:P(A;;FA;;;"+p.SID+")")
		if cerr != nil || can != (err == nil) {
			t.Fatalf("%s: 답 %v(%v), 정말은 %v", s, can, cerr, err)
		}
		if can {
			yes++
		} else {
			no++
		}
	}
	if yes < 30 || no < 30 {
		t.Fatalf("한쪽으로 쏠린 시험이다: 읽힘 %d, 막힘 %d", yes, no)
	}
}

func TestGuardStoreTakesOwnership(t *testing.T) {
	d := filepath.Join(t.TempDir(), "미리 만든 폴더")
	must(t, os.MkdirAll(filepath.Join(d, "p", "q"), 0o700))
	must(t, os.WriteFile(filepath.Join(d, "p", "q", "묶음"), []byte("x"), 0o600))
	if ok, err := Guarded(d); ok || err != nil {
		t.Fatalf("아직 아닌데 됐다고 했다: %v", err)
	}
	must(t, GuardStore(d))
	if ok, err := Guarded(d); !ok || err != nil {
		t.Fatalf("됐는데 아니라고 했다: %v", err)
	}
	if win.GetCurrentProcessToken().IsElevated() { // 관리자일 때만 주인을 바꿀 수 있다
		for _, p := range []string{d, filepath.Join(d, "p"), filepath.Join(d, "p", "q", "묶음")} {
			sd, err := win.GetNamedSecurityInfo(p, win.SE_FILE_OBJECT, win.OWNER_SECURITY_INFORMATION)
			must(t, err)
			if o, _, err := sd.Owner(); err != nil || o.String() != sidAdmins {
				t.Fatalf("%s 의 주인이 %v 로 남았다", p, o)
			}
		}
	}
	setDACL(t, d, "D:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;WD)(A;OICI;FRFX;;;BU)")
	if ok, _ := Guarded(d); ok {
		t.Fatal("모두가 쓸 수 있는데 됐다고 했다")
	}
}

func TestPrivateStopsAtHardLinks(t *testing.T) {
	out := filepath.Join(t.TempDir(), "바깥 파일")
	must(t, os.WriteFile(out, []byte("x"), 0o600))
	d := filepath.Join(t.TempDir(), "되살린 폴더")
	must(t, os.Mkdir(d, 0o700))
	must(t, os.Link(out, filepath.Join(d, "안")))
	before, err := win.GetNamedSecurityInfo(out, win.SE_FILE_OBJECT, win.DACL_SECURITY_INFORMATION)
	must(t, err)
	if err := Private(d, "S-1-5-32-546"); err == nil {
		t.Fatal("바깥 파일의 권한까지 넘겼다")
	}
	after, err := win.GetNamedSecurityInfo(out, win.SE_FILE_OBJECT, win.DACL_SECURITY_INFORMATION)
	must(t, err)
	if before.String() != after.String() {
		t.Fatalf("바깥 파일의 권한이 바뀌었다: %s → %s", before, after)
	}
}

func TestPrivateFileIsMine(t *testing.T) {
	p := filepath.Join(t.TempDir(), "종이.html")
	f, err := NewPrivateFile(p)
	must(t, err)
	must(t, f.Close())
	must(t, checkOwned(p))
	if _, err := NewPrivateFile(p); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("있는 파일을 덮었다: %v", err)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestDiskBytes(t *testing.T) {
	d := t.TempDir()
	free, err := Windows{}.FreeBytes(d)
	total, err2 := Windows{}.DiskBytes(d)
	if err != nil || err2 != nil || free <= 0 || total <= free {
		t.Errorf("남은 자리 %d, 전체 %d: %v %v", free, total, err, err2)
	}
	if n, err := (Windows{}).DiskBytes(d + `\없음`); err == nil {
		t.Errorf("없는 폴더의 디스크 크기를 %d라고 했다", n)
	}
}

// 공유 폴더에는 이 PC의 권한을 적지 않는다. 물어볼 수 없다고 실패하면 공유 폴더에는 아무것도 백업되지 않는다.
func TestShareHasNoRightsHere(t *testing.T) {
	const p = `\\noah.invalid\nas\노아`
	if ok, err := HasRights(p); ok || err != nil {
		t.Errorf("공유 폴더에 권한을 적을 수 있다고 했거나 실패했다: %v %v", ok, err)
	}
	if err := LeaveRoom(p); err != nil {
		t.Errorf("거둘 것이 없는데 실패했다: %v", err)
	}
	if _, err := ShareWritable(t.TempDir()); err == nil {
		t.Error("이 PC의 폴더를 맡긴 계정의 것으로 봤다")
	}
}
