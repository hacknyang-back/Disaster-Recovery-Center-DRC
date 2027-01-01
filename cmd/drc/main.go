// drc 는 노아다. 백업하고, 되살려 보고, 되살린다.
package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/app"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine/kopia"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/paper"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform/local"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/proc"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/rescue"
)

const help = `노아(DRC) %s — 되살려 보지 않은 백업은 초록이 아닙니다

  drc ui                       화면을 엽니다 (처음이면 여기서 시작하세요)
  drc status                   지금 살릴 수 있는지 한눈에 봅니다
  drc add <폴더>               지킬 폴더를 더합니다
  drc add-db <주소> <포트> <계정> [--kind postgres|mariadb|mysql] [--bin 폴더] [--xtrabackup 폴더]
                               지킬 DB를 더합니다(안 적으면 PostgreSQL). 비밀번호는 따로 묻습니다
  drc db-account mariadb|mysql|postgres
                               DB 관리자가 한 번 칠, 백업용 계정을 만드는 명령을 보여 줍니다
  drc db-password <항목> [--bin 폴더] [--xtrabackup 폴더]
                               DB의 비밀번호를 바꿨을 때 새것을 넣습니다
  drc keep <폴더>              보관할 곳을 정합니다 (외장 디스크처럼 다른 디스크)
  drc move <새 폴더>           보관할 곳을 바꿉니다. 옛 폴더는 그대로 둡니다. 복구 종이를 다시 만들어야 합니다
  drc far                      인터넷 너머의 잠긴 저장소(S3)를 다른 장소로 정합니다. 묻는 대로 답하세요
  drc far copy|locks|check     지금 복사하기, 잠금 늘리기, 다시 검사하기
  drc far policy <버킷> [앞에 붙는 이름]
                               저장소 회사의 화면에 붙여 넣을 권한 문서를 보여 줍니다
  drc backup [항목]            지금 백업합니다
  drc drill [항목] [--far] [--at "2026-12-25 02:59"]
                               지금 되살려 보고 원본 기록과 견줍니다. --far면 다른 장소의 사본으로 하고,
                               --at을 붙이면 다른 장소를 그때의 모습(누가 건드리기 전)으로 엽니다
  drc copies [항목]            사본 목록
  drc restore <항목> <사본> [--sub 이름] [--to 윗폴더]
                               새 폴더에 되살립니다. 있던 것을 덮지 않습니다
  drc restore <DB 항목> [--at "2026-12-25 02:59"] [--to 윗폴더]
                               DB를 그 시각으로 되돌려 새 폴더에 둡니다. 안 적으면 받아 둔 끝까지입니다
  drc exercise                 재해 훈련의 지금 단계를 봅니다. 순서대로:
    start [--since "2026-12-25 02:59"] [--real]
                               시작합니다. --since는 재해가 난 때, --real은 훈련이 아니라 진짜일 때
    open                       복구 종이의 값을 넣어 저장소를 엽니다
    choose [--at "…"] [--to 윗폴더] [--db-at "…"]
                               되살릴 때를 고르고 승인합니다. --to와 --db-at은 진짜일 때만
    done|skip|stuck|retry <단계> [적을 말]
    stop <까닭>                도중에 그만둡니다. 기록에 남습니다
    report [번호] --out <파일> 한 장 보고서(.html)나 표(.csv)를 새 파일에 씁니다
  drc paper --out <파일>       복구 종이를 만듭니다 (암호가 들어 있습니다. 인쇄한 뒤 지우세요)
  drc reset-records            깨져서 읽을 수 없는 기록장을 옆으로 옮기고 새로 시작합니다. 사본은 그대로입니다
  drc rescue --into <새 폴더> [--report 보고서.html] [--since "2026-12-25 02:59"]
             [--pg 폴더] [--mariadb 폴더] [--mysql 폴더] [--xtrabackup 폴더]
                               새 컴퓨터에서 복구 종이만으로 되살립니다. DB 프로그램은 안 적으면 찾습니다
  drc agent                    일꾼을 켭니다 (정해 둔 시각에 백업합니다)
  drc stop                     켜져 있는 일꾼을 끕니다. 하던 백업은 멈춥니다
  drc version

상태 폴더: %s (DRC_HOME으로 바꿀 수 있습니다)
`

// out1과 err1은 화면에 찍는 두 길이다. 파일 이름이나 엔진의 말에 든 제어 글자가 터미널을 조종하지 못하게 거른다.
var out1, err1 = plain{os.Stdout}, plain{os.Stderr}

type plain struct{ w io.Writer }

func (p plain) Write(b []byte) (int, error) {
	_, err := p.w.Write(bytes.Map(func(r rune) rune {
		if r < 32 && r != '\n' && r != '\t' || r >= 0x7f && r < 0xa0 || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069 {
			return '?'
		}
		return r
	}, b))
	return len(b), err
}

