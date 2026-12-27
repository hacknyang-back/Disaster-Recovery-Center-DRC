//go:build linux

// demo 는 ROADMAP의 "5분 시연"을 처음부터 끝까지 혼자 해 본다. 모두 이 컴퓨터 안에서 만든 가짜 가게와 연습용 저장소다.
//
//	go run ./tools/demo -noah <푼 묶음 폴더> -pg <PostgreSQL의 bin> -vgw <versitygw> -out <새 폴더> [-n 3] [-orders 500000] [-hand]
//
// 한 번에 하는 일: 가게(표 42개)를 만들고 백업·복사한다 → 주문 표를 지우고 서버를 끈다 → 사무실 사본을 지운다 → 관리자 열쇠로 다른 장소까지 지우려 든다
// → 복구 종이의 값만으로 재해 훈련을 한다 → 아무것도 없는 새 컴퓨터에서 한 번 더 되살린다 → 따로 적어 둔 정답과 주문 내역을 견준다.
// 정답은 이 프로그램만 갖고 있고, 다 되살린 뒤에만 꺼낸다. 하나라도 다르면 0이 아닌 값으로 끝난다.
// -hand를 붙이면 준비만 하고 기다린다. 화면은 사람이 누른다.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/app"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgsrc"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgsum"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/fire"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform/local"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/s3/s3test"
)

var (
	noah   = flag.String("noah", "", "노아를 푼 폴더(bin/drc가 있는 곳)")
	pgBin  = flag.String("pg", "", "PostgreSQL의 프로그램 폴더(bin)")
	vgw    = flag.String("vgw", "", "versitygw의 경로")
	out    = flag.String("out", "", "보고서를 둘 새 폴더")
	rounds = flag.Int("n", 1, "몇 번 이어서 할까")
	orders = flag.Int("orders", 500000, "주문 건수")
	hand   = flag.Bool("hand", false, "준비만 하고 사람이 화면으로 한다")
)

const prefix = "noah/shop/"

// 줄마다 해시를 내어 번호 순서대로 다시 해시한다. 제품이 쓰는 셈과 다른 길이다. 시각은 보는 쪽의 시간대에 따라 글자가 달라지므로 숫자로 바꾼다.
const truthSQL = `select count(*)||'건 '||sum(amount)||'원 '||md5(string_agg(md5(concat_ws('|', id, customer, amount, item, extract(epoch from at))), '' order by id)) from orders`

func main() {
	flag.Parse()
	if *noah == "" || *pgBin == "" || *vgw == "" || *out == "" {
		flag.Usage()
		os.Exit(2)
	}
	if err := os.Mkdir(*out, 0o700); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	for n := 1; n <= *rounds; n++ {
		fmt.Printf("\n━━ %d번째 / %d ━━\n", n, *rounds)
		if err := round(context.Background(), n); err != nil {
			fmt.Printf("실패: %v\n", err)
			os.Exit(1)
		}
	}
	fmt.Printf("\n%d번 이어서 성공했습니다.\n", *rounds)
}

type stage struct {
	dir, home string
	agent     *exec.Cmd
	store     *s3test.Server
	h         *http.Client
	paper     typed
	clean     []func()
}

type typed struct{ id, one, two, endpoint, bucket, prefix, region, access, secret string }

func (s *stage) later(f func()) { s.clean = append(s.clean, f) }

