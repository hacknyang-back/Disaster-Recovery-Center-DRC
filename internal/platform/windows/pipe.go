//go:build windows

package windows

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unsafe"

	win "golang.org/x/sys/windows"
)

// 화면을 여는 프로그램과 서비스의 통로다. 쓸 수 있는 것은 시스템, 관리자, 지금 도는 계정, 그리고 설치할 때 정한 주인뿐이다.
// 다른 컴퓨터에서는 오지 못한다.

// OwnerFile 은 노아를 설치한 사람의 이름(SID)이 적힌 파일이다. 상태 폴더 안에 있어 관리자만 바꿀 수 있다.
const OwnerFile = "owner.sid"

// Owner 는 설치할 때 정한 주인이다. 없으면 빈 글이다.
func Owner(stateDir string) string {
	b, err := os.ReadFile(filepath.Join(stateDir, OwnerFile))
	if err != nil || len(b) > 200 {
		return ""
	}
	s, err := win.StringToSid(strings.TrimSpace(string(b)))
	if err != nil {
		return ""
	}
	return s.String()
}

// pipeName 은 상태 폴더마다 다르고, 길이가 언제나 같다. 폴더 이름이 길거나 한글이어도 넘치지 않는다.
func pipeName(stateDir string) string {
	h := sha256.Sum256([]byte(strings.ToLower(filepath.Clean(stateDir))))
	return `\\.\pipe\noah-` + hex.EncodeToString(h[:16])
}

type pipeAddr string

func (pipeAddr) Network() string  { return "pipe" }
func (a pipeAddr) String() string { return string(a) }

type pipeConn struct {
	*os.File
	at pipeAddr
}

func (c pipeConn) LocalAddr() net.Addr  { return c.at }
func (c pipeConn) RemoteAddr() net.Addr { return c.at }
func (c pipeConn) Read(b []byte) (int, error) {
	n, err := c.File.Read(b)
	if errors.Is(err, win.ERROR_BROKEN_PIPE) || errors.Is(err, win.ERROR_PIPE_NOT_CONNECTED) {
		err = io.EOF
	}
	return n, err
}

type pipeListener struct {
	name string
	sa   *win.SecurityAttributes
	lock *os.File
	stop win.Handle
	mu   sync.Mutex
	next win.Handle // 다음 손님을 기다릴 끝. 하나는 언제나 열려 있어 남이 이 이름을 가로채지 못한다
	shut bool
}

func (l *pipeListener) create(first bool) (win.Handle, error) {
	n, err := win.UTF16PtrFromString(l.name)
	if err != nil {
		return 0, err
	}
	flags := uint32(win.PIPE_ACCESS_DUPLEX | win.FILE_FLAG_OVERLAPPED)
	if first {
		flags |= win.FILE_FLAG_FIRST_PIPE_INSTANCE
	}
	return win.CreateNamedPipe(n, flags, win.PIPE_TYPE_BYTE|win.PIPE_REJECT_REMOTE_CLIENTS, win.PIPE_UNLIMITED_INSTANCES, 64<<10, 64<<10, 0, l.sa)
}

// ListenLocal 은 이 상태 폴더를 쓰는 것이 우리 하나뿐임을 확인하고 통로를 연다. 프로그램이 죽으면 잠금은 저절로 풀린다.
func (Windows) ListenLocal(stateDir string) (net.Listener, error) {
	p, err := win.UTF16PtrFromString(raw(filepath.Join(stateDir, "lock")))
	if err != nil {
		return nil, err
	}
	h, err := win.CreateFile(p, win.GENERIC_READ|win.GENERIC_WRITE, win.FILE_SHARE_READ, nil, win.OPEN_ALWAYS, win.FILE_ATTRIBUTE_NORMAL, 0)
	if errors.Is(err, win.ERROR_SHARING_VIOLATION) {
		return nil, errors.New("노아가 이미 켜져 있습니다")
	}
	if err != nil {
		return nil, err
	}
	l := &pipeListener{name: pipeName(stateDir), lock: os.NewFile(uintptr(h), "lock")}
	who, err := me()
	if err != nil {
		return nil, errors.Join(err, l.lock.Close())
	}
	const use = "0x0012019B" // 읽기, 쓰기, 이어 쓰기 없이(0x4는 새 끝을 만드는 권리다). 손님이 같은 이름의 끝을 만들어 가로채지 못한다
	s := "D:P(D;;GA;;;NU)(A;;GA;;;SY)(A;;" + use + ";;;BA)"
	if who != sidSystem {
		s += "(A;;GA;;;" + who + ")"
	}
	if o := Owner(stateDir); o != "" && o != who {
		s += "(A;;" + use + ";;;" + o + ")"
	}
	sd, err := win.SecurityDescriptorFromString(s)
	if err != nil {
		return nil, errors.Join(err, l.lock.Close())
	}
	l.sa = &win.SecurityAttributes{SecurityDescriptor: sd}
	l.sa.Length = uint32(unsafe.Sizeof(*l.sa))
	if l.stop, err = win.CreateEvent(nil, 1, 0, nil); err != nil {
		return nil, errors.Join(err, l.lock.Close())
	}
	if l.next, err = l.create(true); err != nil {
		_ = win.CloseHandle(l.stop)
		_ = l.lock.Close()
		return nil, fmt.Errorf("노아의 통로를 열지 못했습니다. 다른 프로그램이 같은 이름을 쓰고 있습니다: %w", err)
	}
	return l, nil
}

