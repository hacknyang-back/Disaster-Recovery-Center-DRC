// Package pgroom 은 되살린 PostgreSQL을 떼어 놓은 자리에서 켠다. 주소를 받는 칸이 없다. 스스로 만든 소켓 폴더로만 접속한다.
package pgroom

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgsum"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/proc"
)

var (
	// ErrNotReached 는 부탁한 지점에 닿기 전에 변경 기록이 끝난 것이다.
	ErrNotReached = errors.New("부탁한 지점까지 되살아나지 않고 더 이른 곳에서 멈췄습니다")
	// ErrStart 는 되살린 DB가 켜지지 않은 것이다.
	ErrStart = errors.New("되살린 DB가 켜지지 않습니다")
	// ErrUnsafe 는 되살리다가 이 폴더 밖을 건드릴 수 있는 사본이다.
	ErrUnsafe = errors.New("되살리면 폴더 밖을 건드릴 수 있는 사본입니다")
)

// Verify 는 폴더의 파일이 하나도 빠지거나 바뀌지 않았는지, 켜는 데 필요한 변경 기록이 있는지 본다.
func Verify(ctx context.Context, bin, data string) error {
	r, err := proc.Run(ctx, proc.Cmd{Path: filepath.Join(bin, "pg_verifybackup"), Args: []string{"--quiet", "--exit-on-error", data}, Env: env(bin)})
	if err != nil {
		return err
	}
	if r.Code != 0 {
		return engine.Detail(engine.ErrCorrupt, r.Stderr)
	}
	return nil
}

// env 는 PostgreSQL 프로그램이 제 옆의 라이브러리를 찾게 한다. 칸 안에서는 깔릴 때와 다른 자리에 붙어 있을 수 있다.
func env(bin string) []string {
	return []string{"LC_ALL=C", "TZ=UTC", "PATH=/usr/bin:/bin", "HOME=/nonexistent", "PGPASSFILE=/dev/null", "LD_LIBRARY_PATH=" + filepath.Join(filepath.Dir(bin), "lib")}
}

// Room 은 되살린 폴더 하나다.
type Room struct {
	Bin  string // PostgreSQL 프로그램 폴더
	Root string // 전체 사본을 푼 폴더. data, ts, conf가 들어 있다
	WAL  string // 변경 기록을 푼 폴더. 없으면 비운다
	Fast bool   // 시험이면 디스크에 꼭 쓰지 않아도 된다. 진짜 되살리기에서는 끈다
	Srv  core.DBServer
	Log  core.LogHead

	run  string // 소켓과 우리 설정이 있는 짧은 경로의 폴더
	x    *exec.Cmd
	done chan struct{}
	err  error
}

func (r *Room) data() string { return filepath.Join(r.Root, "data") }

var number = regexp.MustCompile(`^[0-9]{1,10}$`)

// Prepare 는 되살린 폴더를 켤 수 있게 다듬는다. 원본의 설정은 하나도 쓰지 않는다: 변경 기록을 다른 곳에 보내거나 밖에 접속할 수 있다.
func (r *Room) Prepare(ctx context.Context) (err error) {
	v, err := os.ReadFile(filepath.Join(r.data(), "PG_VERSION"))
	if err != nil {
		return fmt.Errorf("%w: PG_VERSION이 없습니다", ErrStart)
	}
	if got := strings.TrimSpace(string(v)); got != strconv.Itoa(r.Srv.Major) {
		return fmt.Errorf("%w: 사본은 PostgreSQL %s인데 기록에는 %d라고 적혀 있습니다", ErrStart, got, r.Srv.Major)
	}
	if have, err := r.major(ctx); err != nil || have != r.Srv.Major {
		return fmt.Errorf("%w: PostgreSQL %d의 프로그램이 필요합니다(%s)", ErrStart, r.Srv.Major, r.Bin)
	}
	if r.run, err = os.MkdirTemp("", "drc-"); err != nil { // 소켓의 경로는 107바이트까지다
		return err
	}
	for _, n := range []string{"postmaster.pid", "standby.signal", "recovery.signal", "tablespace_map"} {
		if err := os.Remove(filepath.Join(r.data(), n)); err == nil && n == "tablespace_map" {
			return fmt.Errorf("%w: tablespace_map이 들어 있습니다", ErrUnsafe)
		}
	}
	// 표 공간은 이 폴더 안의 것으로 다시 잇는다. 옛 자리를 가리킨 채로 켜면 운영의 파일을 고친다
	links := filepath.Join(r.data(), "pg_tblspc")
	l, err := os.ReadDir(links)
	if err != nil {
		return err
	}
	for _, e := range l {
		p := filepath.Join(links, e.Name())
		in := filepath.Join(r.Root, "ts", e.Name())
		if !number.MatchString(e.Name()) || e.Type()&os.ModeSymlink == 0 {
			return fmt.Errorf("%w: 모르는 표 공간 %.40q", ErrUnsafe, e.Name())
		}
		if st, err := os.Lstat(in); err != nil || !st.IsDir() {
			return fmt.Errorf("%w: 표 공간 %s의 자료가 사본에 없습니다", ErrStart, e.Name())
		}
		if err := errors.Join(os.Remove(p), os.Symlink(filepath.Join("..", "..", "ts", e.Name()), p)); err != nil {
			return err
		}
	}
	if st, err := os.Lstat(filepath.Join(r.data(), "pg_wal")); err != nil || !st.IsDir() {
		return fmt.Errorf("%w: pg_wal이 폴더가 아닙니다", ErrUnsafe)
	}
	for _, n := range []string{"postgresql.conf", "postgresql.auto.conf", "pg_hba.conf", "pg_ident.conf"} {
		p := filepath.Join(r.data(), n)
		if st, err := os.Lstat(p); err == nil && st.Mode().IsRegular() && st.Size() > 0 {
			if err := os.Rename(p, p+".origin"); err != nil {
				return err
			}
		} else {
			_ = os.Remove(p)
		}
	}
	if r.WAL != "" {
		if err := r.wal(ctx); err != nil {
			return err
		}
	}
	return r.write("pg_hba.conf", "local all all trust\n")
}