func round(ctx context.Context, n int) (err error) {
	root, err := os.MkdirTemp("", "demo-")
	if err != nil {
		return err
	}
	s := &stage{dir: root, home: filepath.Join(root, "사무실 서버")}
	defer func() {
		for i := len(s.clean) - 1; i >= 0; i-- {
			s.clean[i]()
		}
		_ = exec.Command("chmod", "-R", "u+w", root).Run()
		if e := os.RemoveAll(root); err == nil {
			err = e
		}
	}()
	t0 := time.Now()
	truth, err := s.prepare(ctx)
	if err != nil {
		return fmt.Errorf("준비: %w", err)
	}
	fmt.Printf("준비 %s (시연 시간에 넣지 않음)\n", core.Span(time.Since(t0)))
	if *hand {
		fmt.Println("엔터를 누르면 재해가 납니다.")
		wait()
	}

	// ── 여기부터 5분
	t0 = time.Now()
	step := func(f string, a ...any) { fmt.Printf("%5.1f초  %s\n", time.Since(t0).Seconds(), fmt.Sprintf(f, a...)) }
	before, err := s.answer(ctx)
	if err != nil {
		return err
	}
	step("첫 화면: 사무실이 사라져도 살릴 수 있나? → %s", before.Word)
	if before.Color == "green" {
		return errors.New("되살려 본 적이 없는데 초록이다")
	}
	since := time.Now()
	if err := s.sql(ctx, "shop", "drop table orders cascade"); err != nil {
		return err
	}
	pg := filepath.Join(root, "pg")
	if err := s.run(ctx, *pgBin+"/pg_ctl", "-D", filepath.Join(pg, "data"), "-m", "immediate", "-w", "stop"); err != nil {
		return err
	}
	if err := os.RemoveAll(filepath.Join(pg, "data")); err != nil {
		return err
	}
	step("주문 표를 지우고 DB 서버를 없앴습니다")
	office := filepath.Join(root, "사무실 디스크")
	wipe := os.RemoveAll(filepath.Join(office, "노아"))
	for n := 0; wipe != nil && n < 50; n++ { // 지우는 사이에 일정표의 백업이 파일을 더 쓸 수 있다. 지우려는 사람은 없어질 때까지 지운다
		time.Sleep(100 * time.Millisecond)
		wipe = os.RemoveAll(filepath.Join(office, "노아"))
	}
	if err := wipe; err != nil {
		return err
	}
	step("사무실의 사본을 모두 지웠습니다")
	// 노아는 디스크를 뺀 것과 사본이 지워진 것을 가리지 못해, 저절로는 "닿지 않음"(노랑)부터 말한다. 사고가 나면 누구나 하듯 사무실 사본부터 되살려 본다
	if _, err := s.say(ctx, nil, filepath.Join(*noah, "bin", "drc"), "drill"); err == nil {
		return errors.New("지운 사무실 사본이 되살아난다")
	}
	if err := s.officeIsRed(ctx); err != nil {
		return err
	}
	step("사무실 사본을 되살려 봤지만 되지 않습니다. 빨강")
	gone, refused, err := s.store.Erase(prefix)
	if err != nil {
		return err
	}
	step("관리자 열쇠로 다른 장소를 완전히 지우려 했습니다: 지워짐 %d개, 거절됨 %d개", gone, refused)
	if gone > 0 || refused == 0 {
		return errors.New("잠긴 저장소가 아니다")
	}
	hidden, err := s.store.Attack(prefix)
	if err != nil {
		return err
	}
	step("그래서 %d개를 쓰레기로 덮거나 숨겼습니다", hidden)
	if *hand {
		fmt.Println("이제 화면의 \"재해 훈련\"에서 이어 가세요. 다 하면 엔터를 누르세요.")
		wait()
		return nil
	}

	if err := s.exercise(ctx, n, since, step); err != nil {
		return err
	}
	after, err := s.answer(ctx)
	if err != nil {
		return err
	}
	step("첫 화면: 사무실이 사라져도 살릴 수 있나? → %s", after.Word)
	if after.Color != "green" {
		return fmt.Errorf("답이 초록이 아니다: %v", after.Reasons)
	}
	if err := s.officeIsRed(ctx); err != nil {
		return err
	}
	step("사무실 사본은 여전히 빨강입니다")
	if d := time.Since(t0); d > 5*time.Minute {
		return fmt.Errorf("시연이 5분을 넘겼다(%s)", core.Span(d))
	}

	// ── 새 컴퓨터. 노아가 다시 도는 컴퓨터가 아니라, 새로 받은 묶음과 종이뿐이다
	t1 := time.Now()
	got, err := s.newPC(ctx, n)
	if err != nil {
		return err
	}
	fmt.Printf("새 컴퓨터에서 종이만으로: 처음부터 끝까지 %s\n", core.Span(time.Since(t1)))
	fmt.Printf("  정답: %s\n  결과: %s\n", truth, got)
	if got != truth {
		return errors.New("주문 내역이 정답과 다르다")
	}
	fmt.Println("  주문 내역이 정답과 같습니다")
	return nil
}

