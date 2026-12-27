package mysrc

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/dbsrc"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/mylog"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/myroom"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/mysum"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/proc"
)

const (
	inbox = ".in"    // 서버에서 막 받는 자리. 우리가 가진 것과 같은 역사인지 보고 나서야 옮긴다
	first = ".first" // 새로 시작할 때 처음 받을 조각의 이름
)

func broken(why string, a ...any) error {
	return fmt.Errorf("%w\n%s", dbsrc.ErrLogBroken, fmt.Sprintf(why, a...))
}

// Open 은 어디서부터 받을지 정해 둔다. MariaDB와 MySQL에는 받는 쪽을 기다려 주는 자리(슬롯)가 없다.
// 그래서 노아가 멈춰도 운영의 디스크가 차지 않는다. 대신 서버가 정한 날이 지나면 기록을 버리고, 그러면 끊긴다.
func (s Source) Open(ctx context.Context, dir string, fresh bool) (made bool, err error) {
	have, err := mylog.Files(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if _, e := os.Stat(filepath.Join(dir, first)); !fresh && (len(have) > 0 || e == nil) {
		return false, nil
	}
	c, err := s.dial(ctx)
	if err != nil {
		return false, err
	}
	defer c.Close()
	p, err := position(ctx, c)
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, err
	}
	return true, os.WriteFile(filepath.Join(dir, first), []byte(p.File), 0o600)
}

// Leave 는 할 일이 없다. 운영 DB에 남긴 것이 없다.
func (s Source) Leave(context.Context) (string, error) { return "", nil }

func (s Source) login() []string {
	l := []string{"--user=" + s.Addr.User}
	if k := s.Addr.Socket(); k != "" {
		return append(l, "--socket="+k)
	}
	l = append(l, "--host="+strings.Replace(s.Addr.Host, "localhost", "127.0.0.1", 1), "--port="+strconv.Itoa(s.Addr.Port))
	if s.Kind == "mysql" { // 이 컴퓨터 안의 주소다. 암호화가 없으면 서버의 열쇠로 비밀번호를 잠가 보낸다
		return append(l, "--get-server-public-key")
	}
	return append(l, "--skip-ssl") // 이 컴퓨터 안이다. 인증서를 확인하느라 막히지 않게 한다
}

func (s Source) env(path string) []string {
	lib := filepath.Join(filepath.Dir(filepath.Dir(path)), "lib")
	return []string{"LC_ALL=C", "TZ=UTC", "PATH=/usr/bin:/bin", "HOME=/nonexistent", "MYSQL_PWD=" + s.Addr.Password, "LD_LIBRARY_PATH=" + lib + ":" + filepath.Join(lib, "private")}
}

func (s Source) programs(ctx context.Context) (myroom.Programs, error) {
	m := 804
	if s.Kind == "mariadb" {
		c, err := s.dial(ctx)
		if err != nil {
			return myroom.Programs{}, err
		}
		m = major(c.Ver)
		c.Close()
	}
	return myroom.Look(ctx, s.Kind, m, s.BinDir, s.Tool)
}