func (l *pipeListener) Accept() (net.Conn, error) {
	for {
		l.mu.Lock()
		h, shut := l.next, l.shut
		l.mu.Unlock()
		if shut {
			return nil, net.ErrClosed
		}
		ev, err := win.CreateEvent(nil, 1, 0, nil)
		if err != nil {
			return nil, err
		}
		o := win.Overlapped{HEvent: ev}
		err = win.ConnectNamedPipe(h, &o)
		if errors.Is(err, win.ERROR_IO_PENDING) {
			var r uint32
			r, err = win.WaitForMultipleObjects([]win.Handle{ev, l.stop}, false, win.INFINITE)
			if err == nil && r != win.WAIT_OBJECT_0 {
				_ = win.CancelIoEx(h, &o)
				var n uint32
				_ = win.GetOverlappedResult(h, &o, &n, true)
				_ = win.CloseHandle(ev)
				return nil, net.ErrClosed
			}
			if err == nil {
				var n uint32
				err = win.GetOverlappedResult(h, &o, &n, false)
			}
		}
		_ = win.CloseHandle(ev)
		ok := err == nil || errors.Is(err, win.ERROR_PIPE_CONNECTED)
		l.mu.Lock()
		next, cerr := l.create(false) // 지금 끝을 내주기 전에 다음 끝을 만든다
		if cerr != nil || l.shut {
			if cerr == nil {
				_ = win.CloseHandle(next)
			}
			l.mu.Unlock()
			if cerr == nil {
				return nil, net.ErrClosed
			}
			_ = win.DisconnectNamedPipe(h)
			time.Sleep(100 * time.Millisecond)
			continue
		}
		l.next = next
		l.mu.Unlock()
		if !ok {
			_ = win.CloseHandle(h)
			continue
		}
		return pipeConn{os.NewFile(uintptr(h), l.name), pipeAddr(l.name)}, nil
	}
}

func (l *pipeListener) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.shut {
		return nil
	}
	l.shut = true
	_ = win.SetEvent(l.stop)
	time.Sleep(20 * time.Millisecond) // 기다리던 Accept가 먼저 손을 뗀다
	_ = win.CloseHandle(l.next)
	return l.lock.Close()
}

func (l *pipeListener) Addr() net.Addr { return pipeAddr(l.name) }

// DialLocal 은 통로에 들어간다. 반대쪽이 정말 노아(시스템, 관리자, 나)인지 통로의 주인으로 확인한다. 남이 같은 이름의 통로를 먼저 만들어 두었을 수 있다.
func (Windows) DialLocal(ctx context.Context, stateDir string) (net.Conn, error) {
	name := pipeName(stateDir)
	n, err := win.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	for {
		h, err := win.CreateFile(n, win.FILE_GENERIC_READ|win.FILE_WRITE_DATA, 0, nil, win.OPEN_EXISTING, win.FILE_FLAG_OVERLAPPED|win.SECURITY_SQOS_PRESENT|win.SECURITY_IDENTIFICATION, 0)
		switch {
		case errors.Is(err, win.ERROR_PIPE_BUSY):
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(30 * time.Millisecond):
			}
			continue
		case err != nil:
			return nil, err
		}
		who, err := me()
		if err == nil {
			var sd *win.SECURITY_DESCRIPTOR
			if sd, err = win.GetSecurityInfo(h, win.SE_KERNEL_OBJECT, win.OWNER_SECURITY_INFORMATION); err == nil {
				if o, _, e := sd.Owner(); e != nil || o == nil || o.String() != sidSystem && o.String() != sidAdmins && o.String() != who {
					err = errors.New("이 통로는 노아의 것이 아닙니다. 다른 프로그램이 노아인 척하고 있을 수 있습니다")
				}
			}
		}
		if err != nil {
			_ = win.CloseHandle(h)
			return nil, err
		}
		return pipeConn{os.NewFile(uintptr(h), name), pipeAddr(name)}, nil
	}
}
