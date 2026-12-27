//go:build windows

package windows

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	win "golang.org/x/sys/windows"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform"
)

// VSS는 Windows가 디스크의 한 순간을 읽기 전용으로 붙잡아 주는 기능이다. 다른 프로그램이 잠가 둔 파일도, 쓰고 있는 파일도 그 순간의 모습으로 읽힌다.
//
// 사본은 "남지 않는" 종류로만 만든다. COM을 부르는 일은 따로 켠 우리 자식이 한다. 거기서 탈이 나도 서비스는 죽지 않는다.
// 자식은 우리와 이어진 관이 닫히면 사본을 지우고 끝난다. 그래서 서비스가 강제로 죽어도 사본은 곧 사라진다. 자식을 우리와 한 묶음(Job)에 두면
// 함께 죽어 지울 틈이 없으므로 묶음 밖에서 켠다. 자식까지 강제로 죽으면 바로는 사라지지 않는다. 그때는 Windows가 나중에 치운다(시험에서 드러났다).

const holdName = "noah-vss-hold" // 사본을 붙들고 있는 자식으로 켜졌다는 표시

// 자식으로 켜진 것이면 여기서 끝까지 하고 돌아오지 않는다. 이 꾸러미를 쓰는 모든 프로그램에서 되도록 init에 둔다.
func init() {
	if len(os.Args) == 3 && os.Args[1] == holdName {
		os.Exit(hold(os.Args[2]))
	}
}

func hold(volume string) int {
	runtime.LockOSThread()
	dev, release, err := shadow(volume)
	if err != nil {
		fmt.Println("! " + strings.ReplaceAll(err.Error(), "\n", " "))
		return 1
	}
	fmt.Println(dev)
	_, _ = io.Copy(io.Discard, os.Stdin) // 부모가 닫거나 죽으면 끝난다
	release()
	return 0
}

var shadowDev = regexp.MustCompile(`^\\\\\?\\GLOBALROOT\\Device\\HarddiskVolumeShadowCopy[0-9]{1,9}$`)

// volumeOf 는 경로가 있는 디스크의 붙은 자리(C:\)와 고유 이름(\\?\Volume{…}\)이다. 공유 폴더에는 고유 이름이 없다.
func volumeOf(path string) (mount, guid string, err error) {
	p, err := win.UTF16PtrFromString(path)
	if err != nil {
		return "", "", err
	}
	b := make([]uint16, win.MAX_LONG_PATH)
	if err := win.GetVolumePathName(p, &b[0], uint32(len(b))); err != nil {
		return "", "", err
	}
	mount = win.UTF16ToString(b)
	g := make([]uint16, 64)
	if err := win.GetVolumeNameForVolumeMountPoint(&b[0], &g[0], uint32(len(g))); err != nil {
		return mount, "", err
	}
	return mount, win.UTF16ToString(g), nil
}

// ErrNoFreeze 는 이 디스크(공유 폴더, FAT, exFAT)나 이 권한으로는 한 순간을 붙잡을 수 없다는 것이다.
var ErrNoFreeze = errors.New("한 순간의 사본(VSS)을 만들지 못했습니다")

