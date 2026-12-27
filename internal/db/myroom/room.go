// Package myroom 은 되살린 MariaDB와 MySQL을 떼어 놓은 자리에서 켠다. 주소를 받는 칸이 없다. 스스로 만든 소켓으로만 접속한다.
package myroom

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/mylog"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/mysum"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/proc"
)

// Room 은 되살린 폴더 하나다.
type Room struct {
	Bin, Tool string // 프로그램 폴더와 백업 도구의 폴더
	Root      string // 전체 사본을 푼 폴더. data와 conf가 들어 있다
	Logs      string // 변경 기록을 푼 폴더
	Fast      bool   // 시험이면 디스크에 꼭 쓰지 않아도 된다. 진짜 되살리기에서는 끈다
	Srv       core.DBServer
	Log       core.LogHead

	p    Programs
	run  string // 소켓과 기록이 있는 짧은 경로의 폴더
	user string
	pass string
	at   mylog.Pos // 여기까지 돌렸다
	x    *exec.Cmd
	done chan struct{}
	feed *feeder
}

func (r *Room) maria() bool  { return r.Srv.Kind == "mariadb" }
func (r *Room) data() string { return filepath.Join(r.Root, DataDir) }

// Prepare 는 되살린 폴더를 켤 수 있게 다듬는다. 뜨는 동안 바뀐 것을 백업 도구가 맞춘다.
func (r *Room) Prepare(ctx context.Context) (err error) {
	if r.p, err = Look(ctx, r.Srv.Kind, r.Srv.Major, r.Bin, r.Tool); err != nil {
		return fmt.Errorf("%w: %v", ErrStart, err)
	}
	if err = Verify(r.Root); err != nil {
		return err
	}
	if r.at, err = StartPos(r.data()); err != nil {
		return engine.Detail(engine.ErrCorrupt, err.Error())
	}
	if r.run, err = os.MkdirTemp("", "drc-"); err != nil { // 소켓의 경로는 107바이트까지다
		return err
	}
	x, err := proc.Run(ctx, proc.Cmd{Path: r.p.Backup, Args: []string{"--no-defaults", "--prepare", "--use-memory=256M", "--target-dir=" + r.data()}, Env: env(r.p.Backup), Dir: r.data()})
	if err != nil {
		return err
	}
	if x.Code != 0 || !strings.Contains(x.Stderr, "completed OK!") {
		return fmt.Errorf("%w: 백업 도구가 사본을 맞추지 못했습니다\n%s", ErrStart, tail(x.Stderr))
	}
	// 도구가 함께 뜬 옛 변경 기록과, 운영에서 정해 둔 설정은 쓰지 않는다
	l, err := os.ReadDir(r.data())
	if err != nil {
		return err
	}
	for _, e := range l {
		if n := e.Name(); mylog.Number(n) > 0 && !strings.HasPrefix(n, "aria_log.") || strings.HasSuffix(n, ".index") || n == "mysqld-auto.cnf" || n == "auto.cnf" {
			if err := os.Remove(filepath.Join(r.data(), n)); err != nil {
				return err
			}
		}
	}
	r.user, r.pass = mysum.Guest+strings.ToLower(rand.Text()[:8]), "Aa1!"+rand.Text()
	return Inside(r.Root)
}

func tail(s string) string { return s[max(0, len(s)-3000):] }

var plain = regexp.MustCompile(`^[A-Za-z0-9_.:;,+/ -]{0,1000}$`)

// carried 는 원본에서 그대로 가져오는 설정이다. 저장소에서 온 글이므로 정해 둔 이름과 글자만 받는다.
var carried = []string{"innodb_page_size", "innodb_data_file_path", "innodb_undo_tablespaces", "lower_case_table_names", "character_set_server", "collation_server",
	"default_storage_engine", "explicit_defaults_for_timestamp", "innodb_default_row_format", "innodb_strict_mode", "sql_mode", "time_zone"}

