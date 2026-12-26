// Package platform 은 운영체제와의 약속이다. 리눅스는 linux/, Windows는 windows/가 지킨다.
package platform

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/proc"
)

var (
	// ErrNoIsolation 은 시험 칸을 떼어 놓지 못했거나, 떼어 놓은 것을 확인하지 못한 것이다. 시험하지 않는다. 결과는 "모름"이다.
	ErrNoIsolation = errors.New("시험 칸을 떼어 놓지 못했습니다")
	// ErrNotYet 은 이 운영체제에서 아직 만들지 않은 것이다.
	ErrNotYet = errors.New("이 운영체제에서는 아직 되지 않습니다")
)

type HostInfo struct {
	OS       string
	Name     string
	CPUs     int
	MemoryMB int64
	Libc     string // 글자 정렬이 달라질 수 있는 부품의 판. 되살린 컴퓨터와 다르면 색인을 확인한다
}

type Problem struct{ Code, Text string }

// Frozen 은 백업하는 동안 읽을 경로다. Exact면 한 순간의 모습이다(Windows의 VSS).
type Frozen struct {
	Path    string
	Exact   bool
	Release func() error
}

type DBPath struct{ Kind, Path string }

type Platform interface {
	// 모든 경로는 절대 경로다. Windows의 긴 경로와 드라이브 문자는 이 안에서 처리한다
	Describe() HostInfo
	CheckInstall(stateDir string) []Problem // 폴더 권한. 하나라도 있으면 켜지 않는다
	SaveSecret(name string, v []byte) error // 리눅스 0600, Windows DPAPI + ACL
	LoadSecret(name string) ([]byte, error)
	DeleteSecret(name string) error
	Freeze(ctx context.Context, path string) (Frozen, error)
	LiveDBPaths(ctx context.Context) []DBPath // 켜진 DB의 데이터 폴더. 폴더 백업에서 뺀다
	Sandbox(ctx context.Context, s SandboxSpec) (proc.Result, error)
	ListenLocal(stateDir string) (net.Listener, error) // 화면과 일꾼의 통로. 유닉스 소켓, named pipe
	DialLocal(ctx context.Context, stateDir string) (net.Conn, error)
	FreeBytes(path string) (int64, error)
	DiskBytes(path string) (int64, error)   // 그 디스크의 전체 크기
	Forget(ctx context.Context, dir string) // 이 폴더의 파일을 메모리에서 내보낸다. 방금 쓴 것을 디스크에서 정말 읽어 보려는 것이다. 못 하면 그냥 둔다
	SameDisk(a, b string) string            // yes, no, unknown
}

// Bind 는 바깥의 자리(Host)를 칸 안의 자리(In)에 붙인다. 시험 폴더가 지킬 폴더 안에 있을 수 있으므로(홈 폴더를 지킬 때) 칸 안에서는 다른 이름으로 부른다.
type Bind struct{ Host, In string }

// SandboxSpec 은 떼어 놓은 칸에서 프로그램 하나를 켜는 부탁이다. 여기 적은 것 말고는 보이지 않는다.
type SandboxSpec struct {
	Program  string
	Args     []string
	Stdin    []byte // 비밀은 이리로만 준다
	ReadOnly []Bind // 보이지만 쓸 수 없는 것
	Writable []Bind // 시험 폴더뿐
	Network  bool   // 받기에만 켠다
	Probe    Probe  // 안에서 일부러 해 볼 것. Network가 꺼져 있으면 문 두드리기가 저절로 더해진다
}

// Probe 는 막혀야 하는 일들이다. 안에서 켜진 프로그램이 일을 시작하기 전에 모두 해 보고, 하나라도 되면 멈춘다.
type Probe struct {
	Hidden    []string `json:"hidden,omitempty"`     // 읽을 수 없어야 하는 것
	DenyWrite []string `json:"deny_write,omitempty"` // 쓸 수 없어야 하는 것
	Door      string   `json:"door,omitempty"`       // 같은 컴퓨터에 띄운 시험용 문. 닿으면 안 된다
	Knock     string   `json:"knock,omitempty"`      // 문에서 받을 말
}

// Proof 는 안에서 해 본 결과다.
type Proof struct {
	Network   string   `json:"network"`    // none, open
	ProdWrite string   `json:"prod_write"` // denied, allowed
	Hidden    bool     `json:"hidden"`     // 가려야 할 것을 하나도 읽지 못했다
	Leaks     []string `json:"leaks,omitempty"`
	Tried     int      `json:"tried"`
}

// OK 는 해 본 것이 모두 막혔는지다.
func (p Proof) OK(needNoNetwork bool) bool {
	return p.Tried > 0 && p.Hidden && p.ProdWrite == "denied" && len(p.Leaks) == 0 && (!needNoNetwork || p.Network == "none")
}

// Try 는 안에서 부른다. 막혀야 할 일을 정말로 해 본다.
func (p Probe) Try() Proof {
	r := Proof{Network: "open", ProdWrite: "denied", Hidden: true}
	for _, h := range p.Hidden {
		r.Tried++
		if _, err := os.Lstat(h); err == nil {
			r.Hidden = false
			r.Leaks = append(r.Leaks, "읽을 수 있음: "+filepath.Base(h))
		}
	}
	for _, d := range p.DenyWrite {
		r.Tried++
		f := filepath.Join(d, ".drc-probe-"+strconv.FormatInt(time.Now().UnixNano(), 36))
		if err := os.WriteFile(f, nil, 0o600); err == nil {
			_ = os.Remove(f)
			r.ProdWrite = "allowed"
			r.Leaks = append(r.Leaks, "쓸 수 있음: "+filepath.Base(d))
		}
	}
	if p.Door != "" {
		r.Tried++
		c, err := net.DialTimeout("tcp", p.Door, 2*time.Second)
		if err == nil {
			_ = c.Close()
			r.Leaks = append(r.Leaks, "네트워크가 열려 있음")
		} else {
			r.Network = "none"
		}
	}
	return r
}

// OpenDoor 는 격리를 확인할 때만 잠깐 띄우는 문이다. 바깥 인터넷이 원래 끊긴 컴퓨터에서도 확인이 되게 한다.
// 문이 정말 열려 있는지 밖에서 먼저 두드려 본다. 안 열린 문에 못 닿는 것은 격리의 증거가 아니다.
func OpenDoor() (addr string, visits func() int, closeDoor func(), err error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, nil, err
	}
	got := make(chan struct{}, 64)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
			select {
			case got <- struct{}{}:
			default:
			}
		}
	}()
	c, err := net.DialTimeout("tcp", l.Addr().String(), 2*time.Second)
	if err != nil {
		_ = l.Close()
		return "", nil, nil, fmt.Errorf("시험용 문을 열지 못했습니다: %w", err)
	}
	_ = c.Close()
	select {
	case <-got:
	case <-time.After(2 * time.Second):
		_ = l.Close()
		return "", nil, nil, errors.New("시험용 문이 답하지 않습니다")
	}
	return l.Addr().String(), func() int { return len(got) }, func() { _ = l.Close() }, nil
}