func wait() { _, _ = bufio.NewReader(os.Stdin).ReadString('\n') }

func (s *stage) run(ctx context.Context, name string, args ...string) error {
	_, err := s.say(ctx, nil, name, args...)
	return err
}

func (s *stage) say(ctx context.Context, in io.Reader, name string, args ...string) (string, error) {
	x := exec.CommandContext(ctx, name, args...)
	x.Env, x.Stdin = s.env(), in
	b, err := x.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%s %s: %w\n%s", filepath.Base(name), args[0], err, b)
	}
	return string(b), nil
}

func (s *stage) env() []string {
	return []string{"HOME=" + s.home, "PATH=/usr/bin:/bin", "LC_ALL=C.UTF-8"}
}

func (s *stage) db(ctx context.Context, name string) (*pgsum.Conn, error) {
	return pgsum.Dial(ctx, pgsum.Addr{Host: filepath.Join(s.dir, "pg"), Port: 5432, User: "postgres", Password: "root-pw", DB: name})
}

func (s *stage) sql(ctx context.Context, db string, qs ...string) error {
	c, err := s.db(ctx, db)
	if err != nil {
		return err
	}
	defer c.Close()
	for _, q := range append([]string{"set search_path=public"}, qs...) {
		if err := c.Exec(ctx, q); err != nil {
			return fmt.Errorf("%w\n%s", err, q)
		}
	}
	return nil
}