func settings(srv core.DBServer) (out [][2]string, err error) {
	for _, k := range carried {
		v, ok := srv.Settings[k]
		if !ok || k == "innodb_undo_tablespaces" && srv.Kind != "mariadb" {
			continue
		}
		if !plain.MatchString(v) || k == "innodb_data_file_path" && strings.Contains(v, "/") {
			return nil, fmt.Errorf("%w: 설정 %s의 값이 이상합니다", ErrUnsafe, k)
		}
		if k == "time_zone" {
			if k = "default_time_zone"; v == "SYSTEM" {
				continue
			}
		}
		out = append(out, [2]string{k, v})
	}
	return
}

var zone = regexp.MustCompile(`^[A-Za-z0-9_+/<>:-]{1,64}$`)

// Zone 은 원본 서버가 "이 컴퓨터의 시간대"라고 부르던 것이다. 명령으로 적힌 기록에 지금 시각(NOW)이 있으면 같은 시간대여야 같은 값이 된다.
func Zone(srv core.DBServer) string {
	if z := srv.Settings["zone"]; zone.MatchString(z) && !strings.Contains(z, "..") {
		return z
	}
	return "UTC"
}

// Boot 는 DB를 켜고 들어갈 때까지 기다린다. 원본의 설정 파일은 하나도 쓰지 않는다: 밖에 접속하거나 다른 곳에 쓸 수 있다.
func (r *Room) Boot(ctx context.Context) error {
	base := filepath.Dir(filepath.Dir(r.p.Server))
	tmp := filepath.Join(r.run, "tmp")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return err
	}
	args := []string{"--no-defaults", "--basedir=" + base, "--datadir=" + r.data(), "--socket=" + r.sock(), "--pid-file=" + filepath.Join(r.run, "pid"), "--log-error=" + filepath.Join(r.run, "log"),
		"--init-file=" + filepath.Join(r.run, "init.sql"), "--tmpdir=" + tmp, "--secure-file-priv=" + tmp, "--skip-networking", "--event-scheduler=OFF", "--local-infile=1", "--max-allowed-packet=1G", "--innodb-buffer-pool-size=256M"}
	if r.maria() {
		args = append(args, "--skip-log-bin", "--skip-slave-start", "--loose-wsrep-on=OFF", keepHistory)
	} else {
		args = append(args, "--disable-log-bin", "--skip-replica-start", "--mysqlx=OFF", "--persisted-globals-load=OFF", "--performance-schema=OFF")
	}
	if r.Fast {
		args = append(args, "--innodb-flush-log-at-trx-commit=0", "--innodb-doublewrite=OFF")
	}
	set, err := settings(r.Srv)
	if err != nil {
		return err
	}
	for _, kv := range set {
		args = append(args, "--"+kv[0]+"="+kv[1])
	}
	me := mysum.Text(r.user) + "@'localhost'"
	init := "CREATE USER IF NOT EXISTS " + me + " IDENTIFIED BY " + mysum.Text(r.pass) + ";\nGRANT ALL PRIVILEGES ON *.* TO " + me + " WITH GRANT OPTION;\n"
	if err := os.WriteFile(filepath.Join(r.run, "init.sql"), []byte(init), 0o600); err != nil {
		return err
	}
	log := filepath.Join(r.run, "log")
	_ = os.Remove(log)
	server := r.p.Server
	if strings.HasPrefix(server, "/usr/sbin/") { // 배포판의 AppArmor 규칙은 경로로 정해져 있어, 이 자리의 서버는 우리 폴더를 열지 못한다. 베낀 것에는 그 규칙이 걸리지 않는다
		if err := copyFile(server, filepath.Join(r.run, "server")); err != nil {
			return err
		}
		server = filepath.Join(r.run, "server")
	}
	f, err := os.OpenFile(filepath.Join(r.run, "out"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	x := exec.Command(server, args...)
	x.Env = append(slices.DeleteFunc(env(r.p.Server), func(s string) bool { return strings.HasPrefix(s, "TZ=") }), "TZ="+Zone(r.Srv))
	x.Dir, x.Stdout, x.Stderr = r.run, f, f
	die(x)
	if r.done, err = start(x); err != nil {
		return fmt.Errorf("%w: %v", ErrStart, err)
	}
	r.x = x
	for denied := 0; ; {
		select {
		case <-ctx.Done():
			r.Stop()
			return ctx.Err()
		case <-r.done:
			r.x = nil
			b, _ := os.ReadFile(log)
			o, _ := os.ReadFile(filepath.Join(r.run, "out"))
			return fmt.Errorf("%w\n%s", ErrStart, tail(string(o)+string(b)))
		case <-time.After(100 * time.Millisecond):
		}
		c, err := r.Dial(ctx)
		if err == nil {
			c.Close()
			break
		}
		if mysum.Code(err) != 0 {
			if denied++; denied > 100 {
				r.Stop()
				return fmt.Errorf("%w: 되살린 DB에 들어가지 못했습니다(%v)", ErrStart, err)
			}
		}
	}
	r.feed, err = r.newFeeder()
	return err
}

// start 는 부모 스레드가 죽으면 함께 죽게 묶으므로, 끝날 때까지 그 스레드를 놓지 않는다.
func start(x *exec.Cmd) (done chan struct{}, err error) {
	up := make(chan error, 1)
	done = make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(done)
		err := x.Start()
		if up <- err; err == nil {
			_ = x.Wait()
		}
	}()
	return done, <-up
}