// Receive 는 변경 기록을 dir에 계속 받는다. ctx가 끝나거나 끊길 때까지 돌아오지 않는다.
//
// 다시 붙을 때는 마지막으로 가진 조각을 처음부터 다시 받아, 우리가 가진 것과 한 바이트씩 견준다. 같으면 새로 받은 것으로 갈아 끼운다.
// 서버가 옛 모습으로 돌아갔거나(VM 되돌리기) 기록을 지우고 새로 시작했으면(RESET) 이름은 같아도 내용이 다르다. 그대로 덮어쓰면 앞뒤가 다른 기록이 된다.
func (s Source) Receive(ctx context.Context, dir string) error {
	p, err := s.programs(ctx)
	if err != nil {
		return err
	}
	have, err := mylog.Files(dir)
	if err != nil {
		return err
	}
	from := ""
	if len(have) > 0 {
		from = have[len(have)-1]
	} else if b, err := os.ReadFile(filepath.Join(dir, first)); err != nil {
		return broken("어디서부터 받을지 모릅니다")
	} else if from = string(b); mylog.Number(from) == 0 {
		return broken("받을 조각의 이름이 이상합니다")
	}
	in := filepath.Join(dir, inbox)
	if err := errors.Join(os.RemoveAll(in), os.Mkdir(in, 0o700)); err != nil {
		return err
	}
	id := "--connection-server-id="
	if s.Kind == "mariadb" {
		id = "--stop-never-slave-server-id="
	}
	args := append([]string{"--no-defaults", "--read-from-remote-server", "--raw", "--stop-never", id + strconv.FormatUint(uint64(s.ID), 10), "--result-file=" + in + "/"}, s.login()...)
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	type end struct {
		r   proc.Result
		err error
	}
	done := make(chan end, 1)
	go func() {
		r, err := proc.Run(ctx, proc.Cmd{Path: p.Binlog, Args: append(args, from), Env: s.env(p.Binlog), Dir: dir, Write: []string{dir}})
		done <- end{r, err}
	}()
	m := &mover{in: in, dir: dir, first: from}
	quiet, grown := time.Now(), int64(0)
	for {
		var e *end
		select {
		case x := <-done:
			e = &x
		case <-time.After(100 * time.Millisecond):
		}
		if err := m.move(); err != nil {
			stop(err)
			if e == nil {
				<-done
			}
			return err
		}
		if e != nil {
			if e.err != nil {
				return e.err
			}
			said := e.r.Stderr
			for _, k := range []string{"Could not find first log file", "could not find next log", "Client requested master to start replication from", "binlog truncated in the middle", "log event entry exceeded", "Could not open log file"} {
				if strings.Contains(said, k) {
					return broken("%s", said)
				}
			}
			return engine.Detail(dbsrc.Fail(said), said)
		}
		if m.size != grown {
			quiet, grown = time.Now(), m.size
		} else if time.Since(quiet) > time.Minute { // 죽은 연결을 붙잡고 있을 수 있다. 서버가 앞서 있는데 오는 것이 없으면 다시 붙는다
			quiet = time.Now()
			if c, err := s.dial(ctx); err == nil {
				at, err := position(ctx, c)
				c.Close()
				if err == nil && arrivedAt(dir, at) != nil {
					stop(nil)
					<-done
					return fmt.Errorf("%w: 변경 기록이 오지 않아 다시 붙습니다", engine.ErrUnreachable)
				}
			}
		}
	}
}

// mover 는 막 받은 조각을 견준 다음 제자리로 옮긴다. 옮겨도 받는 도구는 같은 파일에 이어 쓴다.
type mover struct {
	in, dir, first string
	same           int64 // 여기까지 같은 것을 확인했다
	swapped        bool
	live           string
	size           int64
}

