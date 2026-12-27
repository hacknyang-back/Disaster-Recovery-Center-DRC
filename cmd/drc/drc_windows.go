package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	win "golang.org/x/sys/windows"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/app"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/paper"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform/windows"
)

// 공통의 main은 일꾼을 스스로 켜고 끈다. 설치한 Windows에서는 서비스가 일꾼이다. 그래서 main이 돌기 전에 여기서 자리를 정하고, 다르게 할 명령만 가로챈다.
// 서비스 자체는 따로 만든 프로그램(packaging/windows/service)이다. Go는 init이 끝나기 전에 Windows가 부르는 것을 받지 않아서, 여기서 서비스를 켜면 영영 켜지지 않는다.

func init() {
	if testingBinary() {
		return
	}
	sys := app.Here()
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
	case "help", "-h", "--help":
		fmt.Fprintf(out1, help, app.Version, app.DefaultDir())
		fmt.Fprintln(out1, "\nWindows에서는 DB(PostgreSQL, MariaDB, MySQL)를 아직 지키지 않습니다(add-db, db-password, restore --at). 다른 장소로 보내는 일(far)과 재해 훈련(exercise)도 아직 하지 않습니다.")
		done(nil)
	case "version", "--version":
		off()
		return
	case "add-db", "db-account", "db-password":
		done(errors.New("DB를 지키는 일은 Windows에서 아직 하지 않습니다. 리눅스의 노아를 쓰세요"))
	case "far":
		done(app.ErrNoFar)
	case "exercise":
		done(app.ErrNoExercise)
	case "agent":
		if sys {
			done(errors.New("설치한 노아는 서비스가 일합니다. 저절로 켜집니다"))
		}
		done(app.WorkWindows(ctx, true, true, func() {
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
		c, err := dial(ctx)
		if err != nil {
			if sys {
				done(offline(err))
			}
			done(errors.New("노아가 꺼져 있습니다. 다른 창에서 drc agent를 먼저 켜세요"))
		}
		var u struct{ URL string }
		if err := c.post(ctx, "/api/own/ticket", nil, &u); err != nil {
			done(err)
		}
		fmt.Fprintln(out1, "브라우저에서 여세요(2분 안에 한 번만 쓸 수 있습니다):")
		fmt.Fprintln(out1, " ", u.URL)
		done(nil)
	case "paper": // 종이에는 자료 암호가 있다. 공통의 명령이 만드는 파일은 Windows에서 폴더의 권한을 물려받아 남이 읽을 수 있다
		if err := wake(ctx, sys); err != nil {
			done(err)
		}
		done(paperFile(ctx, args[1:]))
	default:
		if err := wake(ctx, sys); err != nil {
			done(err)
		}
	}
	off()
}

// wake 는 일꾼에게 부탁하기 전에 일꾼이 있는지 본다. 공통의 connect는 일꾼이 없으면 스스로 켜는데, 그 일꾼은 한 순간을 붙잡을 줄 모른다. 우리 것을 먼저 켜 둔다.
func wake(ctx context.Context, sys bool) error {
	_, err := dial(ctx)
	if err == nil {
		return nil
	}
	if sys {
		return offline(err)
	}
	up, fail := make(chan struct{}), make(chan error, 1)
	go func() { fail <- app.WorkWindows(context.Background(), false, false, func() { close(up) }) }() // 이 명령이 끝나면 함께 끝난다
	select {
	case <-up:
	case err := <-fail:
		return err
	}
	for range 200 { // 통로가 열릴 때까지 조금 걸린다
		if _, err = dial(ctx); err == nil {
			return nil
		}
		select {
		case err := <-fail:
			return err
		case <-time.After(20 * time.Millisecond):
		}
	}
	return err
}

// paperFile 은 나만 읽을 수 있는 파일에 종이를 쓴다.
func paperFile(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("paper", flag.ContinueOnError)
	out := fs.String("out", "", "종이를 쓸 새 파일(.html)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *out == "" {
		return errors.New("--out 뒤에 종이를 쓸 파일 이름을 적어 주세요(.html)")
	}
	at, err := filepath.Abs(*out)
	if err != nil {
		return err
	}
	c, err := dial(ctx)
	if err != nil {
		return err
	}
	var p struct{ HTML, ID string }
	if err := c.post(ctx, "/api/paper", nil, &p); err != nil {
		return err
	}
	f, err := windows.NewPrivateFile(at)
	if err != nil {
		return fmt.Errorf("새 파일이어야 합니다: %w", err)
	}
	_, err = f.WriteString(p.HTML)
	if err = errors.Join(err, f.Close()); err != nil {
		_ = os.Remove(at)
		return err
	}
	fmt.Fprintf(out1, "복구 종이를 %s에 썼습니다. 암호가 들어 있습니다. 두 장 인쇄한 다음 이 파일을 지우세요.\n", at)
	return nil
}

func testingBinary() bool { return strings.HasSuffix(strings.ToLower(os.Args[0]), ".test.exe") }

func offline(err error) error {
	if errors.Is(err, win.ERROR_ACCESS_DENIED) {
		return errors.New("이 계정은 노아를 쓸 수 없습니다. 노아를 설치한 사람이거나 관리자여야 합니다")
	}
	return fmt.Errorf("노아 서비스가 꺼져 있습니다. PC를 다시 켜거나, 관리자로 연 창에서 net start %s 를 치세요\n%w", app.ServiceName, err)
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
	if errors.Is(err, engine.ErrDenied) {
		err = fmt.Errorf("%w\n저장소가 공유 폴더에 있으면 바로 되살리지 못합니다. 저장소 폴더를 통째로 이 PC나 외장 디스크에 복사한 다음, 복사한 폴더를 적어 주세요", err)
	}
	if err != nil && strings.Contains(err.Error(), win.ERROR_PRIVILEGE_NOT_HELD.Error()) {
		err = fmt.Errorf("사본에 링크가 들어 있습니다. 링크를 만들 권한이 있어야 하니, 관리자 권한으로 연 창에서 새 폴더에 다시 하세요\n%w", err)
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
		p.Store.Prefix = paper.Under(p.Store.Prefix)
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