func copyFile(from, to string) error {
	r, err := os.Open(from)
	if err != nil {
		return err
	}
	defer r.Close()
	w, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o700)
	if err != nil {
		return err
	}
	_, err = io.Copy(w, r)
	return errors.Join(err, w.Close())
}

// keepHistory 가 없으면 지난 줄을 남기는 표(SYSTEM VERSIONING)의 구조를 바꾼 기록에서 막힌다. 운영에서 이미 된 일을 다시 하는 것이다.
const keepHistory = "--loose-system-versioning-alter-history=KEEP"

func (r *Room) sock() string { return filepath.Join(r.run, "s") }

// Dial 은 켜져 있는 DB에 붙는다.
func (r *Room) Dial(ctx context.Context) (*mysum.Conn, error) {
	c, err := mysum.Dial(ctx, mysum.Addr{Host: r.sock(), User: r.user, Password: r.pass})
	if err != nil {
		return nil, err
	}
	if err := mysum.Fix(ctx, c); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// feeder 는 변경 기록을 받아 넣는 연결 하나다. 끝까지 같은 연결이어야 한다: 임시 표처럼 연결에 묶인 것이 기준점의 앞뒤로 이어진다.
type feeder struct {
	in   io.WriteCloser
	out  *bufio.Reader
	x    *exec.Cmd
	done chan struct{}
	mu   sync.Mutex
	said []byte
	n    int
}

type said struct{ f *feeder }

func (s said) Write(p []byte) (int, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	s.f.said = append(s.f.said, p...)
	s.f.said = s.f.said[max(0, len(s.f.said)-8000):]
	return len(p), nil
}

func (f *feeder) why() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return string(f.said)
}

func (r *Room) newFeeder() (*feeder, error) {
	x := exec.Command(r.p.Client, "--no-defaults", "--binary-mode", "--batch", "--skip-column-names", "--unbuffered", "--local-infile=1", "--max-allowed-packet=1G", "--default-character-set=utf8mb4",
		"--socket="+r.sock(), "--user="+r.user)
	x.Env = append(env(r.p.Client), "MYSQL_PWD="+r.pass)
	x.Dir = r.run
	die(x)
	f := &feeder{x: x}
	x.Stderr = said{f}
	in, err := x.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := x.StdoutPipe()
	if err != nil {
		return nil, err
	}
	f.in, f.out = in, bufio.NewReader(out)
	f.done, err = start(x)
	return f, err
}

