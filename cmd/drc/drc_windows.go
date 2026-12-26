package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	win "golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/app"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/paper"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform/windows"
)

// 공통의 main은 일꾼을 스스로 켜고 끈다. 설치한 Windows에서는 서비스가 일꾼이다. 그래서 main이 돌기 전에 여기서 자리를 정하고, 다르게 할 명령만 가로챈다.

const serviceName = "Noah"

// installed 는 이 프로그램이 Program Files에 설치된 것인지다. 그 폴더는 관리자만 쓸 수 있다.
func installed(self string) bool {
	for _, id := range []*win.KNOWNFOLDERID{win.FOLDERID_ProgramFiles, win.FOLDERID_ProgramFilesX64} {
		if d, err := win.KnownFolderPath(id, win.KF_FLAG_DONT_VERIFY); err == nil && d != "" && strings.HasPrefix(strings.ToLower(self), strings.ToLower(d)+`\`) {
			return true
		}
	}
	return false
}

func init() {
	if testingBinary() {
		return
	}
	_ = win.SetDefaultDllDirectories(win.LOAD_LIBRARY_SEARCH_SYSTEM32) // 옆에 놓인 가짜 DLL을 부르지 않는다
	self, err := os.Executable()
	if err != nil {
		return
	}
	here, sys := filepath.Dir(self), installed(self)
	set := func(k, v string) {
		if sys || os.Getenv(k) == "" { // 설치한 노아는 환경 변수를 믿지 않는다. 보통 권한의 프로그램이 바꿔 두면, 관리자 창에서 친 명령이 가짜 엔진을 켜게 된다
			_ = os.Setenv(k, v)
		}
	}
	set("DRC_ENGINE", filepath.Join(here, "engine", "kopia.exe"))
	if sys {
		if d, err := win.KnownFolderPath(win.FOLDERID_ProgramData, win.KF_FLAG_DONT_VERIFY); err == nil {
			set("DRC_HOME", filepath.Join(d, "Noah"))
		}
	} else if d, err := win.KnownFolderPath(win.FOLDERID_LocalAppData, win.KF_FLAG_DONT_VERIFY); err == nil {
		set("DRC_HOME", filepath.Join(d, "Noah"))
	}
	if is, _ := svc.IsWindowsService(); is {
		if err := svc.Run(serviceName, service{}); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	args := os.Args[1:]
	if len(args) == 0 {
		return
	}
	done := func(err error) {
		if err != nil {
			text, detail, _ := strings.Cut(err.Error(), "\n")
			fmt.Fprintln(err1, "안 됐습니다:", text)
			if detail != "" {
				fmt.Fprintln(err1, "자세히:", detail)
			}
			os.Exit(1)
		}
		os.Exit(0)
	}
	ctx, off := signal.NotifyContext(context.Background(), os.Interrupt)
	switch args[0] {
	case "help", "-h", "--help", "version", "--version":
		off()
		return
	case "agent":
		if sys {
			done(errors.New("설치한 노아는 서비스가 일합니다. 저절로 켜집니다"))
		}
		done(work(ctx, true, true, func() {
			fmt.Fprintln(out1, "노아가 켜졌습니다. 이 창을 닫으면 꺼집니다. 화면은 다른 창에서 drc ui로 엽니다")
		}))
	case "rescue":
		done(rescueHere(ctx, args[1:]))
	case "share":
		done(share(ctx, args[1:]))
	case "stop":
		if sys {
			done(errors.New("서비스는 Windows의 \"서비스\"에서 관리자가 끕니다"))
		}
	case "ui":
		if _, err := dial(ctx); err != nil {
			if sys {
				done(offline(err))
			}
			done(errors.New("노아가 꺼져 있습니다. 다른 창에서 drc agent를 먼저 켜세요"))
		}
	default: // 일꾼에게 부탁하는 명령이다. 공통의 connect는 일꾼이 없으면 스스로 켜는데, 그 일꾼은 한 순간을 붙잡을 줄 모른다. 우리 것을 먼저 켜 둔다
		if _, err := dial(ctx); err != nil {
			if sys {
				done(offline(err))
			}
			up, fail := make(chan struct{}), make(chan error, 1)
			go func() { fail <- work(context.Background(), false, false, func() { close(up) }) }() // 이 명령이 끝나면 함께 끝난다
			select {
			case <-up:
			case err := <-fail:
				done(err)
			}
			for range 200 { // 통로가 열릴 때까지 조금 걸린다
				if _, err = dial(ctx); err == nil {
					break
				}
				select {
				case err := <-fail:
					done(err)
				case <-time.After(20 * time.Millisecond):
				}
			}
		}
	}
	off()
}

func testingBinary() bool { return strings.HasSuffix(strings.ToLower(os.Args[0]), ".test.exe") }

func offline(err error) error {
	if errors.Is(err, win.ERROR_ACCESS_DENIED) {
		return errors.New("이 계정은 노아를 쓸 수 없습니다. 노아를 설치한 사람이거나 관리자여야 합니다")
	}
	return fmt.Errorf("노아 서비스가 꺼져 있습니다. PC를 다시 켜거나, 관리자로 연 창에서 net start %s 를 치세요\n%w", serviceName, err)
}

// work 는 일꾼이다. 서비스에서도, 설치하지 않고 켠 창에서도 이것이 돈다.
func work(ctx context.Context, schedule, screen bool, ready func()) error {
	a, err := app.Open(app.Options{})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	go func() { a.RunWindows(ctx, schedule); close(done) }()
	ready()
	err = a.ServeWindows(ctx, screen)
	cancel()
	<-done
	_ = a.Close()
	if errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

type service struct{}

func (service) Execute(_ []string, asks <-chan svc.ChangeRequest, say chan<- svc.Status) (bool, uint32) {
	say <- svc.Status{State: svc.StartPending, WaitHint: 30000}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	up, end := make(chan struct{}), make(chan error, 1)
	go func() { end <- work(ctx, true, true, func() { close(up) }) }()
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

// rescueHere 는 공통의 rescue를 나만 볼 수 있는 폴더에 한다. Windows의 새 폴더는 윗폴더의 권한을 물려받아서, 그냥 두면 이 PC의 다른 사용자가 되살린 자료를 본다.
func rescueHere(ctx context.Context, args []string) error {
	value := func(name string) (string, bool) {
		for i, a := range args {
			k, v, eq := strings.Cut(strings.TrimLeft(a, "-"), "=")
			if !strings.HasPrefix(a, "-") || k != name {
				continue
			}
			if !eq && i+1 < len(args) {
				v = args[i+1]
			}
			return v, true
		}
		return "", false
	}
	if _, ok := value("paper"); !ok {
		if err := askPaper(); err != nil {
			return err
		}
		args = append([]string{"--paper", "-"}, args...)
	}
	into, _ := value("into")
	at, err := filepath.Abs(into)
	fresh := false
	var me string
	if into != "" && err == nil {
		u, err := win.GetCurrentProcessToken().GetTokenUser()
		if err != nil {
			return err
		}
		me = u.User.Sid.String()
		if _, err := os.Lstat(at); errors.Is(err, os.ErrNotExist) {
			if err := windows.NewPrivateDir(at, me); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			fresh = true
		}
	}
	err = rescueCmd(ctx, flag.NewFlagSet("rescue", flag.ContinueOnError), args)
	if ok, e := windows.HasRights(at); fresh && e == nil && ok { // 되살리는 엔진의 울타리가 남긴 표시를 지운다
		err = errors.Join(err, windows.Private(at, me))
	}
	return err
}

// askPaper 는 종이를 보고 답을 받아 공통의 rescue가 읽는 글로 바꿔 준다. 공통의 물음은 "/"로 시작하는 폴더만 알아서 E:\노아를 인터넷 주소로 읽는다.
func askPaper() error {
	in := bufio.NewReader(os.Stdin)
	fmt.Fprintln(err1, "복구 종이를 보고 답해 주세요.")
	at, err := ask(in, `2번의 폴더(예: E:\노아), 또는 주소(host:port)`, false)
	if err != nil {
		return err
	}
	p := paper.Paper{Format: "drc-paper/1", Items: []paper.Item{}}
	if at = strings.Trim(at, `"`); filepath.IsAbs(at) {
		p.Store = paper.Place{Kind: "folder", Path: filepath.Clean(at)}
	} else {
		p.Store = paper.Place{Kind: "s3", Endpoint: strings.TrimPrefix(strings.TrimPrefix(at, "https://"), "http://")}
		h, _, _ := net.SplitHostPort(p.Store.Endpoint)
		p.Store.Insecure = h == "127.0.0.1" || h == "localhost"
		for _, q := range []struct {
			what   string
			to     *string
			secret bool
		}{{"버킷", &p.Store.Bucket, false}, {"앞에 붙는 이름(없으면 그냥 엔터)", &p.Store.Prefix, false}, {"지역(없으면 그냥 엔터)", &p.Store.Region, false}, {"열쇠 이름", &p.AccessKey, false}, {"열쇠 비밀값", &p.SecretKey, true}} {
			v, err := ask(in, q.what, q.secret)
			if err != nil {
				return err
			}
			*q.to = strings.Join(strings.Fields(v), "")
		}
	}
	var lines []string
	for n := 1; n <= 2; n++ {
		l, err := ask(in, fmt.Sprintf("1번 자료 암호 %d줄(확인 글자까지)", n), true)
		if err != nil {
			return err
		}
		lines = append(lines, l)
	}
	if p.Password, err = paper.Read(strings.Join(lines, " ")); err != nil {
		return err
	}
	r, w, err := os.Pipe() // 디스크에 적지 않고 이 프로그램 안에서만 건넨다
	if err != nil {
		return err
	}
	go func() { _, _ = w.Write(p.JSON()); _ = w.Close() }()
	os.Stdin = r
	return nil
}

// share 는 공유 폴더(NAS)의 계정을 서비스에 맡긴다. 암호는 명령줄에 적지 않고 물어본다.
func share(ctx context.Context, args []string) error {
	if len(args) != 2 {
		return errors.New(`이렇게 치세요: drc share \\서버\공유이름 계정이름`)
	}
	c, err := dial(ctx)
	if err != nil {
		return offline(err)
	}
	pw, err := ask(bufio.NewReader(os.Stdin), "공유 폴더의 암호", true)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	var ok map[string]bool
	if err := c.post(ctx, "/api/own/share", map[string]string{"share": args[0], "user": args[1], "password": pw}, &ok); err != nil {
		return err
	}
	fmt.Fprintln(out1, "공유 폴더에 들어갈 수 있습니다. 이제 보관할 곳으로 고르세요")
	return nil
}