// Freeze 는 path가 있는 디스크의 한 순간을 붙잡고, 그 안에서 path에 해당하는 경로를 준다. 못 붙잡으면 ErrNoFreeze다. 된 척하고 원래 경로를 주지 않는다.
func (Windows) Freeze(ctx context.Context, path string) (platform.Frozen, error) {
	none := platform.Frozen{}
	if !filepath.IsAbs(path) {
		return none, errors.New("절대 경로가 아닙니다")
	}
	mount, guid, err := volumeOf(path)
	if err != nil {
		return none, fmt.Errorf("%w: 이 자리(공유 폴더 등)에서는 되지 않습니다", ErrNoFreeze)
	}
	rel, err := filepath.Rel(mount, path)
	if err != nil {
		return none, err
	}
	self, err := os.Executable()
	if err != nil {
		return none, err
	}
	x, in, out, err := holder(self, guid, win.CREATE_BREAKAWAY_FROM_JOB)
	if errors.Is(err, win.ERROR_ACCESS_DENIED) { // 우리를 켠 쪽이 묶음 밖으로 나가는 것을 막아 두었다
		x, in, out, err = holder(self, guid, 0)
	}
	if err != nil {
		return none, fmt.Errorf("%w: %v", ErrNoFreeze, err)
	}
	once := sync.OnceValue(func() error {
		_ = in.Close() // 자식이 사본을 지우고 스스로 끝난다. 죽이지 않는다: 죽이면 사본이 한동안 남는다
		return x.Wait()
	})
	stop := func() error { return once() }
	quit := context.AfterFunc(ctx, func() { _ = in.Close() })
	defer quit()
	line, _ := bufio.NewReader(io.LimitReader(out, 4096)).ReadString('\n')
	dev := strings.TrimSpace(line)
	if !shadowDev.MatchString(dev) {
		_ = stop()
		if ctx.Err() != nil {
			return none, ctx.Err()
		}
		return none, fmt.Errorf("%w: %.300s", ErrNoFreeze, strings.TrimPrefix(dev, "! "))
	}
	at := dev + `\`
	if rel != "." {
		at += rel
	}
	if _, err := os.Lstat(at); err != nil { // 붙잡은 쪽에서 정말 보이는지 본다
		_ = stop()
		return none, fmt.Errorf("%w: 붙잡은 사본에서 폴더가 보이지 않습니다", ErrNoFreeze)
	}
	return platform.Frozen{Path: at, Exact: true, Release: stop}, nil
}

func holder(self, guid string, more uint32) (*exec.Cmd, io.WriteCloser, io.Reader, error) {
	x := exec.Command(self, holdName, guid)
	root, _ := win.GetSystemWindowsDirectory()
	x.Env, x.Dir = []string{"SystemRoot=" + root, "windir=" + root}, root
	x.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: win.CREATE_NO_WINDOW | more}
	in, err := x.StdinPipe()
	if err != nil {
		return nil, nil, nil, err
	}
	out, err := x.StdoutPipe()
	if err != nil {
		return nil, nil, nil, err
	}
	return x, in, out, x.Start()
}

// 여기부터 VSS의 COM 호출이다. 순서와 자리 번호는 Windows SDK의 vsbackup.h에 있는 IVssBackupComponents의 차례다.
const (
	fnInitializeForBackup   = 5
	fnSetBackupState        = 6
	fnAbortBackup           = 15
	fnSetContext            = 35
	fnStartSnapshotSet      = 36
	fnAddToSnapshotSet      = 37
	fnDoSnapshotSet         = 38
	fnDeleteSnapshots       = 39
	fnGetSnapshotProperties = 42
	fnIsVolumeSupported     = 44

	ctxFileShareBackup = 0x10 // 남지 않는 사본. 다른 프로그램(writer)을 깨우지 않아 빠르고, 그쪽 탓으로 실패하지 않는다
	typeCopy           = 5
	objSnapshot        = 3

	asyncFinished = 0x4230A
	setInProgress = 0x80042316
)

type object struct{ table *[64]uintptr }

//go:uintptrescapes
func (o *object) call(fn int, args ...uintptr) uint32 {
	r, _, _ := syscall.SyscallN(o.table[fn], append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
	return uint32(r)
}

func (o *object) release() { o.call(2) }

func hr(what string, r uint32) error {
	if r == 0 {
		return nil
	}
	return fmt.Errorf("%s(0x%08X)", what, r)
}

// wait 는 오래 걸리는 일을 끝까지 기다리고, 그 일의 결과를 본다. 기다림이 끝난 것과 일이 된 것은 다르다.
func (o *object) wait(what string, r uint32, async *object) error {
	if err := hr(what, r); err != nil {
		return err
	}
	defer async.release()
	if r := async.call(4, 180_000); r != 0 {
		return hr(what+" 기다리기", r)
	}
	var state uint32
	if r := async.call(5, uintptr(unsafe.Pointer(&state)), 0); r != 0 {
		return hr(what+" 결과", r)
	}
	if state != asyncFinished {
		return hr(what, max(state, 1))
	}
	return nil
}

type snapProp struct {
	id, set                                      win.GUID
	count                                        int32
	device, volume, origin, service, name, shown *uint16
	provider                                     win.GUID
	attrs                                        int32
	made                                         int64
	status                                       int32
}

func shadow(volume string) (device string, release func(), err error) {
	if err := win.CoInitializeEx(0, win.COINIT_MULTITHREADED); err != nil && !errors.Is(err, syscall.Errno(1)) {
		return "", nil, err
	}
	dll := win.NewLazySystemDLL("vssapi.dll")
	create := dll.NewProc("CreateVssBackupComponentsInternal")
	if err := create.Find(); err != nil {
		create = dll.NewProc("?CreateVssBackupComponents@@YAJPEAPEAVIVssBackupComponents@@@Z")
		if err := create.Find(); err != nil {
			return "", nil, err
		}
	}
	var v *object
	if r, _, _ := create.Call(uintptr(unsafe.Pointer(&v))); uint32(r) != 0 || v == nil {
		if uint32(r) == 0x80070005 {
			return "", nil, errors.New("관리자 권한이 필요합니다")
		}
		return "", nil, hr("VSS 켜기", max(uint32(r), 1))
	}
	name, err := win.UTF16PtrFromString(volume)
	if err != nil {
		return "", nil, err
	}
	var none, set, id win.GUID
	var ok int32
	fail := func(err error) (string, func(), error) { v.call(fnAbortBackup); v.release(); return "", nil, err }
	if err := hr("준비", v.call(fnInitializeForBackup, 0)); err != nil {
		return fail(err)
	}
	if err := hr("종류 정하기", v.call(fnSetContext, ctxFileShareBackup)); err != nil {
		return fail(err)
	}
	if err := hr("상태 정하기", v.call(fnSetBackupState, 0, 0, typeCopy, 0)); err != nil {
		return fail(err)
	}
	if err := hr("디스크 확인", v.call(fnIsVolumeSupported, uintptr(unsafe.Pointer(&none)), uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&ok)))); err != nil {
		return fail(err)
	}
	if ok == 0 {
		return fail(errors.New("이 디스크의 형식(FAT, exFAT 등)에서는 되지 않습니다"))
	}
	for i := 0; ; i++ { // 다른 백업 프로그램이 만들고 있으면 잠깐 기다린다
		r := v.call(fnStartSnapshotSet, uintptr(unsafe.Pointer(&set)))
		if r == 0 {
			break
		}
		if r != setInProgress || i >= 24 {
			return fail(hr("시작", r))
		}
		time.Sleep(5 * time.Second)
	}
	if err := hr("디스크 더하기", v.call(fnAddToSnapshotSet, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&none)), uintptr(unsafe.Pointer(&id)))); err != nil {
		return fail(err)
	}
	var async *object
	r := v.call(fnDoSnapshotSet, uintptr(unsafe.Pointer(&async)))
	if err := v.wait("붙잡기", r, async); err != nil {
		return fail(err)
	}
	var p snapProp
	if err := hr("사본 찾기", v.call(fnGetSnapshotProperties, uintptr(unsafe.Pointer(&id)), uintptr(unsafe.Pointer(&p)))); err != nil {
		return fail(err)
	}
	return win.UTF16PtrToString(p.device), func() {
		var gone int32
		var kept win.GUID
		v.call(fnDeleteSnapshots, uintptr(unsafe.Pointer(&id)), objSnapshot, 1, uintptr(unsafe.Pointer(&gone)), uintptr(unsafe.Pointer(&kept)))
		v.release()
	}, nil
}