func (s *stage) prepare(ctx context.Context) (truth string, err error) {
	pg, drc := filepath.Join(s.dir, "pg"), filepath.Join(*noah, "bin", "drc")
	for _, d := range []string{pg, s.home, filepath.Join(s.dir, "사무실 디스크"), filepath.Join(s.dir, "store")} {
		if err = os.Mkdir(d, 0o700); err != nil {
			return
		}
	}
	if err = os.WriteFile(pg+"/pw", []byte("root-pw"), 0o600); err != nil {
		return
	}
	if err = s.run(ctx, *pgBin+"/initdb", "-D", pg+"/data", "-U", "postgres", "-A", "scram-sha-256", "--pwfile", pg+"/pw", "--locale=C.UTF-8", "-E", "UTF8"); err != nil {
		return
	}
	if err = os.WriteFile(pg+"/data/postgresql.auto.conf", []byte("listen_addresses=''\nunix_socket_directories='"+pg+"'\nmax_slot_wal_keep_size='4GB'\n"), 0o600); err != nil {
		return
	}
	if err = s.run(ctx, *pgBin+"/pg_ctl", "-D", pg+"/data", "-l", pg+"/log", "-w", "start"); err != nil {
		return
	}
	s.later(func() {
		_ = s.run(context.Background(), *pgBin+"/pg_ctl", "-D", pg+"/data", "-m", "immediate", "-w", "stop")
	})
	if err = s.sql(ctx, "postgres", pgsrc.Account("backup-pw", 0)); err != nil {
		return
	}
	if err = s.sql(ctx, "postgres", "create database shop template template0"); err != nil {
		return
	}
	qs := []string{`create table orders(id bigserial primary key, customer int not null, amount int not null, item text not null, at timestamptz not null)`,
		fmt.Sprintf(`insert into orders(customer, amount, item, at) select (random()*30000)::int, (random()*900)::int*100+100, md5(random()::text), now()-random()*interval '365 days' from generate_series(1,%d)`, *orders)}
	for i := 1; i <= 41; i++ { // 가게의 나머지 표
		qs = append(qs, fmt.Sprintf(`create table shop_%02d(id int primary key, name text, value numeric)`, i), fmt.Sprintf(`insert into shop_%02d select i, md5(random()::text), random()*1000 from generate_series(1,%d) i`, i, 20+i*7))
	}
	if err = s.sql(ctx, "shop", qs...); err != nil {
		return
	}

	st, stop, err := s3test.Start(*vgw, filepath.Join(s.dir, "store"), 30, prefix)
	if err != nil {
		return "", err
	}
	s.store = st
	s.later(stop)

	logf, err := os.Create(filepath.Join(s.dir, "agent.log"))
	if err != nil {
		return "", err
	}
	s.agent = exec.Command(drc, "agent")
	s.agent.Env, s.agent.Stdout, s.agent.Stderr = s.env(), logf, logf
	s.agent.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err = s.agent.Start(); err != nil {
		return
	}
	s.later(func() { _ = s.agent.Process.Signal(syscall.SIGTERM); _ = s.agent.Wait(); _ = logf.Close() })
	p, state := local.New(""), filepath.Join(s.home, ".local", "share", "drc")
	s.h = &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return p.DialLocal(ctx, state) }}}
	for i := 0; ; i++ {
		if _, err = s.state(ctx); err == nil {
			break
		} else if i > 100 {
			return "", err
		}
		time.Sleep(100 * time.Millisecond)
	}
	far := strings.Join([]string{"http://" + st.Endpoint, "us-east-1", st.Bucket, prefix, st.Up.Access, st.Up.Secret, st.Read.Access, st.Read.Secret, st.Lock.Access, st.Lock.Secret, st.Clean.Access, st.Clean.Secret}, "\n") + "\n"
	for _, c := range []struct {
		in   string
		args []string
	}{{"", []string{"keep", filepath.Join(s.dir, "사무실 디스크", "노아")}}, {"backup-pw\n", []string{"add-db", pg, "5432", "drc_backup", "--pg", *pgBin}}, {far, []string{"far"}}} {
		if _, err = s.say(ctx, strings.NewReader(c.in), drc, c.args...); err != nil {
			return
		}
	}
	x, err := s.state(ctx)
	if err != nil {
		return "", err
	}
	it := x.Target.Items[0]
	if err = s.post(ctx, "/api/item", map[string]any{"id": it.ID, "name": "쇼핑몰 DB", "scope": it.Scope, "goal": core.Goal{RPOMin: 60, RTOMin: 30}, "schedule": it.Schedule}, nil); err != nil {
		return
	}
	if _, err = s.say(ctx, nil, drc, "backup"); err != nil {
		return
	}
	if _, err = s.say(ctx, nil, drc, "far", "copy"); err != nil {
		return
	}
	at := filepath.Join(s.dir, "종이.html")
	if _, err = s.say(ctx, nil, drc, "paper", "--out", at); err != nil {
		return
	}
	b, err := os.ReadFile(at)
	if err != nil {
		return "", err
	}
	if s.paper, err = readPaper(string(b)); err != nil {
		return "", err
	}
	if err = s.confirm(ctx); err != nil {
		return "", fmt.Errorf("종이 확인: %w", err)
	}
	c, err := s.db(ctx, "shop")
	if err != nil {
		return "", err
	}
	defer c.Close()
	if err = c.Exec(ctx, "set search_path=public"); err != nil {
		return "", err
	}
	if truth, err = c.One(ctx, truthSQL); err != nil {
		return "", err
	}
	time.Sleep(1500 * time.Millisecond) // 저장소의 시계는 초까지만 센다. 공격과 마지막 복사가 같은 초에 들지 않게 한다
	if *hand {
		fmt.Println("복구 종이:", at)
		u, err := s.say(ctx, nil, drc, "ui")
		if err != nil {
			return "", err
		}
		fmt.Println(strings.TrimSpace(u))
	}
	return truth, nil
}

var tags = regexp.MustCompile(`<[^>]*>`)

// readPaper 는 사람이 종이에서 읽는 것만 읽는다.
func readPaper(page string) (t typed, err error) {
	page = strings.ReplaceAll(html.UnescapeString(page), "\u00a0", " ")
	for _, x := range []struct {
		to *string
		re string
		on bool // 빈칸을 뺀다
	}{{&t.id, `종이 번호 <code>\w*(\w{4})</code>`, false}, {&t.one, `1줄(.*?)</div>`, false}, {&t.two, `2줄(.*?)</div>`, false},
		{&t.endpoint, `<th>주소</th><td>([^ <]+)`, true}, {&t.bucket, `<th>버킷</th><td>(.*?)</td>`, true}, {&t.prefix, `<th>앞에 붙는 이름</th><td>(.*?)</td>`, true}, {&t.region, `<th>지역</th><td>(.*?)</td>`, true},
		{&t.access, `<th>열쇠 이름</th><td><code>(.*?)</code>`, true}, {&t.secret, `<th>열쇠 비밀값</th><td><code>(.*?)</code>`, true}} {
		m := regexp.MustCompile(x.re).FindStringSubmatch(page)
		if m == nil {
			return t, fmt.Errorf("종이에서 %s을 못 읽었다", x.re)
		}
		*x.to = strings.TrimSpace(tags.ReplaceAllString(m[1], ""))
		if x.on {
			*x.to = strings.ReplaceAll(*x.to, " ", "")
		}
	}
	return t, nil
}