// sync 는 지금까지 넣은 것이 모두 돌았는지 확인한다. 가운데에 틀린 것이 있으면 클라이언트가 거기서 멈추므로 답이 오지 않는다.
func (f *feeder) sync() error {
	f.n++
	want := "drc-" + rand.Text()
	if _, err := io.WriteString(f.in, "\nDELIMITER ;\nSELECT '"+want+"';\n"); err != nil {
		<-f.done
		return errors.New(f.why())
	}
	for {
		l, err := f.out.ReadString('\n')
		if strings.TrimRight(l, "\n") == want {
			return nil
		}
		if err != nil {
			<-f.done
			return errors.New(f.why())
		}
	}
}

// Check 는 담긴 변경 기록이 첫 자리부터 끝까지 빠짐없이 이어지는지 돌리기 전에 읽어 본다. 끝난 작업의 수를 준다.
func (r *Room) Check() (txs int, statements int, err error) {
	end, err := mylog.ParsePos(r.Log.End)
	if err != nil {
		return 0, 0, engine.Detail(engine.ErrCorrupt, err.Error())
	}
	for n, size := range r.Log.Files {
		if mylog.Number(n) == 0 || mylog.Number(n) < mylog.Number(r.at.File) {
			continue
		}
		if st, e := os.Lstat(filepath.Join(r.Logs, n)); e != nil || st.Size() != size {
			return 0, 0, fmt.Errorf("%w\n변경 기록의 조각 %.80q이(가) 없거나 담을 때와 크기가 다릅니다", ErrNotReached, n)
		}
	}
	err = mylog.Scan(r.Logs, r.at, end, func(t mylog.Tx) bool {
		if txs++; t.Changes {
			statements++
		}
		return true
	})
	if err != nil {
		return 0, 0, fmt.Errorf("%w\n%v", ErrNotReached, err)
	}
	return
}

// When 은 그 시각에 멈출 자리다. 그 시각까지 끝난 작업까지만 넣는다.
// mixed는 시각과 순서가 뒤섞인 작업, unsure는 그 시각까지 끝났는지 알 수 없는데 넣은 작업의 수다. 둘 다 0이어야 그 시각의 모습이라고 할 수 있다.
func (r *Room) When(at time.Time) (stop mylog.Pos, mixed, unsure int, err error) {
	if stop, err = mylog.ParsePos(r.Log.End); err != nil {
		return
	}
	seen, err := mylog.ReadSeen(r.Logs)
	if err != nil {
		return
	}
	found := false
	err = mylog.Scan(r.Logs, r.at, stop, func(t mylog.Tx) bool {
		fit := seen.Fit(t, at)
		if !found && fit == mylog.Out {
			found, stop = true, t.From
		}
		switch {
		case fit == mylog.Mixed, found && (fit == mylog.In || fit == mylog.Unsure):
			mixed++
		case fit == mylog.Unsure:
			unsure++
		}
		return true
	})
	if err != nil {
		err = fmt.Errorf("%w\n%v", ErrNotReached, err)
	}
	return
}

// End 는 담긴 끝이다.
func (r *Room) End() (mylog.Pos, error) { return mylog.ParsePos(r.Log.End) }