func main() {
	local.Init()
	proc.PrivateFiles()
	ctx, off := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer off()
	args := os.Args[1:]
	if len(args) == 0 {
		args = []string{"help"}
	}
	err := run(ctx, args[0], args[1:])
	if err != nil {
		text, detail, _ := strings.Cut(err.Error(), "\n")
		fmt.Fprintln(err1, "안 됐습니다:", text)
		if detail != "" {
			fmt.Fprintln(err1, "자세히:", detail)
		}
		off()
		os.Exit(1)
	}
}

func run(ctx context.Context, cmd string, args []string) error {
	f := flag.NewFlagSet("drc "+cmd, flag.ContinueOnError)
	switch cmd {
	case "help", "-h", "--help":
		fmt.Fprintf(out1, help, app.Version, app.DefaultDir())
		return nil
	case "version", "--version":
		fmt.Fprintln(out1, app.Version)
		return nil
	case "agent":
		return agent(ctx)
	case "ui":
		return ui(ctx)
	case "stop":
		return stop(ctx)
	case "rescue":
		return rescueCmd(ctx, f, args)
	}
	sub, to, out := f.String("sub", "", "사본 안의 폴더나 파일 하나"), f.String("to", "", "새 폴더를 만들 윗폴더"), f.String("out", "", "종이를 쓸 파일")
	at, pg := f.String("at", "", "DB를 되돌릴 시각. 예: 2026-12-25 02:59 (한국 시각)"), f.String("pg", "", "PostgreSQL 프로그램 폴더. --bin과 같다")
	kind, bin, tool := f.String("kind", "postgres", "DB의 종류: postgres, mariadb, mysql"), f.String("bin", "", "DB 프로그램 폴더"), f.String("xtrabackup", "", "Percona XtraBackup의 폴더(MySQL)")
	far := f.Bool("far", false, "다른 장소의 사본")
	since, dbAt, realOne, yes := f.String("since", "", "재해가 난 때"), f.String("db-at", "", "진짜 재해: DB를 이 시각까지"), f.Bool("real", false, "훈련이 아니라 진짜 재해"), f.Bool("yes", false, "묻지 않고 승인")
	name, store := f.String("name", "", "보일 이름"), f.String("store", "", "보관하는 곳 번호")
	pos, err := parse(f, args)
	if err != nil {
		return err
	}
	c, err := connect(ctx)
	if err != nil {
		return err
	}
	defer c.close()
	arg := func(n int) string {
		if n < len(pos) {
			return pos[n]
		}
		return ""
	}
	abs := func(p string) string {
		if p != "" {
			p, _ = filepath.Abs(p)
		}
		return p
	}
	var id struct{ ID, Note string }
	switch cmd {
	case "status":
		return c.status(ctx)
	case "add":
		if err := c.post(ctx, "/api/folder", map[string]string{"path": abs(arg(0)), "name": *name}, &id); err != nil {
			return err
		}
		fmt.Fprintln(out1, "지킬 것에 넣었습니다:", id.ID)
	case "add-db":
		// 주소와 포트와 계정만 명령줄로 받는다. 비밀번호를 명령줄에 적으면 다른 사용자에게 보인다
		q := map[string]any{"host": arg(0), "user": arg(2), "name": *name, "kind": *kind, "bin": abs(cmp.Or(*bin, *pg)), "tool": abs(*tool)}
		if q["port"], err = strconv.Atoi(arg(1)); err != nil || arg(2) == "" {
			return errors.New("주소(또는 소켓 폴더), 포트, 계정을 차례로 적어 주세요. 예: drc add-db /var/run/postgresql 5432 drc, drc add-db /run/mysqld/mysqld.sock 3306 drc_backup --kind mariadb")
		}
		if q["password"], err = ask(bufio.NewReader(os.Stdin), "DB 비밀번호(없으면 엔터)", true); err != nil {
			return err
		}
		var k app.DBCheck
		if err := c.post(ctx, "/api/db/check", q, &k); err != nil {
			return err
		}
		for _, x := range k.Findings {
			fmt.Fprintln(out1, "-", x.Text)
			if x.Fix != "" {
				fmt.Fprintln(out1, "   ", strings.ReplaceAll(x.Fix, "\n", "\n    "))
			}
		}
		if !k.OK {
			return errors.New("먼저 고칠 것이 있습니다. 위의 명령을 DB 관리자에게 부탁하세요")
		}
		if err := c.post(ctx, "/api/db", q, &id); err != nil {
			return err
		}
		fmt.Fprintln(out1, "지킬 것에 넣었습니다:", id.ID)
	case "db-account":
		var r struct{ SQL string }
		if err := c.get(ctx, "/api/db/account?kind="+url.QueryEscape(arg(0)), &r); err != nil {
			return err
		}
		fmt.Fprintln(out1, r.SQL)
	case "db-password":
		items, err := c.items(ctx, arg(0))
		if err != nil {
			return err
		}
		if len(items) != 1 || items[0].DB == nil {
			return errors.New("어느 DB인지 항목 번호를 적어 주세요. 번호는 drc status에 나옵니다")
		}
		q := map[string]string{"item": items[0].ID, "bin": abs(cmp.Or(*bin, *pg)), "tool": abs(*tool)}
		if q["password"], err = ask(bufio.NewReader(os.Stdin), "새 DB 비밀번호(없으면 엔터)", true); err != nil {
			return err
		}
		if err := c.post(ctx, "/api/db/change", q, nil); err != nil {
			return err
		}
		fmt.Fprintln(out1, "바꿨습니다. 사본과 기록은 그대로 이어집니다")
	case "keep":
		if err := c.post(ctx, "/api/office", map[string]string{"path": abs(arg(0))}, &id); err != nil {
			return err
		}
		fmt.Fprintln(out1, "보관할 곳을 만들었습니다:", id.ID)
	case "move":
		if err := c.post(ctx, "/api/office/move", map[string]string{"path": abs(arg(0))}, &id); err != nil {
			return err
		}
		fmt.Fprintln(out1, "보관할 곳을 바꿨습니다:", id.ID)
		if id.Note != "" {
			fmt.Fprintln(out1, id.Note)
		}
		fmt.Fprintln(out1, "옛 폴더는 그대로 두었습니다. 옛 종이로는 새 폴더를 열 수 없으니 drc backup을 하고 drc paper로 종이를 다시 만드세요. DB는 그 백업이 끝날 때까지의 시각으로는 되돌릴 수 없습니다")
	case "reset-records":
		var m struct{ Moved string }
		if err := c.post(ctx, "/api/records/reset", nil, &m); err != nil {
			return err
		}
		fmt.Fprintf(out1, "깨진 기록장을 %s 로 옮기고 새로 시작했습니다. 다시 되살려 볼 때까지 모두 \"모름\"입니다\n", m.Moved)
	case "far":
		return c.far(ctx, arg(0), arg(1), arg(2))
	case "backup", "drill":
		items, err := c.items(ctx, arg(0))
		if err != nil {
			return err
		}
		when, err := moment(*at)
		if err != nil {
			return err
		}
		if *far {
			var s app.State
			if err := c.get(ctx, "/api/state", &s); err != nil {
				return err
			}
			for _, o := range s.Target.Stores {
				if o.Place == core.PlaceFar {
					*store = o.ID
				}
			}
			if *store == "" {
				return errors.New("다른 장소를 아직 정하지 않았습니다. drc far를 치세요")
			}
		}
		for _, it := range items {
			err = errors.Join(err, c.job(ctx, "/api/"+cmd, map[string]any{"item": it.ID, "store": *store, "snapshot": arg(1), "at": when}, it.Label())) // 하나가 안 돼도 나머지를 한다
		}
		return errors.Join(err, c.status(ctx))
	case "copies":
		items, err := c.items(ctx, arg(0))
		if err != nil {
			return err
		}
		for _, it := range items {
			var l []app.Copy
			if err := c.get(ctx, "/api/copies?item="+url.QueryEscape(it.ID)+"&store="+url.QueryEscape(*store), &l); err != nil {
				return err
			}
			fmt.Fprintf(out1, "%s (%s)\n", it.Label(), it.ID)
			for _, s := range l {
				note := "되살려 보지 않음"
				if !s.Tested.IsZero() {
					note = core.Day(s.Tested) + "에 되살려 봄: " + word(core.State(s.Result))
				}
				if s.Sudden {
					note += " · 갑자기 많이 바뀐 날"
				}
				fmt.Fprintf(out1, "  %s  %s  파일 %d개  %s\n", s.ID, core.Stamp(s.AsOf), s.Files, note)
			}
		}
	case "restore":
		items, err := c.items(ctx, arg(0))
		if err != nil {
			return err
		}
		if len(items) != 1 || arg(1) == "" && items[0].Kind == "folder" {
			return errors.New("항목과 사본 번호를 적어 주세요. drc copies에 나옵니다")
		}
		when, err := moment(*at)
		if err != nil {
			return err
		}
		if !when.IsZero() && items[0].Kind == "folder" {
			return errors.New("--at은 DB에만 씁니다. 폴더는 사본 번호로 고르세요")
		}
		return c.job(ctx, "/api/restore", map[string]any{"item": items[0].ID, "store": *store, "snapshot": arg(1), "sub": *sub, "parent": abs(*to), "at": when}, items[0].Label())
	case "exercise":
		q := exerciseArgs{at: *at, since: *since, dbAt: *dbAt, into: abs(*to), real: *realOne, yes: *yes, out: *out}
		return c.exercise(ctx, pos, q)
	case "paper":
		if *out == "" {
			return errors.New("--out 뒤에 종이를 쓸 파일 이름을 적어 주세요(.html)")
		}
		w, err := os.OpenFile(*out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return fmt.Errorf("새 파일이어야 합니다: %w", err)
		}
		var p struct{ HTML, ID string }
		if err = c.post(ctx, "/api/paper", nil, &p); err == nil {
			_, err = w.WriteString(p.HTML)
		}
		if e := w.Close(); err == nil {
			err = e
		}
		if err != nil {
			_ = os.Remove(*out)
			return err
		}
		fmt.Fprintf(out1, "복구 종이를 %s에 썼습니다. 암호가 들어 있습니다. 두 장 인쇄한 다음 이 파일을 지우세요.\n", *out)
	default:
		return fmt.Errorf("모르는 말입니다: %s. drc help를 치면 쓸 수 있는 말이 나옵니다", cmd)
	}
	return nil
}