func (s *stage) confirm(ctx context.Context) error {
	var ask [2]int
	if err := s.post(ctx, "/api/paper/ask", nil, &ask); err != nil {
		return err
	}
	var g []string
	for _, l := range []string{s.paper.one, s.paper.two} {
		g = append(g, strings.Fields(l)[:4]...)
	}
	if err := s.post(ctx, "/api/paper/confirm", map[string]string{"first": g[ask[0]], "second": g[ask[1]], "id": s.paper.id}, nil); err != nil {
		return err
	}
	return s.post(ctx, "/api/paper/open", map[string]string{"id": s.paper.id, "password": s.paper.one + " " + s.paper.two, "access": s.paper.access, "secret": s.paper.secret}, nil)
}

func (s *stage) call(ctx context.Context, method, path string, in, to any) error {
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	q, err := http.NewRequestWithContext(ctx, method, "http://drc"+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	r, err := s.h.Do(q)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if b, err = io.ReadAll(r.Body); err != nil {
		return err
	}
	if r.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", path, b)
	}
	if to == nil {
		return nil
	}
	return json.Unmarshal(b, to)
}

func (s *stage) post(ctx context.Context, path string, in, to any) error {
	return s.call(ctx, http.MethodPost, path, in, to)
}

func (s *stage) state(ctx context.Context) (x app.State, err error) {
	return x, s.call(ctx, http.MethodGet, "/api/state", nil, &x)
}

func (s *stage) answer(ctx context.Context) (core.Answer, error) {
	x, err := s.state(ctx)
	return x.Verdict.Answer, err
}

func (s *stage) officeIsRed(ctx context.Context) error {
	x, err := s.state(ctx)
	if err != nil {
		return err
	}
	for _, c := range x.Verdict.Cells {
		if c.Place == core.PlaceOffice && c.State == core.Fail {
			return nil
		}
	}
	return fmt.Errorf("지워진 사무실 사본이 빨강이 아니다: %+v", x.Verdict.Cells)
}