// Replay 는 변경 기록을 그 자리까지 이어 돌린다. 사람이 손으로 할 때와 같은 길이다: 서버의 도구가 푼 글을 서버의 클라이언트에 넣는다.
func (r *Room) Replay(ctx context.Context, to mylog.Pos) error {
	if to.Num() < r.at.Num() {
		return fmt.Errorf("%w\n%s까지 가야 하는데 전체 사본이 벌써 %s입니다", ErrNotReached, to, r.at)
	}
	if to == r.at {
		return nil
	}
	files, err := mylog.Whole(r.Logs, r.at.File, to.File)
	if err != nil {
		return fmt.Errorf("%w\n%v", ErrNotReached, err)
	}
	args := []string{"--no-defaults", "--local-load=" + filepath.Join(r.run, "tmp"), "--start-position=" + strconv.FormatInt(max(4, r.at.Off), 10), "--stop-position=" + strconv.FormatInt(to.Off, 10)}
	if !r.maria() {
		args = append(args, "--skip-gtids")
	}
	for _, f := range files {
		args = append(args, filepath.Join(r.Logs, f))
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	go func() { // 넣는 쪽이 틀린 것을 만나 멈추면 푸는 쪽도 멈춘다
		select {
		case <-r.feed.done:
			stop()
		case <-ctx.Done():
		}
	}()
	x, err := proc.Run(ctx, proc.Cmd{Path: r.p.Binlog, Args: args, Env: env(r.p.Binlog), Dir: r.run, Out: r.feed.in})
	select {
	case <-r.feed.done:
		return fmt.Errorf("%w\n변경 기록을 돌리다가 막혔습니다: %s", ErrNotReached, r.feed.why())
	default:
	}
	if err != nil {
		return err
	}
	if x.Code != 0 {
		return fmt.Errorf("%w\n변경 기록을 풀지 못했습니다: %s", ErrNotReached, tail(x.Stderr))
	}
	if err := r.feed.sync(); err != nil {
		return fmt.Errorf("%w\n변경 기록을 돌리다가 막혔습니다: %v", ErrNotReached, err)
	}
	r.at = to
	return nil
}

// Sum 은 켜져 있는 DB 하나를 모두 읽는다.
func (r *Room) Sum(ctx context.Context, db string) (d core.DBSum, err error) {
	c, err := r.Dial(ctx)
	if err != nil {
		return d, err
	}
	defer c.Close()
	d.Name = db
	if d.Schema, err = mysum.Schema(ctx, c, db); err != nil {
		return
	}
	if err = c.Exec(ctx, `start transaction with consistent snapshot, read only`); err != nil {
		return
	}
	d.Tables, err = mysum.Sum(ctx, c, db, nil, nil)
	return
}

// Databases 는 되살린 DB에 있는 것들이다.
func (r *Room) Databases(ctx context.Context) ([]string, error) {
	c, err := r.Dial(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	return mysum.Databases(ctx, c)
}

// Compare 는 기준점의 자리에 선 DB를 원본의 기록과 견줘 out에 더한다.
func (r *Room) Compare(ctx context.Context, m core.Mark, out *core.DBCompare) (rows int64, err error) {
	if r.at.String() != m.LSN {
		return 0, fmt.Errorf("%w\n%s에 서야 하는데 %s입니다", ErrNotReached, m.LSN, r.at)
	}
	have, err := r.Databases(ctx)
	if err != nil {
		return 0, err
	}
	for _, d := range m.DBs {
		got := core.DBSum{Name: d.Name}
		if slices.Contains(have, d.Name) { // 없으면 표가 모두 없는 것으로 견줘진다
			if got, err = r.Sum(ctx, d.Name); err != nil {
				return rows, fmt.Errorf("%s: %w", d.Name, err)
			}
		}
		for _, t := range got.Tables {
			rows += t.Rows
		}
		core.DiffDB(d, got, out)
	}
	return rows, nil
}

// Stop 은 켜 둔 DB를 끈다.
func (r *Room) Stop() {
	if r.feed != nil {
		_ = r.feed.in.Close()
		select {
		case <-r.feed.done:
		case <-time.After(5 * time.Second):
			_ = r.feed.x.Process.Kill()
			<-r.feed.done
		}
		r.feed = nil
	}
	if r.x == nil {
		return
	}
	_ = r.x.Process.Signal(syscall.SIGTERM)
	select {
	case <-r.done:
	case <-time.After(2 * time.Minute):
		_ = r.x.Process.Kill()
		<-r.done
	}
	r.x = nil
}

// Close 는 끄고 우리가 만든 짧은 폴더를 지운다. 되살린 자료는 그대로 둔다.
func (r *Room) Close() {
	if r.x != nil && !r.Fast { // 끝까지 못 간 자료도 사람에게 남는다. 우리가 만든 관리자 계정은 남기지 않는다
		ctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
		if c, err := r.Dial(ctx); err == nil {
			_ = c.Exec(ctx, "drop user "+mysum.Text(r.user)+"@'localhost'")
			c.Close()
		}
		stop()
	}
	r.Stop()
	if r.run != "" {
		_ = os.RemoveAll(r.run)
	}
}

// Leave 는 우리가 만든 계정을 지우고 끈다. 그 뒤로는 원본의 계정으로만 들어갈 수 있다.
func (r *Room) Leave(ctx context.Context) error {
	c, err := r.Dial(ctx)
	if err != nil {
		return err
	}
	err = c.Exec(ctx, "drop user "+mysum.Text(r.user)+"@'localhost'")
	c.Close()
	if err != nil {
		return err
	}
	r.Stop()
	return Inside(r.Root)
}

// Conf 는 사람이 되살린 DB를 켤 때 쓰는 작은 설정이다. 같은 컴퓨터에서 소켓으로만 들어올 수 있다. 밖에 여는 것은 사람이 확인하고 한다.
func Conf(srv core.DBServer, server, data string) (string, error) {
	common, err := Common(srv)
	if err != nil {
		return "", err
	}
	// 임시 폴더를 적지 않으면 /tmp다. MariaDB는 켜질 때 임시 폴더에 있는 #sql-temptable을 모두 지운다. 옆에서 도는 운영 DB의 것까지 지워져 그쪽의 질의가 실패한다
	return common + "basedir = " + filepath.Dir(filepath.Dir(server)) + "\ndatadir = " + data + "\nsocket = " + Socket(data) +
		"\nlog-error = " + filepath.Join(filepath.Dir(data), "db.log") + "\npid-file = " + filepath.Join(filepath.Dir(data), "db.pid") + "\ntmpdir = " + filepath.Join(filepath.Dir(data), TmpName) + "\n", nil
}

// TmpName 은 되살린 DB만 쓰는 임시 폴더다. 사본의 data 옆에 둔다.
const TmpName = "tmp"

// ConfName 은 전체 사본의 conf 폴더에 든, 켜는 데 꼭 필요한 설정이다. 노아 없이 종이만으로 켤 때 쓴다.
const ConfName = "noah.cnf"

// Common 은 자리(폴더, 소켓)를 뺀 설정이다.
func Common(srv core.DBServer) (string, error) {
	if srv.Kind != "mariadb" && srv.Kind != "mysql" { // 저장소에서 온 글이 설정 파일에 그대로 들어간다
		return "", fmt.Errorf("%w: 모르는 DB입니다", ErrUnsafe)
	}
	set, err := settings(srv)
	if err != nil {
		return "", err
	}
	off := "disable-log-bin\nskip-replica-start\nmysqlx = OFF\npersisted-globals-load = OFF"
	if srv.Kind == "mariadb" {
		off = "skip-log-bin\nskip-slave-start"
	}
	s := "# 노아가 되살린 DB의 설정입니다. 원본의 설정 값은 옆의 conf/settings.json에 있습니다.\n# 내용을 확인한 다음 필요한 것만 옮기세요.\n# kind=" + srv.Kind + "\n# zone=" + Zone(srv) + "\n[mysqld]\nskip-networking\nevent-scheduler = OFF\n" + off + "\nmax_allowed_packet = 1G\n"
	for _, kv := range set {
		s += kv[0] + " = \"" + kv[1] + "\"\n"
	}
	return s, nil
}

// Socket 은 사람이 켠 되살린 DB의 소켓이다. 되살린 폴더마다 다르다. 경로가 길 수 있어 /tmp에 둔다.
func Socket(data string) string {
	h := uint32(2166136261)
	for _, b := range []byte(data) {
		h = (h ^ uint32(b)) * 16777619
	}
	return fmt.Sprintf("/tmp/drc-%08x.sock", h)
}