// wal 은 받아 둔 변경 기록을 읽을 수 있게 둔다. 다 차지 않은 마지막 조각은 .partial을 떼야 읽힌다.
func (r *Room) wal(ctx context.Context) error {
	l, err := os.ReadDir(r.WAL)
	if err != nil {
		return err
	}
	var names []string
	for _, e := range l {
		n := e.Name()
		if !e.Type().IsRegular() {
			return fmt.Errorf("%w: 변경 기록 폴더에 보통 파일이 아닌 것이 있습니다", ErrUnsafe)
		}
		if p, ok := strings.CutSuffix(n, ".partial"); ok {
			if _, err := os.Lstat(filepath.Join(r.WAL, p)); err == nil {
				continue
			}
			if err := os.Rename(filepath.Join(r.WAL, n), filepath.Join(r.WAL, p)); err != nil {
				return err
			}
			n = p
		}
		if len(n) == 24 {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		return nil
	}
	// 전체를 뜬 뒤에 표 공간을 새로 만들었으면, 다시 돌릴 때 **원래 경로**에 폴더를 만든다. 운영의 자리일 수 있다
	slices.Sort(names)
	x, err := proc.Run(ctx, proc.Cmd{Path: filepath.Join(r.Bin, "pg_waldump"), Env: env(r.Bin), Args: []string{"--rmgr=Tablespace", filepath.Join(r.WAL, names[0]), filepath.Join(r.WAL, names[len(names)-1])}})
	if err != nil {
		return err
	}
	if strings.Contains(string(x.Stdout), "desc: CREATE") {
		return fmt.Errorf("%w: 전체를 뜬 뒤에 새 표 공간이 생겼습니다. 전체를 다시 떠야 합니다", ErrUnsafe)
	}
	return os.Symlink(r.WAL, filepath.Join(r.run, "w"))
}

func (r *Room) major(ctx context.Context) (int, error) {
	x, err := proc.Run(ctx, proc.Cmd{Path: filepath.Join(r.Bin, "postgres"), Args: []string{"--version"}, Env: env(r.Bin)})
	if err != nil {
		return 0, err
	}
	m := regexp.MustCompile(`\) ([0-9]+)`).FindSubmatch(x.Stdout)
	if m == nil {
		return 0, errors.New("버전을 읽지 못했습니다")
	}
	return strconv.Atoi(string(m[1]))
}

func (r *Room) write(name, text string) error {
	return os.WriteFile(filepath.Join(r.run, name), []byte(text), 0o600)
}

// quote 는 설정 파일에 적을 글이다. 저장소에서 온 이름이 줄을 바꿔 다른 설정을 적지 못하게 한다.
func quote(s string) string {
	s = strings.NewReplacer("\\", "\\\\", "\n", "", "\r", "", "\x00", "").Replace(s)
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// Goal 은 어디까지 되살릴지다. 하나만 적는다.
type Goal struct {
	Name string    // 이름표
	Time time.Time // 이 시각에 끝난 작업까지
	End  bool      // 전체 사본만으로. 변경 기록 없이
	Open bool      // 닿은 뒤에 쓸 수 있게 연다. 비교할 때는 닫아 둔다
}

// conf 는 우리의 작은 설정이다. 소켓으로만 접속하고, 스스로 벌이는 일을 모두 끈다.
func (r *Room) conf(g Goal) string {
	set := map[string]string{
		"listen_addresses": "", "unix_socket_directories": r.run, "port": "5432", "hba_file": filepath.Join(r.run, "pg_hba.conf"), "ident_file": "",
		"hot_standby": "on", "archive_mode": "off", "primary_conninfo": "", "shared_buffers": "128MB", "max_wal_size": "2GB",
		"autovacuum": "off", "dynamic_shared_memory_type": "mmap", "jit": "off", "logging_collector": "off", "log_destination": "stderr", "lc_messages": "C", "log_min_messages": "info",
		"max_logical_replication_workers": "0", "shared_preload_libraries": "", "ssl": "off", "restart_after_crash": "off",
	}
	if r.Fast {
		set["fsync"], set["full_page_writes"], set["synchronous_commit"] = "off", "off", "off"
	}
	if r.Srv.Major >= 17 {
		set["event_triggers"] = "off" // 접속할 때 저절로 도는 것이 있을 수 있다
	}
	for _, from := range []map[string]string{r.Srv.Settings, r.Log.Settings} {
		for k, v := range from {
			n, err := strconv.Atoi(v)
			old, _ := strconv.Atoi(set[k])
			if strings.HasPrefix(k, "max_") && err == nil && n >= old && n < 1<<20 && k != "max_wal_size" {
				set[k] = v
			}
		}
	}
	if !g.End {
		set["restore_command"] = "cp " + r.run + `/w/%f "%p"`
		if r.WAL == "" {
			set["restore_command"] = "false"
		}
		if set["recovery_target_action"] = "pause"; g.Open {
			set["recovery_target_action"] = "promote"
		}
		if g.Name != "" {
			set["recovery_target_name"] = g.Name
		} else {
			set["recovery_target_time"] = g.Time.UTC().Format("2006-01-02 15:04:05.999999+00")
		}
	}
	var out strings.Builder
	for _, k := range slices.Sorted(maps.Keys(set)) {
		out.WriteString(k + " = " + quote(set[k]) + "\n")
	}
	return out.String()
}

// Start 는 DB를 켜고 부탁한 지점에서 멈춘 것을 확인할 때까지 기다린다. 다시 부르면 이어서 더 간다.
func (r *Room) Start(ctx context.Context, g Goal) (*pgsum.Conn, error) {
	r.Stop()
	if err := r.write("postgresql.conf", r.conf(g)); err != nil {
		return nil, err
	}
	sig := filepath.Join(r.data(), "recovery.signal")
	if _ = os.Remove(sig); !g.End {
		if err := os.WriteFile(sig, nil, 0o600); err != nil {
			return nil, err
		}
	}
	log := filepath.Join(r.run, "log")
	_ = os.Remove(log)
	f, err := os.OpenFile(log, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	_ = os.Chmod(r.data(), 0o700)
	x := exec.Command(filepath.Join(r.Bin, "postgres"), "-D", r.data(), "-c", "config_file="+filepath.Join(r.run, "postgresql.conf"))
	x.Env = env(r.Bin)
	x.Dir, x.Stdout, x.Stderr = r.run, f, f
	die(x)
	up := make(chan error, 1)
	r.done, r.err = make(chan struct{}), nil
	go func() { // 부모 스레드가 죽으면 함께 죽게 묶으므로, 끝날 때까지 이 스레드를 놓지 않는다
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(r.done)
		err := x.Start()
		if up <- err; err == nil {
			r.err = x.Wait()
		}
	}()
	if err := <-up; err != nil {
		return nil, fmt.Errorf("%w: %v", ErrStart, err)
	}
	r.x = x
	for {
		select {
		case <-ctx.Done():
			r.Stop()
			return nil, ctx.Err()
		case <-r.done:
			return nil, r.why(log)
		case <-time.After(100 * time.Millisecond):
		}
		c, err := pgsum.Dial(ctx, pgsum.Addr{Host: r.run, Port: 5432, User: r.Srv.Admin, DB: "postgres"})
		if err != nil {
			if k := pgsum.State(err); k != "" && k != "57P03" { // 57P03은 아직 켜는 중
				r.Stop()
				return nil, fmt.Errorf("%w: 되살린 DB에 들어가지 못했습니다(%s)", ErrStart, k)
			}
			continue
		}
		s, err := c.One(ctx, `select case when not pg_is_in_recovery() then 'open' else pg_get_wal_replay_pause_state() end`)
		if err == nil && (s == "paused" && !g.Open && !g.End || s == "open" && (g.Open || g.End)) {
			return c, nil
		}
		c.Close()
		if err == nil && s == "open" {
			r.Stop()
			return nil, fmt.Errorf("%w: 멈춰야 할 DB가 열렸습니다", ErrStart)
		}
	}
}

// why 는 DB가 꺼진 까닭을 스스로 남긴 글에서 찾는다.
func (r *Room) why(log string) error {
	b, _ := os.ReadFile(log)
	b = b[max(0, len(b)-1<<16):]
	tail := string(b[max(0, len(b)-3000):])
	switch {
	case bytes.Contains(b, []byte("recovery ended before configured recovery target was reached")), bytes.Contains(b, []byte("requested recovery stop point is before consistent recovery point")):
		return fmt.Errorf("%w\n%s", ErrNotReached, tail)
	}
	return fmt.Errorf("%w\n%s", ErrStart, tail)
}

// Stop 은 켜 둔 DB를 끈다. 켜지 않았으면 아무 일도 하지 않는다.
func (r *Room) Stop() {
	if r.x == nil {
		return
	}
	_ = r.x.Process.Signal(syscall.SIGINT)
	select {
	case <-r.done:
	case <-time.After(60 * time.Second):
		_ = r.x.Process.Signal(syscall.SIGQUIT)
		select {
		case <-r.done:
		case <-time.After(10 * time.Second):
			_ = r.x.Process.Kill()
			<-r.done
		}
	}
	r.x = nil
}

// Close 는 끄고 우리가 만든 짧은 폴더를 지운다. 되살린 자료는 그대로 둔다.
func (r *Room) Close() {
	r.Stop()
	if r.run != "" {
		_ = os.RemoveAll(r.run)
	}
}

// inside 는 되살린 폴더의 링크가 모두 우리가 이은 표 공간인지 본다. 다시 돌리는 동안 새 표 공간이 생겼으면 그 자료는 이 폴더 밖에 있다.
func (r *Room) inside() error { return Inside(r.Root) }

func Inside(root string) error {
	return filepath.WalkDir(root, func(p string, e os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.Type()&os.ModeSymlink == 0 {
			return nil
		}
		to, err := os.Readlink(p)
		if rel, _ := filepath.Rel(root, p); err != nil || filepath.Dir(rel) != filepath.Join("data", "pg_tblspc") || !number.MatchString(e.Name()) || to != filepath.Join("..", "..", "ts", e.Name()) {
			return fmt.Errorf("%w: 폴더 밖을 가리키는 링크가 있습니다(%.80q)", ErrUnsafe, rel)
		}
		return nil
	})
}

// Leave 는 되살린 DB를 끄고, 사람이 켤 수 있는 작은 설정을 남긴다. 원본의 설정은 .origin으로 옆에 있다.
// 같은 컴퓨터의 같은 사용자만 소켓으로 들어올 수 있다. 밖에 여는 것은 사람이 확인하고 한다.
var zone = regexp.MustCompile(`^[A-Za-z0-9_+/-]{1,64}$`)

func (r *Room) Leave() error {
	r.Stop()
	if err := r.inside(); err != nil {
		return err
	}
	set := "# 노아가 되살린 DB의 설정입니다. 원본의 설정은 옆의 postgresql.conf.origin에 있습니다.\n# 내용을 확인한 다음 필요한 것만 옮기세요. 그대로 옮기면 운영과 같은 곳에 변경 기록을 보낼 수 있습니다.\n" +
		"listen_addresses = ''\nunix_socket_directories = '/tmp'\nunix_socket_permissions = 0700\nport = 5433\narchive_mode = off\n" +
		"# 구독(SUBSCRIPTION)이 있으면 이 줄을 지우기 전에 먼저 DROP SUBSCRIPTION 하세요. 그냥 켜면 운영에 붙어 진짜 구독자가 받을 자료를 가로챕니다.\nmax_logical_replication_workers = 0\n"
	for _, k := range slices.Sorted(maps.Keys(r.Srv.Settings)) {
		if n, err := strconv.Atoi(r.Srv.Settings[k]); err == nil && strings.HasPrefix(k, "max_") {
			set += fmt.Sprintf("%s = %d\n", k, n)
		}
	}
	if z := r.Srv.Settings["TimeZone"]; zone.MatchString(z) { // 원본과 다르면 같은 자료의 시각이 다르게 보인다
		set += "timezone = '" + z + "'\n"
	}
	var err error
	for n, s := range map[string]string{"postgresql.conf": set, "postgresql.auto.conf": "", "pg_hba.conf": "local all all trust\n", "pg_ident.conf": ""} {
		err = errors.Join(err, os.WriteFile(filepath.Join(r.data(), n), []byte(s), 0o600))
	}
	return err
}

// ReadJSON 은 저장소가 준 기록 하나를 정한 크기까지만, 아는 칸만 읽는다.
func ReadJSON(path, format string, out any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 256<<20+1))
	if err != nil {
		return err
	}
	if len(b) > 256<<20 {
		return errors.New("기록이 너무 큽니다")
	}
	var h struct {
		Format string `json:"format"`
	}
	if err := json.Unmarshal(b, &h); err != nil || h.Format != format {
		return fmt.Errorf("기록의 형식이 %s가 아닙니다", format)
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	return d.Decode(out)
}