func (m *mover) move() error {
	l, err := mylog.Files(m.in)
	if err != nil {
		return err
	}
	for i, n := range l {
		from, to := filepath.Join(m.in, n), filepath.Join(m.dir, n)
		if n == m.first && !m.swapped {
			old, err := os.Stat(to)
			if err == nil {
				ok, err := m.compare(from, to, old.Size())
				if err != nil {
					return err
				}
				if !ok { // 아직 덜 왔다. 다음 조각이 벌써 왔으면 서버의 것이 우리 것보다 짧다
					if i < len(l)-1 {
						return broken("서버의 %s가 우리가 받아 둔 것보다 짧습니다", n)
					}
					return nil
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
			m.swapped = true
		} else if !m.swapped {
			return broken("부탁한 조각(%s) 대신 %s가 왔습니다", m.first, n)
		}
		if err := os.Rename(from, to); err != nil {
			return err
		}
		m.live = to
	}
	if m.live != "" {
		if st, err := os.Stat(m.live); err == nil {
			m.size = st.Size()
		}
	}
	return nil
}

const flagAt = 4 + 17 // 첫 사건의 표시. 서버가 쓰고 있는 동안만 1이다. 내용이 아니다

func (m *mover) compare(fresh, old string, size int64) (all bool, err error) {
	a, err := os.Open(fresh)
	if err != nil {
		return false, err
	}
	defer a.Close()
	b, err := os.Open(old)
	if err != nil {
		return false, err
	}
	defer b.Close()
	st, err := a.Stat()
	if err != nil {
		return false, err
	}
	to := min(st.Size(), size)
	x, y := make([]byte, 1<<20), make([]byte, 1<<20)
	for m.same < to {
		n := min(int64(len(x)), to-m.same)
		if _, err := a.ReadAt(x[:n], m.same); err != nil {
			return false, err
		}
		if _, err := b.ReadAt(y[:n], m.same); err != nil {
			return false, err
		}
		if m.same <= flagAt && m.same+n > flagAt {
			x[flagAt-m.same], y[flagAt-m.same] = 0, 0
		}
		if !bytes.Equal(x[:n], y[:n]) {
			return false, broken("서버의 %s가 우리가 받아 둔 것과 다릅니다. 서버가 옛 모습으로 돌아갔거나 기록을 새로 시작했습니다", filepath.Base(old))
		}
		m.same += n
	}
	return st.Size() >= size, nil
}

// arrivedAt 은 그 자리까지 우리 손에 있는지다.
func arrivedAt(dir string, p mylog.Pos) error {
	st, err := os.Stat(filepath.Join(dir, p.File))
	if err != nil {
		return err
	}
	if st.Size() < p.Off {
		return fmt.Errorf("%d까지 왔습니다", st.Size())
	}
	return nil
}

func arrived(ctx context.Context, dir string, p mylog.Pos, wait time.Duration) error {
	for end := time.Now().Add(wait); ; {
		err := arrivedAt(dir, p)
		if err == nil {
			return nil
		}
		if time.Now().After(end) || ctx.Err() != nil {
			return errors.Join(ctx.Err(), fmt.Errorf("%w: 변경 기록이 %s까지 오지 않았습니다", engine.ErrUnreachable, p))
		}
		select {
		case <-ctx.Done():
		case <-time.After(30 * time.Millisecond):
		}
	}
}

// Stamp 는 서버의 시각과 자리를 묻고, 거기까지 받을 때까지 기다린다. 시각을 먼저 묻는다: 그 시각까지 끝난 작업은 모두 그 자리 앞에 있다.
// 운영에는 아무것도 적지 않는다.
func (s Source) Stamp(ctx context.Context, dir, name string, wait time.Duration) (h core.LogHead, err error) {
	ctx, stop := context.WithTimeout(ctx, wait+30*time.Second)
	defer stop()
	c, err := s.dial(ctx)
	if err != nil {
		return h, err
	}
	defer c.Close()
	h = core.LogHead{Format: core.FormatLog, Name: name}
	if h.System, err = identity(ctx, c); err != nil {
		return
	}
	v, err := c.Vars(ctx, "binlog_format")
	if err != nil {
		return
	}
	h.Settings = v
	p, at, err := now(ctx, c)
	if err != nil {
		return h, err
	}
	h.LSN, h.End, h.At = p.String(), p.String(), at
	if s.Kind == "mariadb" {
		after, err := clock(ctx, c)
		if err != nil {
			return h, err
		}
		if err := noteEnd(dir, p, after); err != nil {
			return h, err
		}
	}
	if err := arrived(ctx, dir, p, wait); err != nil {
		return h, err
	}
	if err := s.same(ctx, dir, p.File); err != nil {
		return h, err
	}
	return h, s.sizes(ctx, c, dir, p.File)
}

// sizes 는 다 받은 조각의 크기를 서버에 묻는다. 우리 것이 가운데에서 짧아졌으면 여기서 드러난다. 지금 쓰고 있는 조각은 빼고 본다.
func (s Source) sizes(ctx context.Context, c *mysum.Conn, dir, now string) error {
	rows, err := c.Rows(ctx, `show binary logs`)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if len(r) < 2 || mylog.Number(r[0]) == 0 || r[0] == now {
			continue
		}
		st, err := os.Stat(filepath.Join(dir, r[0]))
		if err != nil {
			continue // 우리가 받기 전의 것이거나, 이미 저장소에만 있다
		}
		if n, err := strconv.ParseInt(r[1], 10, 64); err == nil && n != st.Size() && mylog.Number(r[0]) < mylog.Number(now) {
			return broken("받아 둔 %s의 크기(%d)가 서버의 것(%d)과 다릅니다", r[0], st.Size(), n)
		}
	}
	return nil
}

func now(ctx context.Context, c *mysum.Conn) (p mylog.Pos, at time.Time, err error) {
	if at, err = clock(ctx, c); err != nil {
		return
	}
	p, err = position(ctx, c)
	return
}

// clock 은 서버의 시계다.
func clock(ctx context.Context, c *mysum.Conn) (time.Time, error) {
	v, err := c.One(ctx, `select floor(unix_timestamp(now(6))*1000)`)
	if err != nil {
		return time.Time{}, err
	}
	ms, err := strconv.ParseInt(v, 10, 64)
	return time.UnixMilli(ms).UTC(), err
}

// Now 는 지금의 자리와 서버의 시각이다.
func (s Source) Now(ctx context.Context) (uint64, time.Time, error) {
	c, err := s.dial(ctx)
	if err != nil {
		return 0, time.Time{}, err
	}
	defer c.Close()
	p, at, err := now(ctx, c)
	return p.Num(), at, err
}

func (s Source) Pos(v string) (uint64, error) {
	p, err := mylog.ParsePos(v)
	return p.Num(), err
}

// Collect 는 받아 둔 조각을 h의 끝까지 into에 모은다. 다 찬 조각은 그대로 잇고(복사하지 않는다), 아직 쓰고 있는 마지막 조각은 끝까지만 베낀다.
func (s Source) Collect(dir, into string, h core.LogHead) (from string, err error) {
	if err = os.Mkdir(into, 0o700); err != nil {
		return
	}
	l, err := mylog.Files(dir)
	if err != nil {
		return
	}
	if len(l) == 0 {
		return "", dbsrc.ErrNoLog
	}
	end := mylog.Pos{File: l[len(l)-1], Off: 1<<40 - 1}
	if h.End != "" {
		if end, err = mylog.ParsePos(h.End); err != nil {
			return
		}
	}
	if l, err = mylog.Whole(dir, l[0], end.File); err != nil {
		return "", broken("%v", err)
	}
	for _, n := range l {
		if n != end.File {
			if err = os.Link(filepath.Join(dir, n), filepath.Join(into, n)); err != nil {
				return
			}
			continue
		}
		if err = head(filepath.Join(dir, n), filepath.Join(into, n), end.Off, h.End != ""); err != nil {
			return
		}
	}
	return mylog.First(l[0]), keepSeen(dir, into, mylog.First(l[0]))
}

func head(from, to string, n int64, exact bool) error {
	r, err := os.Open(from)
	if err != nil {
		return err
	}
	defer r.Close()
	w, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	k, err := io.Copy(w, io.LimitReader(r, n))
	if err == nil && exact && k != n {
		err = broken("%s가 %d까지 있어야 하는데 %d에서 끝납니다", filepath.Base(from), n, k)
	}
	return errors.Join(err, w.Close())
}

// Linked 는 모은 기록이 전에 담은 끝(last)에서 지금의 끝(h)까지 빠짐없이 이어지는지 처음부터 읽어 본다. 전에 담은 바이트가 그대로인지도 본다.
func (s Source) Linked(ctx context.Context, dir string, last core.LogHead, seal string, h core.LogHead) error {
	to, err := mylog.ParsePos(h.End)
	if err != nil {
		return err
	}
	l, err := mylog.Files(dir)
	if err != nil || len(l) == 0 {
		return errors.Join(err, broken("받아 둔 조각이 없습니다"))
	}
	from := mylog.Pos{File: l[0]}
	if last.End != "" {
		if from, err = mylog.ParsePos(last.End); err != nil {
			return err
		}
		if to.Num() < from.Num() {
			return broken("서버가 전보다 앞의 자리로 돌아갔습니다")
		}
		if now, err := s.Seal(dir, last); err != nil {
			return err
		} else if now != seal {
			return broken("전에 담은 것과 다른 역사입니다")
		}
	}
	err = mylog.Scan(dir, from, to, func(mylog.Tx) bool { return ctx.Err() == nil })
	if errors.Is(err, mylog.ErrCut) || errors.Is(err, mylog.ErrGap) {
		return broken("%v", err)
	}
	return errors.Join(err, ctx.Err())
}

// Seal 은 h의 끝이 든 조각의 처음부터 그 끝까지의 SHA-256이다.
func (s Source) Seal(dir string, h core.LogHead) (string, error) {
	p, err := mylog.ParsePos(h.End)
	if err != nil {
		return "", err
	}
	f, err := os.Open(filepath.Join(dir, p.File))
	if err != nil {
		return "", broken("마지막으로 담은 조각이 없습니다")
	}
	defer f.Close()
	d := sha256.New()
	if n, err := io.CopyN(d, f, p.Off); err != nil {
		return "", broken("마지막으로 담은 조각이 %d에서 끝납니다", n)
	}
	return hex.EncodeToString(d.Sum(nil)), nil
}

// Tail 은 끊긴 줄에 받아 둔 것 가운데, 마지막으로 담은 끝 뒤로 이어지는 마지막 작업까지를 찾는다. 서버가 없어도 된다.
func (s Source) Tail(ctx context.Context, dir string, last core.LogHead, seal string) (h core.LogHead, err error) {
	from, err := mylog.ParsePos(last.End)
	if err != nil || last.Name == "" {
		return h, dbsrc.ErrNoLog
	}
	if now, err := s.Seal(dir, last); err != nil {
		return h, err
	} else if now != seal {
		return h, broken("마지막으로 담은 것과 다른 역사가 섞였습니다")
	}
	var end mylog.Tx
	err = mylog.Scan(dir, from, mylog.Pos{}, func(t mylog.Tx) bool { end = t; return ctx.Err() == nil })
	if err != nil && !errors.Is(err, mylog.ErrCut) && !errors.Is(err, mylog.ErrGap) { // 가운데가 끊겼어도 그 앞까지는 온전하다
		return h, err
	}
	if ctx.Err() != nil {
		return h, ctx.Err()
	}
	if end.To.File == "" {
		return h, dbsrc.ErrNoLog
	}
	h = last
	h.Name, h.LSN, h.End, h.At, h.Files = "", end.To.String(), end.To.String(), end.At.Truncate(time.Millisecond), nil
	if !h.At.After(last.At) { // MariaDB의 시각은 초까지다. 같은 초 안의 작업이면 앞선 것처럼 보인다
		h.At = last.At.Add(time.Millisecond)
	}
	return h, nil
}

// Trim 은 from보다 앞의 조각을 지운다. 이미 전체 사본에 필요 없는 것들이다.
func (s Source) Trim(dir, from string) error {
	if len(from) != 24 {
		return errors.New("조각의 이름이 아닙니다")
	}
	l, err := mylog.Files(dir)
	for _, n := range l {
		if mylog.First(n) < from {
			err = errors.Join(err, os.Remove(filepath.Join(dir, n)))
		}
	}
	return errors.Join(err, keepSeen(dir, dir, from))
}