// parse 는 옵션과 이름을 섞어 써도 읽는다.
func parse(f *flag.FlagSet, args []string) (pos []string, err error) {
	for {
		if err = f.Parse(args); err != nil {
			return
		}
		if f.NArg() == 0 {
			return
		}
		pos, args = append(pos, f.Arg(0)), f.Args()[1:]
	}
}

func agent(ctx context.Context) error {
	a, err := app.Open(app.Options{})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	go func() { a.Run(ctx, true); close(done) }()
	fmt.Fprintln(out1, "노아가 켜졌습니다. 화면은 drc ui로 엽니다")
	err = a.Serve(ctx, true)
	cancel()
	<-done
	_ = a.Close()
	if errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

func ui(ctx context.Context) error {
	c, err := dial(ctx)
	if err != nil { // 일꾼이 꺼져 있으면 켠다
		self, err := os.Executable()
		if err != nil {
			return err
		}
		log := filepath.Join(app.DefaultDir(), "agent.log")
		if err := os.MkdirAll(app.DefaultDir(), 0o700); err != nil {
			return err
		}
		if err := proc.Detach(self, []string{"agent"}, log); err != nil {
			return err
		}
		for range 100 {
			if c, err = dial(ctx); err == nil {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if c == nil {
			b, _ := os.ReadFile(log)
			return fmt.Errorf("노아를 켜지 못했습니다\n%s", b[max(0, len(b)-2000):])
		}
	}
	var u struct{ URL string }
	if err := c.post(ctx, "/api/own/ticket", nil, &u); err != nil {
		return err
	}
	fmt.Fprintln(out1, "브라우저에서 여세요(2분 안에 한 번만 쓸 수 있습니다):")
	fmt.Fprintln(out1, " ", u.URL)
	if p, err := url.Parse(u.URL); err == nil {
		fmt.Fprintf(out1, "멀리 있는 서버라면 내 PC에서 먼저: ssh -L %s:127.0.0.1:%s 서버\n", p.Port(), p.Port())
	}
	return nil
}

func stop(ctx context.Context) error {
	c, err := dial(ctx)
	if err != nil {
		fmt.Fprintln(out1, "켜져 있지 않습니다")
		return nil
	}
	var ok map[string]bool
	if err := c.post(ctx, "/api/own/stop", nil, &ok); err != nil {
		return err
	}
	for range 300 {
		if _, err := dial(ctx); err != nil {
			fmt.Fprintln(out1, "일꾼을 껐습니다")
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("30초를 기다려도 꺼지지 않습니다")
}

type client struct {
	h     *http.Client
	close func()
	own   bool // 켜져 있는 일꾼이 없어 이 명령이 잠깐 켠 것이다. 명령이 끝나면 함께 꺼진다
}

// dial 은 켜져 있는 일꾼의 유닉스 소켓에 잇는다.
func dial(ctx context.Context) (*client, error) {
	dir := app.DefaultDir()
	p := local.New("")
	n, err := p.DialLocal(ctx, dir)
	if err != nil {
		return nil, err
	}
	_ = n.Close()
	return &client{h: &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return p.DialLocal(ctx, dir) }}}, close: func() {}}, nil
}

// connect 는 일꾼이 켜져 있으면 그것에, 꺼져 있으면 이 명령이 도는 동안만 켠 일꾼에 부탁한다. 하는 일은 같다.
func connect(ctx context.Context) (*client, error) {
	if c, err := dial(ctx); err == nil {
		return c, nil
	}
	a, err := app.Open(app.Options{})
	if err != nil {
		return nil, err
	}
	in, cancel := context.WithCancel(ctx)
	done := make(chan struct{}, 2)
	go func() { a.Run(in, false); done <- struct{}{} }()
	go func() { _ = a.Serve(in, false); done <- struct{}{} }()
	c, err := dial(ctx)
	if err != nil {
		cancel()
		return nil, err
	}
	c.own, c.close = true, func() { cancel(); <-done; <-done; _ = a.Close() }
	return c, nil
}

func (c *client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	q, err := http.NewRequestWithContext(ctx, method, "http://drc"+path, body)
	if err != nil {
		return err
	}
	r, err := c.h.Do(q)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if r.StatusCode != http.StatusOK {
		var e struct{ Error, Detail string }
		_ = json.NewDecoder(r.Body).Decode(&e)
		return errors.New(strings.TrimSpace(e.Error + "\n" + e.Detail))
	}
	return json.NewDecoder(r.Body).Decode(out)
}

func (c *client) get(ctx context.Context, path string, out any) error {
	return c.do(ctx, http.MethodGet, path, nil, out)
}
func (c *client) post(ctx context.Context, path string, in, out any) error {
	return c.do(ctx, http.MethodPost, path, in, out)
}

func (c *client) items(ctx context.Context, want string) ([]core.Item, error) {
	var s app.State
	if err := c.get(ctx, "/api/state", &s); err != nil {
		return nil, err
	}
	var out []core.Item
	for _, it := range s.Target.Items {
		if want == "" || it.ID == want || it.Label() == want {
			out = append(out, it)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("그런 항목이 없습니다. drc status에 나옵니다")
	}
	return out, nil
}

func (c *client) job(ctx context.Context, path string, in any, label string) error {
	var j struct{ Job string }
	if err := c.post(ctx, path, in, &j); err != nil {
		return err
	}
	step := ""
	for {
		var s app.Job
		if err := c.get(ctx, "/api/wait?job="+url.QueryEscape(j.Job), &s); err != nil {
			return err
		}
		if s.Step != step && s.End.IsZero() {
			step = s.Step
			fmt.Fprintf(out1, "%s: %s\n", label, step)
		}
		if s.End.IsZero() {
			continue
		}
		if m, ok := s.Result.(map[string]any); ok && path == "/api/restore" {
			fmt.Fprintf(out1, "%s: %v 에 되살렸습니다\n", label, m["path"])
			if t, _ := m["text"].(string); t != "" && s.Error == "" {
				fmt.Fprintf(out1, "%s: %s\n", label, t)
			}
			if t, _ := m["start"].(string); t != "" {
				fmt.Fprintf(out1, "DB를 켜는 명령(이 컴퓨터 안에서만 열립니다):\n  %s\n", t)
			}
		}
		if s.Error != "" {
			return errors.New(s.Error + "\n" + s.Detail)
		}
		if m, ok := s.Result.(map[string]any); ok { // 스크립트가 성공으로 알면 안 된다
			if r, _ := m["result"].(string); path == "/api/drill" && r != core.ResOK {
				return errors.New(label + ": 되살려 봤지만 모두 같다고 확인하지 못했습니다. 까닭은 drc status에 나옵니다")
			}
			if r, _ := m["result"].(string); path == "/api/backup" && r != core.ResOK {
				return errors.New(label + ": 사본은 만들었지만 담지 못했거나 도중에 바뀐 것이 있습니다. 무엇인지는 drc status에 나옵니다")
			}
			if r, _ := m["ok"].(bool); path == "/api/restore" && !r {
				return errors.New(label + ": 되살렸지만 모두 같다고 확인하지 못했습니다")
			}
		}
		return nil
	}
}

func word(s core.State) string {
	switch s {
	case core.Proven:
		return "원본 기록과 같음"
	case core.Fail:
		return "실패"
	case core.Partial:
		return "일부만"
	}
	return "모름"
}

// far 는 다른 장소를 정한다. 비밀값은 명령줄로 받지 않는다. 명령줄은 다른 사용자에게도 보인다.
func (c *client) far(ctx context.Context, do, bucket, prefix string) error {
	switch do {
	case "":
	case "copy", "locks", "check":
		return errors.Join(c.job(ctx, "/api/far/"+do, map[string]string{}, "다른 장소"), c.status(ctx))
	case "policy":
		var d map[string]string
		if err := c.get(ctx, "/api/far/policy?"+url.Values{"bucket": {bucket}, "prefix": {prefix}}.Encode(), &d); err != nil {
			return err
		}
		for _, r := range farRoles {
			fmt.Fprintf(out1, "\n── %s (%s)\n%s\n", r.name, r.note, d[r.id])
		}
		return nil
	default:
		return errors.New("drc far 뒤에는 copy, locks, check, policy만 올 수 있습니다")
	}
	in := bufio.NewReader(os.Stdin)
	fmt.Fprintln(err1, "버킷은 버전 관리와 객체 잠금(규정 준수, 30일)을 켜고 만들어 두어야 합니다. 열쇠의 권한 문서는 drc far policy로 볼 수 있습니다.\n실제 AWS와 네이버 클라우드에서는 아직 확인하지 않은 기능입니다.")
	q := map[string]any{}
	for _, x := range [][2]string{{"endpoint", "저장소 주소 (예: s3.ap-northeast-2.amazonaws.com)"}, {"region", "지역 (예: ap-northeast-2)"}, {"bucket", "버킷 이름"}, {"prefix", "앞에 붙는 이름 (비우면 노아가 정합니다)"}} {
		v, err := ask(in, x[1], false)
		if err != nil {
			return err
		}
		q[x[0]] = v
	}
	for _, r := range farRoles {
		a, err := ask(in, r.name+"의 이름"+r.skip, false)
		if err != nil {
			return err
		}
		s := ""
		if a != "" || r.skip == "" {
			if s, err = ask(in, r.name+"의 비밀값", true); err != nil {
				return err
			}
		}
		q[r.id] = map[string]string{"access": a, "secret": s}
	}
	var got struct {
		ID    string
		Check core.CheckValue
	}
	if err := c.post(ctx, "/api/far", q, &got); err != nil {
		return err
	}
	for _, l := range got.Check.Fit {
		fmt.Fprintf(out1, "  [%s] %s  %s\n", map[string]string{"ok": "맞음", "bad": "고칠 것"}[l.Result]+map[bool]string{true: "모름"}[l.Result != "ok" && l.Result != "bad"], l.Name, l.Note)
	}
	if got.Check.Lock == "none" {
		fmt.Fprintln(out1, "정했지만 잠기지 않는 저장소입니다. 열쇠를 빼앗기면 사본도 지워집니다")
	}
	fmt.Fprintln(out1, "다른 장소를 정하고 첫 복사를 시작했습니다. 복구 종이를 새로 만드세요: drc paper --out 종이.html")
	return nil
}

var farRoles = []struct{ id, name, note, skip string }{
	{"up", "올리는 열쇠", "새 사본을 올리기만", ""},
	{"read", "읽기 열쇠", "되살릴 때 쓰고 복구 종이에 적힘", ""},
	{"lock", "잠금 지기 열쇠", "잠금을 늘리기만", ""},
	{"clean", "정리 열쇠", "지울 수 있음. 저장하지 않으니 봉투에 넣어 둘 것", " (검사에 한 번만 씁니다. 없으면 엔터)"},
}

func (c *client) status(ctx context.Context) error {
	var s app.State
	if err := c.get(ctx, "/api/state", &s); err != nil {
		return err
	}
	fmt.Fprintln(out1, "\n사무실이 통째로 사라져도 살릴 수 있나?  →", s.Verdict.Answer.Word)
	for _, r := range s.Verdict.Answer.Reasons {
		fmt.Fprintln(out1, "  ·", r)
	}
	if len(s.Target.Items) > 0 {
		fmt.Fprintln(out1, "  지금 할 일:", s.Verdict.Answer.Next.Text)
	}
	if s.Broken {
		fmt.Fprintln(out1, "  기록장이 깨졌습니다. drc reset-records로 새로 시작하세요. 사본은 그대로입니다")
	}
	names := map[string]string{}
	for _, it := range s.Target.Items {
		names[it.ID] = it.Label()
	}
	for _, v := range s.Verdict.Cells {
		place := "가까운 사본"
		if v.Place == core.PlaceFar {
			place = "다른 장소 사본"
		}
		fmt.Fprintf(out1, "\n%s (%s) · %s\n  %s\n", names[v.Item], v.Item, place, v.Word)
		for _, r := range v.Reasons {
			fmt.Fprintln(out1, "   -", r.Text, strings.Join(r.Names[:min(len(r.Names), 5)], ", "))
		}
		for _, d := range v.Declared {
			fmt.Fprintln(out1, "   ·", d)
		}
		fmt.Fprintln(out1, "  잃는 시간:", v.RPO.Text)
		fmt.Fprintln(out1, "  걸리는 시간:", v.RTO.Text)
	}
	for _, o := range s.Target.Stores {
		if l, ok := s.Verdict.Locks[o.ID]; ok && o.Place == core.PlaceFar {
			fmt.Fprintf(out1, "\n다른 장소: %s\n  잠금: %s\n", o.Where(), l.Text)
		}
	}
	fmt.Fprintln(out1, "\n복구 종이:", s.Verdict.Paper.Text)
	for _, r := range s.Verdict.Alarms {
		fmt.Fprintln(out1, "경보:", r.Text)
	}
	return nil
}

// ask 는 표준 입력에서 한 줄을 받는다. 비밀이면 화면에 보이지 않게 한다.
func ask(in *bufio.Reader, what string, secret bool) (string, error) {
	fmt.Fprint(err1, what+": ")
	if fd := int(os.Stdin.Fd()); secret && term.IsTerminal(fd) {
		b, err := term.ReadPassword(fd)
		fmt.Fprintln(err1)
		return strings.TrimSpace(string(b)), err
	}
	s, err := in.ReadString('\n')
	if err == io.EOF && s != "" {
		err = nil
	}
	return strings.TrimSpace(s), err
}

// moment 는 "2026-12-25 02:59"나 초까지 적은 한국 시각이다.
func moment(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	for _, f := range []string{"2006-01-02 15:04:05", "2006-01-02 15:04"} {
		if t, err := time.ParseInLocation(f, s, core.KST); err == nil {
			return t, nil
		}
	}
	return time.Time{}, errors.New("시각은 2026-12-25 02:59처럼 적어 주세요")
}

func rescueCmd(ctx context.Context, f *flag.FlagSet, args []string) error {
	list := f.Bool("list", false, "지금 보이는 폴더 사본의 시각과 번호 보기")
	snapshot := f.String("snapshot", "", "고른 폴더 사본 번호 하나만 복원")
	into, file := f.String("into", "", "되살릴 새 폴더"), f.String("paper", "", "QR에서 나온 글이 든 파일. -면 표준 입력")
	item, before, eng := f.String("item", "", "항목 하나만"), f.String("before", "", "이 시각까지의 사본만. 예: 2026-12-25 03:00 (한국 시각)"), f.String("engine", app.FindEngine(), "엔진(kopia)의 자리")
	report, since := f.String("report", "", "결과를 쓸 새 파일. .html이면 한 장 보고서, .csv면 표, 나머지는 JSON"), f.String("since", "", "재해가 난 때. 잃은 시간을 여기서부터 셉니다")
	at, pg := f.String("at", "", "DB를 이 시각까지 되돌립니다. 예: 2026-12-25 02:59 (한국 시각)"), f.String("pg", "", "PostgreSQL 프로그램 폴더. 안 적으면 찾습니다")
	maria, mysql, tool := f.String("mariadb", "", "MariaDB 프로그램 폴더"), f.String("mysql", "", "MySQL 프로그램 폴더"), f.String("xtrabackup", "", "Percona XtraBackup의 폴더(MySQL)")
	if _, err := parse(f, args); err != nil {
		return err
	}
	if *list && (*snapshot != "" || *into != "" || *before != "" || *at != "") {
		return errors.New("목록을 먼저 본 뒤 별도로 복원하세요")
	}
	if !*list && *into == "" {
		return errors.New("--into 뒤에 되살릴 새 폴더를 적어 주세요")
	}
	dst, err := filepath.Abs(*into)
	if err != nil {
		return err
	}
	o := rescue.Options{Snapshot: *snapshot, Into: dst, Item: *item, Say: func(s string) { fmt.Fprintln(out1, "·", s) }}
	if *before != "" {
		if o.Before, err = time.ParseInLocation("2006-01-02 15:04", *before, core.KST); err != nil {
			return errors.New("시각은 2026-12-25 03:00처럼 적어 주세요")
		}
	}
	if o.At, err = moment(*at); err != nil {
		return err
	}
	broke, err := moment(*since)
	if err != nil {
		return err
	}
	o.Bins = map[string]string{"postgres": *pg, "mariadb": *maria, "mysql": *mysql, "xtrabackup": *tool}
	o.Host = app.LocalHost()
	if o.Paper, err = readPaper(*file); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "drc-rescue-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp) // 열쇠가 든 임시 설정을 남기지 않는다
	path, err := filepath.Abs(*eng)
	if err != nil {
		return err
	}
	o.Engine = kopia.Engine{Path: path, TempDir: tmp}
	t0 := time.Now()
	if *list {
		candidates, err := rescue.Catalog(ctx, o)
		if err != nil {
			return err
		}
		fmt.Fprintln(out1, "현재 보이는 후보입니다. 내용은 복원 후 검증합니다.")
		for _, s := range candidates {
			fmt.Fprintf(out1, "%s · %s · %d바이트 · %s\n", core.Stamp(s.Start), s.Tags["item"], s.Bytes, s.ID)
		}
		fmt.Fprintln(out1, "원하는 번호를 골라 rescue --snapshot 번호 --into 새폴더 로 진행하세요.")
		return nil
	}
	if o.Host.Plat != nil {
		o.Free = o.Host.Plat.FreeBytes
	}
	rs, err := rescue.Run(ctx, o)
	if len(rs) > 0 {
		fmt.Fprintln(out1, "내용 비교와 별도로 소유자, 상속 권한, 생성 시각, 숨김, 추가 스트림을 확인하세요. 출처가 불분명한 파일은 열지 마세요.")
	}
	if *report != "" && len(rs) > 0 {
		b, rerr := rescueReport(*report, o, rs, t0, broke)
		if rerr != nil {
			return rerr
		}
		w, werr := os.OpenFile(*report, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if werr != nil {
			return werr
		}
		_, werr = w.Write(b)
		if werr = errors.Join(werr, w.Close()); werr != nil {
			return werr
		}
		fmt.Fprintln(out1, "보고서:", *report)
	}
	bad := 0
	for _, r := range rs {
		mark := "같음"
		if !r.OK {
			mark, bad = "확인 필요", bad+1
		}
		if r.Path == "" {
			fmt.Fprintf(out1, "\n[%s] %s · %s\n", mark, r.Name, r.Text)
			continue
		}
		fmt.Fprintf(out1, "\n[%s] %s · %s 사본\n  %s\n  되살린 곳: %s\n  받기와 되살리기 %s, 비교하기 %s\n", mark, r.Name, core.Stamp(r.AsOf), r.Text, r.Path,
			core.Span(time.Duration(r.Fetch*float64(time.Second))), core.Span(time.Duration(r.Compare*float64(time.Second))))
		names := r.Files.Names
		if r.DB != nil {
			names = r.DB.Names
			fmt.Fprintf(out1, "  DB를 켜고 변경 기록을 다시 돌린 시간 %s\n", core.Span(time.Duration(r.Replay*float64(time.Second))))
		}
		for _, n := range append(slices.Clone(names), r.Notes...) {
			fmt.Fprintln(out1, "   -", n)
		}
		if r.Start != "" {
			fmt.Fprintf(out1, "  DB를 켜는 명령(이 컴퓨터 안에서만 열립니다):\n    %s\n", r.Start)
		}
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(out1, "\n처음부터 끝까지 %s 걸렸습니다. 원래 자리로 옮기는 일은 직접 하세요. 이 폴더에는 풀린 자료가 있으니 다 쓰면 지우세요.\n", core.Span(time.Since(t0)))
	if bad > 0 {
		return fmt.Errorf("%d개는 백업할 때의 기록과 같다고 말할 수 없습니다", bad)
	}
	return nil
}

func readPaper(file string) (p paper.Paper, err error) {
	if file != "" {
		var b []byte
		if file == "-" {
			b, err = io.ReadAll(io.LimitReader(os.Stdin, 64<<10))
		} else {
			b, err = os.ReadFile(file)
		}
		if err != nil {
			return p, err
		}
		return paper.Parse(b)
	}
	in := bufio.NewReader(os.Stdin)
	fmt.Fprintln(err1, "복구 종이를 보고 답해 주세요.")
	var at string
	if at, err = ask(in, "2번의 폴더, 또는 주소(host:port)", false); err != nil {
		return
	}
	if strings.HasPrefix(at, "/") {
		p.Store = paper.Place{Kind: "folder", Path: filepath.Clean(at)}
	} else {
		p.Store = paper.Place{Kind: "s3", Endpoint: strings.TrimPrefix(strings.TrimPrefix(at, "https://"), "http://")}
		h, _, _ := net.SplitHostPort(p.Store.Endpoint)
		p.Store.Insecure = h == "127.0.0.1" || h == "localhost" // 이 컴퓨터 안의 시험용 저장소에서만 암호화하지 않는다
		for _, q := range []struct {
			what   string
			to     *string
			secret bool
		}{{"버킷", &p.Store.Bucket, false}, {"앞에 붙는 이름(없으면 그냥 엔터)", &p.Store.Prefix, false}, {"지역(없으면 그냥 엔터)", &p.Store.Region, false}, {"열쇠 이름", &p.AccessKey, true}, {"열쇠 비밀값", &p.SecretKey, true}} {
			v, err := ask(in, q.what, q.secret)
			if err != nil {
				return p, err
			}
			*q.to = strings.Join(strings.Fields(v), "")
		}
		p.Store.Prefix = paper.Under(p.Store.Prefix)
	}
	var lines []string
	for n := 1; n <= 2; n++ {
		l, err := ask(in, fmt.Sprintf("1번 자료 암호 %d줄(확인 글자까지)", n), true)
		if err != nil {
			return p, err
		}
		lines = append(lines, l)
	}
	p.Password, err = paper.Read(strings.Join(lines, " "))
	return
}