// exercise 는 사람이 화면에서 하는 일을 같은 순서로 부탁한다. 보고서도 여기서 나온다.
func (s *stage) exercise(ctx context.Context, n int, since time.Time, step func(string, ...any)) error {
	var id struct{ ID string }
	if err := s.post(ctx, "/api/exercise/start", map[string]any{"since": since}, &id); err != nil {
		return err
	}
	if err := s.post(ctx, "/api/exercise/open", map[string]string{"id": s.paper.id, "password": s.paper.one + " " + s.paper.two, "access": s.paper.access, "secret": s.paper.secret}, nil); err != nil {
		return err
	}
	x, err := s.state(ctx)
	if err != nil {
		return err
	}
	if x.Exercise == nil || len(x.Exercise.Hints) == 0 {
		return errors.New("누가 건드렸는데 노아가 말하지 않는다")
	}
	step("복구 종이로 열었습니다. 노아: %s", x.Exercise.Hints[0].Why)
	var h struct{ Hash string }
	if err := s.post(ctx, "/api/exercise/choose", map[string]any{"at": x.Exercise.Choice.At}, &h); err != nil {
		return err
	}
	if err := s.post(ctx, "/api/exercise/approve", map[string]string{"hash": h.Hash}, nil); err != nil {
		return err
	}
	step("공격 전의 모습(%s)으로 되살리기를 승인했습니다", core.Stamp(x.Exercise.Choice.At))
	for {
		if x, err = s.state(ctx); err != nil {
			return err
		}
		if x.Exercise == nil {
			break
		}
		for i, l := range x.Exercise.Steps {
			if p := x.Exercise.Plan.Steps[i]; l.State == "failed" {
				return fmt.Errorf("%s: %s", p.Title, l.Note)
			} else if l.State == "doing" && p.Action == core.ActPerson {
				step("%s", p.Title)
				if err := s.post(ctx, "/api/exercise/step", map[string]string{"step": p.ID, "do": "done", "note": "시연 프로그램이 넘김. 사람이 본 것이 아님"}, nil); err != nil {
					return err
				}
				break
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
	var past []app.PastExercise
	if err := s.call(ctx, http.MethodGet, "/api/exercises", nil, &past); err != nil {
		return err
	}
	if len(past) == 0 || past[0].ID != id.ID || past[0].Result != core.ResOK || !past[0].Sealed {
		return fmt.Errorf("훈련이 성공으로 끝나지 않았다: %+v", past)
	}
	step("%s", past[0].Headline)
	var r struct{ HTML, CSV string }
	if err := s.call(ctx, http.MethodGet, "/api/exercise/report?id="+id.ID, nil, &r); err != nil {
		return err
	}
	return errors.Join(os.WriteFile(filepath.Join(*out, fmt.Sprintf("훈련-%d.html", n)), []byte(r.HTML), 0o600), os.WriteFile(filepath.Join(*out, fmt.Sprintf("훈련-%d.csv", n)), []byte(r.CSV), 0o600))
}

// newPC 는 노아의 묶음과 종이, 새로 깐 PostgreSQL만 있는 컴퓨터에서 되살린다. 옛것이 정말 안 보이는지는 fire가 먼저 본다.
func (s *stage) newPC(ctx context.Context, n int) (string, error) {
	desk := filepath.Join(s.dir, "새 컴퓨터")
	if err := os.Mkdir(desk, 0o700); err != nil {
		return "", err
	}
	if err := os.CopyFS(filepath.Join(desk, "noah"), os.DirFS(filepath.Join(*noah, "bin"))); err != nil {
		return "", err
	}
	real, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	state := filepath.Join(s.home, ".local", "share", "drc")
	pc := fire.NewPC{Desk: desk, PG: filepath.Dir(*pgBin), Gone: []string{real, s.home, state, filepath.Join(state, "ledger.jsonl"), filepath.Join(s.dir, "사무실 디스크"), filepath.Join(s.dir, "종이.html"), s.store.Dir, *noah}}
	p := s.paper
	in := strings.Join([]string{p.endpoint, p.bucket, p.prefix, p.region, p.access, p.secret, p.one, p.two}, "\n") + "\n"
	var said bytes.Buffer
	if err := pc.Run(ctx, strings.NewReader(in), &said, "./noah/drc", "rescue", "--into", fire.Home+"/되살림", "--pg", fire.PGBin, "--report", fire.Home+"/보고서.html"); err != nil {
		return "", fmt.Errorf("%w\n%s", err, said.String())
	}
	b, err := os.ReadFile(filepath.Join(desk, "보고서.html"))
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(*out, fmt.Sprintf("새 컴퓨터-%d.html", n)), b, 0o600); err != nil {
		return "", err
	}
	found, _ := filepath.Glob(filepath.Join(desk, "되살림", "*", "data"))
	if len(found) != 1 {
		return "", fmt.Errorf("되살린 DB가 %d개다\n%s", len(found), said.String())
	}
	ctl := func(a ...string) error {
		return s.run(ctx, *pgBin+"/pg_ctl", append([]string{"-D", found[0]}, a...)...)
	}
	if err := ctl("-l", filepath.Join(desk, "db.log"), "-w", "start"); err != nil {
		return "", err
	}
	defer func() { _ = ctl("-m", "fast", "-w", "stop") }()
	c, err := pgsum.Dial(ctx, pgsum.Addr{Host: "/tmp", Port: 5433, User: "postgres", DB: "shop"})
	if err != nil {
		return "", err
	}
	defer c.Close()
	if err := c.Exec(ctx, "set search_path=public"); err != nil {
		return "", err
	}
	return c.One(ctx, truthSQL)
}
