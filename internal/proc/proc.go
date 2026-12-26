// Package proc 은 다른 프로그램을 켜는 한 가지 길이다. 셸을 거치지 않고, 환경 변수를 물려주지 않고, 출력은 정한 만큼만 읽는다.
package proc

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"time"
)

type Cmd struct {
	Path  string // 절대 경로만. 지금 폴더나 PATH에서 찾지 않는다
	Args  []string
	Env   []string // 이것이 전부다
	Dir   string
	Stdin io.Reader
	Out   io.Writer // 비우면 Result.Stdout에 모은다
	Max   int64     // 모을 출력의 한도. 0이면 64MB
	Write []string  // 비우지 않으면 여기에만 쓸 수 있다. 커널이 그런 울타리를 모르면 울타리 없이 켠다
}

type Result struct {
	Code   int
	Stdout []byte
	Stderr string // 마지막 64KB
	Over   bool   // 출력이 한도를 넘었다. 그 출력은 믿지 않는다
}

var (
	ErrNotAbsolute = errors.New("프로그램은 절대 경로로만 켭니다")
	ErrNoFence     = errors.New("이 컴퓨터는 쓰기 울타리를 모릅니다")
)

// Run 은 끝날 때까지 기다린다. ctx가 끝나면 자식까지 멈춘다. err는 켜지 못했거나 멈춘 것이고, 종료 코드는 Result에 있다.
func Run(ctx context.Context, c Cmd) (Result, error) {
	if !filepath.IsAbs(c.Path) {
		return Result{Code: -1}, ErrNotAbsolute
	}
	if len(c.Write) == 0 {
		runtime.LockOSThread() // 부모가 죽으면 함께 죽게 하는 설정이 스레드에 묶인다
		defer runtime.UnlockOSThread()
		return run(ctx, c)
	}
	var r Result
	var err error
	done := make(chan struct{})
	go func() {
		defer close(done)
		runtime.LockOSThread() // 풀지 않는다. 울타리를 친 스레드는 이 일이 끝나면 버려진다
		if err = fence(c.Write); err == nil || errors.Is(err, ErrNoFence) {
			r, err = run(ctx, c)
		}
	}()
	<-done
	return r, err
}

func run(ctx context.Context, c Cmd) (Result, error) {
	if c.Max == 0 {
		c.Max = 64 << 20
	}
	out, tail := &Capped{Max: c.Max}, &tailBuf{max: 64 << 10}
	x := exec.CommandContext(ctx, c.Path, c.Args...)
	x.Env, x.Dir, x.Stdin, x.Stderr = append([]string{}, c.Env...), c.Dir, c.Stdin, tail
	if x.Stdout = c.Out; c.Out == nil {
		x.Stdout = out
	}
	group(x)
	x.WaitDelay = 8 * time.Second
	err := x.Run()
	r := Result{Code: x.ProcessState.ExitCode(), Stdout: out.Bytes(), Stderr: tail.String(), Over: out.Over}
	if ctx.Err() != nil {
		return r, ctx.Err()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return r, nil
	}
	return r, err
}

// Capped 는 정한 만큼만 모은다. 넘으면 Over가 켜지고, 그 출력은 믿지 않는다.
type Capped struct {
	b    bytes.Buffer
	Max  int64
	Over bool
}

func (c *Capped) Bytes() []byte  { return c.b.Bytes() }
func (c *Capped) String() string { return c.b.String() }

func (c *Capped) Write(p []byte) (int, error) {
	if room := c.Max - int64(c.b.Len()); int64(len(p)) > room {
		c.Over = true
		c.b.Write(p[:max(room, 0)])
	} else {
		c.b.Write(p)
	}
	return len(p), nil
}

type tailBuf struct {
	mu  sync.Mutex
	b   []byte
	max int
}

func (t *tailBuf) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > 2*t.max {
		t.b = append([]byte{}, t.b[len(t.b)-t.max:]...)
	}
	return len(p), nil
}

func (t *tailBuf) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.b[max(0, len(t.b)-t.max):])
}
