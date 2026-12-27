// noah-service 는 Windows 서비스로 도는 일꾼이다. 사람이 켜면 아무것도 하지 않는다.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows/svc"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/app"
)

func main() {
	sys := app.Here()
	if is, err := svc.IsWindowsService(); err != nil || !is || !sys {
		fmt.Fprintln(os.Stderr, "Windows 서비스로만 돕니다. 설치 파일(noah-setup)이 등록합니다")
		os.Exit(1)
	}
	if err := svc.Run(app.ServiceName, service{}); err != nil {
		note(err)
		os.Exit(1)
	}
}

type service struct{}

func (service) Execute(_ []string, asks <-chan svc.ChangeRequest, say chan<- svc.Status) (bool, uint32) {
	say <- svc.Status{State: svc.StartPending, WaitHint: 30000}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	up, end := make(chan struct{}), make(chan error, 1)
	go func() { end <- app.WorkWindows(ctx, true, true, func() { close(up) }) }()
	select {
	case <-up:
	case err := <-end:
		note(err)
		return true, 1
	}
	const take = svc.AcceptStop | svc.AcceptShutdown
	say <- svc.Status{State: svc.Running, Accepts: take}
	for {
		select {
		case err := <-end: // 스스로 멈추면 안 된다. 멈췄으면 Windows가 다시 켜게 실패로 끝낸다
			note(err)
			return true, 2
		case c := <-asks:
			switch c.Cmd {
			case svc.Interrogate:
				say <- c.CurrentStatus
			case svc.Stop, svc.Shutdown:
				say <- svc.Status{State: svc.StopPending, WaitHint: 30000}
				stop()
				select {
				case <-end:
				case <-time.After(25 * time.Second):
				}
				return false, 0
			}
		}
	}
}

// note 는 서비스가 켜지지 못한 까닭을 상태 폴더에 남긴다. 비밀은 오류의 글에 들어가지 않는다.
func note(err error) {
	if err == nil {
		err = errors.New("일꾼이 까닭 없이 끝났습니다")
	}
	p := filepath.Join(app.DefaultDir(), "service.log")
	flag := os.O_APPEND
	if st, e := os.Stat(p); e == nil && st.Size() > 1<<20 {
		flag = os.O_TRUNC
	}
	if f, e := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|flag, 0o600); e == nil {
		fmt.Fprintf(f, "%s %s\n", time.Now().UTC().Format(time.RFC3339), strings.ReplaceAll(err.Error(), "\n", " / "))
		_ = f.Close()
	}
}
