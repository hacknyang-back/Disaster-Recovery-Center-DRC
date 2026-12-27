package pgsrc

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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgsum"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/proc"
)

// ErrLogBroken 은 서버가 변경 기록을 이미 버린 것이다. 여기서부터 이어 붙일 수 없으므로 전체를 다시 떠야 한다.
var ErrLogBroken = errors.New("변경 기록이 끊겼습니다. 전체를 다시 뜹니다")

// MakeSlot 은 우리 슬롯이 없으면 만든다. 있으면 그대로 둔다. made가 참이면 전의 기록과 이어지지 않는다.
func (s Source) MakeSlot(ctx context.Context) (made bool, err error) {
	c, err := s.dial(ctx, home)
	if err != nil {
		return false, err
	}
	defer c.Close()
	rows, err := c.Rows(ctx, `select coalesce(wal_status,''), slot_type from pg_replication_slots where slot_name=$1`, s.Slot)
	if err != nil {
		return false, err
	}
	if len(rows) == 1 && rows[0][0] != "lost" && rows[0][1] == "physical" {
		return false, nil
	}
	if len(rows) == 1 {
		if err := s.dropSlot(ctx, c); err != nil {
			return false, err
		}
	}
	_, err = c.Rows(ctx, `select pg_create_physical_replication_slot($1, true)::text`, s.Slot)
	return err == nil, err
}

// DropSlot 은 우리가 만든 슬롯만 지운다. 받고 있는 연결이 있으면 먼저 끊는다.
func (s Source) DropSlot(ctx context.Context) error {
	c, err := s.dial(ctx, home)
	if err != nil {
		return err
	}
	defer c.Close()
	return s.dropSlot(ctx, c)
}

func (s Source) dropSlot(ctx context.Context, c *pgsum.Conn) error {
	if !strings.HasPrefix(s.Slot, "drc_") {
		return errors.New("노아가 만든 슬롯이 아닙니다")
	}
	for range 50 {
		rows, err := c.Rows(ctx, `select coalesce(active_pid::text,'') from pg_replication_slots where slot_name=$1`, s.Slot)
		if err != nil || len(rows) == 0 {
			return err
		}
		if rows[0][0] != "" {
			_, _ = c.Rows(ctx, `select pg_terminate_backend($1::int)::text`, rows[0][0])
		} else if _, err = c.Rows(ctx, `select pg_drop_replication_slot($1)::text`, s.Slot); err == nil {
			return nil
		} else if k := pgsum.State(err); k != "55006" && k != "42704" { // 아직 쓰는 중, 이미 없음
			return err
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("슬롯을 지우지 못했습니다")
}

// Relieve 는 우리 슬롯이 붙들고 있는 변경 기록이 atLeast보다 많으면 슬롯을 지우고, 붙들고 있던 양을 준다. 지우지 않았으면 0이다.
func (s Source) Relieve(ctx context.Context, atLeast int64) (freed int64, err error) {
	c, err := s.dial(ctx, home)
	if err != nil {
		return 0, err
	}
	defer c.Close()
	rows, err := c.Rows(ctx, `select coalesce(pg_wal_lsn_diff(pg_current_wal_lsn(), restart_lsn),0)::bigint::text from pg_replication_slots where slot_name=$1`, s.Slot)
	if err != nil || len(rows) == 0 {
		return 0, err
	}
	if freed, err = strconv.ParseInt(rows[0][0], 10, 64); err != nil || freed < atLeast {
		return 0, err
	}
	return freed, s.dropSlot(ctx, c)
}

// Receive 는 변경 기록을 dir에 계속 받는다. ctx가 끝나거나 끊길 때까지 돌아오지 않는다.
// 받는 대로 디스크에 쓰고 서버에 알리므로, 서버는 우리가 받은 것까지만 버린다.
func (s Source) Receive(ctx context.Context, dir string) error {
	r, err := proc.Run(ctx, proc.Cmd{Path: filepath.Join(s.BinDir, "pg_receivewal"), Env: s.env(), Dir: dir, Write: []string{dir},
		Args: append(s.at(), "--directory="+dir, "--slot="+s.Slot, "--synchronous", "--no-loop", "--status-interval=5")})
	if err != nil {
		return err
	}
	switch {
	case strings.Contains(r.Stderr, "has already been removed"), strings.Contains(r.Stderr, "can no longer"), strings.Contains(r.Stderr, "was invalidated"),
		strings.Contains(r.Stderr, "is ahead of the WAL flush position"), // 서버가 옛 모습으로 되돌아갔다(VM 되돌리기). 이어 붙이면 앞뒤가 다른 기록이 된다
		strings.Contains(r.Stderr, "replication slot") && strings.Contains(r.Stderr, "does not exist"):
		return fmt.Errorf("%w\n%s", ErrLogBroken, r.Stderr)
	}
	return engine.Detail(fail(r.Stderr), r.Stderr)
}

// Stamp 는 변경 기록에 이름표를 남기고, 받는 쪽이 거기까지 받을 때까지 기다린다. 여기까지는 우리 손에 있다.
func (s Source) Stamp(ctx context.Context, name string, wait time.Duration) (h core.LogHead, err error) {
	ctx, stop := context.WithTimeout(ctx, wait+30*time.Second) // 죽은 복제본을 기다리는 서버면 작업이 끝나지 않는다. 우리까지 붙잡히지 않는다
	defer stop()
	c, err := s.dial(ctx, home)
	if err != nil {
		return h, err
	}
	defer c.Close()
	h = core.LogHead{Format: core.FormatLog, Name: name}
	if h.System, err = c.One(ctx, `select system_identifier::text from pg_control_system()`); err != nil {
		return
	}
	if h.Settings, err = settings(ctx, c); err != nil {
		return
	}
	if h.Spaces, err = spaces(ctx, c); err != nil {
		return
	}
	lsn, at, err := stamp(ctx, c, name)
	if err != nil {
		return h, err
	}
	h.LSN, h.At = lsn.String(), at
	// 이름표를 하나 더 남긴다. 첫 이름표와 이것 사이에 우리가 끝낸 작업이 들어 있어야, 한가한 DB도 h.At 앞의 시각에서 멈출 수 있다
	end, _, err := stamp(ctx, c, name+"_end")
	if err != nil {
		return h, err
	}
	h.End = end.String()
	return h, s.arrived(ctx, c, end, wait)
}

// stamp 는 이름표를 남기고 곧바로 디스크에 쓰게 한다. 이름표만으로는 한가한 DB에서 몇 초 동안 나가지 않는다.
func stamp(ctx context.Context, c *pgsum.Conn, name string) (l pgsum.LSN, at time.Time, err error) {
	v, err := c.One(ctx, `select pg_create_restore_point($1)::text`, name)
	if err != nil {
		return
	}
	if l, err = pgsum.ParseLSN(v); err != nil {
		return
	}
	at, err = push(ctx, c)
	return
}

// Now 는 지금의 자리와 서버의 시각이다.
func (s Source) Now(ctx context.Context) (l pgsum.LSN, at time.Time, err error) {
	c, err := s.dial(ctx, home)
	if err != nil {
		return
	}
	defer c.Close()
	r, err := c.Rows(ctx, `select pg_current_wal_lsn()::text, (extract(epoch from clock_timestamp())*1000)::bigint::text`)
	if err != nil || len(r) != 1 {
		return 0, at, errors.Join(err, errors.New("서버의 시각을 읽지 못했습니다"))
	}
	ms, err := strconv.ParseInt(r[0][1], 10, 64)
	if err != nil {
		return
	}
	l, err = pgsum.ParseLSN(r[0][0])
	return l, time.UnixMilli(ms).UTC(), err
}

// Linked 는 받아 둔 변경 기록(dir)이 전에 담은 끝(last)에서 지금의 끝(h)까지 한 줄로 이어지는지 PostgreSQL의 도구로 읽어 본다.
// 서버가 옛 모습으로 되돌아간 뒤 자리가 다시 앞질러 가면, 조각의 이름은 이어지지만 내용은 다른 역사다. 그러면 전에 남긴 이름표가 없다.
func (s Source) Linked(ctx context.Context, dir string, last, h core.LogHead) error {
	if last.Name == "" {
		return nil
	}
	a, e1 := pgsum.ParseLSN(last.LSN)
	b, e2 := pgsum.ParseLSN(h.End)
	if e1 != nil || e2 != nil {
		return errors.Join(e1, e2)
	}
	if b < a {
		return fmt.Errorf("%w\n서버가 전보다 앞의 자리로 돌아갔습니다", ErrLogBroken)
	}
	d, tli, err := plain(dir)
	if err != nil {
		return err
	}
	defer os.RemoveAll(d)
	said := ""
	for _, from := range ahead(d, a) {
		find := &finder{want: []string{"RESTORE_POINT " + last.Name + "\n", "RESTORE_POINT " + h.Name + "\n"}}
		r, err := proc.Run(ctx, proc.Cmd{Path: filepath.Join(s.BinDir, "pg_waldump"), Env: []string{"LC_ALL=C"}, Out: find,
			Args: []string{"--path=" + d, "--timeline=" + tli, "--start=" + from.String(), "--end=" + b.String(), "--rmgr=XLOG"}})
		if err != nil {
			return err
		}
		if r.Code == 0 && find.all() {
			return nil
		}
		said += string(r.Stderr)
	}
	return fmt.Errorf("%w\n전에 담은 곳에서 이어지지 않습니다. %.500s", ErrLogBroken, said)
}

// ahead 는 자리 l에서 끝난 이름표를 읽기 시작할 자리들이다. 앞의 것부터 해 보고, 이름표가 안 보이면 다음 것으로 한 번 더 읽는다.
// 이름표가 조각이나 1MB의 경계에 걸쳐 있으면 경계부터 읽어서는 보이지 않는다. 그렇다고 늘 한 쪽 앞에서 읽을 수도 없다:
// 조각을 다 채우기 전에 바꿨으면(pg_switch_wal) 앞 조각의 끝은 빈칸이고, pg_waldump는 빈칸에서 시작하지 못한다.
func ahead(dir string, l pgsum.LSN) []pgsum.LSN {
	edge, first := (l-1)&^(1<<20-1), pgsum.LSN(0)
	list, _ := os.ReadDir(dir)
	for _, e := range list { // 이름 순서이므로 첫 조각이 가장 앞이다
		if i, err := e.Info(); err == nil && segment(e.Name()) && i.Size() > 0 {
			hi, _ := strconv.ParseUint(e.Name()[8:16], 16, 32)
			lo, _ := strconv.ParseUint(e.Name()[16:], 16, 32)
			first = pgsum.LSN(hi<<32 + lo*uint64(i.Size()))
			break
		}
	}
	if edge < first+8192 {
		return []pgsum.LSN{max(edge, first)}
	}
	return []pgsum.LSN{edge, edge - 8192}
}

// Seal 은 마지막 이름표가 든 조각의 처음부터 그 이름표까지의 SHA-256이다. 담을 때 적어 두었다가, 나중에 같은 역사인지 바이트로 견준다.
// 서버가 옛 모습으로 돌아간 뒤 다시 붙으면 pg_receivewal은 마지막 조각을 처음부터 덮어쓴다. 그러면 앞은 새 역사, 뒤는 옛 역사인 조각이 되는데,
// 뒤쪽만 읽어서는 옛 이름표가 그대로 보인다.
func Seal(dir string, l core.LogHead) (string, error) {
	sum, _, err := seal(dir, l)
	return sum, err
}

// seal은 그 조각의 시간줄도 준다.
func seal(dir string, l core.LogHead) (sum, timeline string, err error) {
	at, err := pgsum.ParseLSN(l.LSN)
	if err != nil {
		return "", "", err
	}
	list, err := os.ReadDir(dir)
	if err != nil {
		return "", "", err
	}
	name, n := "", int64(0)
	for _, e := range list { // 이름 순서이므로, 같은 자리면 새 시간줄의 것이 남는다
		x := strings.TrimSuffix(e.Name(), ".partial")
		i, err := e.Info()
		if err != nil || !segment(x) || i.Size() == 0 {
			continue
		}
		hi, _ := strconv.ParseUint(x[8:16], 16, 32)
		lo, _ := strconv.ParseUint(x[16:], 16, 32)
		if first := pgsum.LSN(hi<<32 + lo*uint64(i.Size())); at > first && at-first <= pgsum.LSN(i.Size()) {
			name, n = e.Name(), int64(at-first)
		}
	}
	if name == "" {
		return "", "", fmt.Errorf("%w\n마지막으로 담은 조각이 없습니다", ErrLogBroken)
	}
	f, err := os.Open(filepath.Join(dir, name))
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.CopyN(h, f, n); err != nil {
		return "", "", err
	}
	tli, err := strconv.ParseUint(name[:8], 16, 32)
	return hex.EncodeToString(h.Sum(nil)), strconv.FormatUint(tli, 10), err
}

// ErrNoLog 는 마지막으로 담은 뒤에 새로 끝난 작업이 없는 것이다.
var ErrNoLog = errors.New("새로 담을 변경 기록이 없습니다")

var commitLine = regexp.MustCompile(`^rmgr: Transaction [^,]*, tx: +\d+, lsn: ([0-9A-F]+/[0-9A-F]+), prev [0-9A-F]+/[0-9A-F]+, desc: COMMIT(?:_PREPARED \d+:)? (\d{4}-\d\d-\d\d \d\d:\d\d:\d\d(?:\.\d+)?) UTC`)

// Tail 은 끊긴 줄에 받아 둔 것 가운데, 마지막으로 담은 끝(last) 뒤로 이어지는 마지막 작업까지를 찾는다. 서버가 없어도 된다.
// sum은 last를 담을 때 적어 둔 Seal이다. 바이트가 하나라도 다르면 다른 역사가 섞인 것이라 쓰지 않는다.
func (s Source) Tail(ctx context.Context, dir string, last core.LogHead, sum string) (h core.LogHead, err error) {
	a, err := pgsum.ParseLSN(last.LSN)
	if err != nil || last.Name == "" {
		return h, ErrNoLog
	}
	now, tli, err := seal(dir, last) // 그 조각의 시간줄로 읽는다. 뒤의 조각에서 서버가 승격해 시간줄이 바뀌었어도, 바뀌기 전까지는 읽힌다
	if err != nil {
		return h, err
	} else if now != sum {
		return h, fmt.Errorf("%w\n마지막으로 담은 것과 다른 역사가 섞였습니다", ErrLogBroken)
	}
	d, _, err := plain(dir)
	if err != nil {
		return h, err
	}
	defer os.RemoveAll(d)
	read := func(from pgsum.LSN, rmgr string, out io.Writer, more ...string) error { // 끝까지 읽으면 "더 없다"며 실패로 끝나는 것이 정상이다. 앞뒤가 다른 기록도 거기서 멈춘다
		_, err := proc.Run(ctx, proc.Cmd{Path: filepath.Join(s.BinDir, "pg_waldump"), Env: []string{"LC_ALL=C", "TZ=UTC"}, Out: out,
			Args: append([]string{"--path=" + d, "--timeline=" + tli, "--start=" + from.String(), "--rmgr=" + rmgr}, more...)})
		return err
	}
	there := false
	for _, from := range ahead(d, a) {
		find := &finder{want: []string{"RESTORE_POINT " + last.Name + "\n"}}
		if err = read(from, "XLOG", find); err != nil {
			return h, err
		}
		if there = there || find.all(); there {
			break
		}
	}
	if !there {
		return h, fmt.Errorf("%w\n마지막으로 담은 곳에서 이어지지 않습니다", ErrLogBroken)
	}
	done := &commits{}
	if err = read(a, "Transaction", done); err != nil {
		return h, err
	}
	if len(done.all) == 0 {
		return h, ErrNoLog
	}
	// 두 단계 작업의 이름은 DB 계정이 짓는다. 그 안에 이런 줄을 흉내 낼 수 있으므로, 그 자리에 정말 그 작업이 있는지 하나만 다시 읽는다. 아니면 그 앞의 것을 본다
	var end commit
	for _, c := range slices.Backward(done.all) {
		at, err := pgsum.ParseLSN(c.lsn)
		if err != nil || at < a {
			continue
		}
		sure := &commits{}
		if err = read(at, "Transaction", sure, "--limit=1"); err != nil {
			return h, err
		}
		if sure.first && sure.all[0].lsn == c.lsn && sure.all[0].at.Equal(c.at) {
			end = c
			break
		}
	}
	if end.lsn == "" {
		return h, fmt.Errorf("%w\n마지막 작업을 확인하지 못했습니다", ErrLogBroken)
	}
	h = last
	// 되돌릴 때는 정한 시각 뒤에 끝난 작업을 봐야 멈춘다. 마지막 작업은 그 표지로 쓴다
	h.Name, h.LSN, h.End, h.At = "", end.lsn, end.lsn, end.at.Add(-time.Millisecond).Truncate(time.Millisecond)
	if !h.At.After(last.At) {
		return h, ErrNoLog
	}
	return h, nil
}

type commit struct {
	lsn string
	at  time.Time
}

// commits 는 흘러가는 pg_waldump의 글에서 마지막으로 끝난 작업 1024개만 외운다. first는 첫 줄이 바로 그런 작업이었는지다(이름 속에 흉내 낸 줄은 둘째 줄부터 나온다).
type commits struct {
	rest  []byte
	all   []commit
	lines int
	first bool
}

func (c *commits) Write(p []byte) (int, error) {
	b := append(c.rest, p...)
	for {
		l, rest, ok := bytes.Cut(b, []byte("\n"))
		if !ok {
			break
		}
		c.lines++
		if b = rest; bytes.Contains(l, []byte("desc: COMMIT")) {
			if m := commitLine.FindSubmatch(l); m != nil {
				if t, err := time.Parse("2006-01-02 15:04:05.999999", string(m[2])); err == nil {
					if c.all = append(c.all, commit{string(m[1]), t}); len(c.all) > 1024 {
						c.all = c.all[1:]
					}
					c.first = c.first || c.lines == 1
				}
			}
		}
	}
	if c.rest = slices.Clone(b); len(c.rest) > 1<<20 { // 작업 하나가 표를 아주 많이 지우면 줄이 길다. 앞부분에 필요한 것이 다 있다
		c.rest = c.rest[:1<<20]
	}
	return len(p), nil
}

// finder 는 흘러가는 글에서 정해 둔 말이 모두 나왔는지만 본다. 바쁜 DB의 출력은 모으기에는 크다.
type finder struct {
	want []string
	tail []byte
}

func (f *finder) Write(p []byte) (int, error) {
	b := append(f.tail, p...)
	f.want = slices.DeleteFunc(f.want, func(w string) bool { return bytes.Contains(b, []byte(w)) })
	f.tail = slices.Clone(b[max(0, len(b)-300):])
	return len(p), nil
}

func (f *finder) all() bool { return len(f.want) == 0 }

func push(ctx context.Context, c *pgsum.Conn) (time.Time, error) {
	v, err := c.One(ctx, `select (extract(epoch from clock_timestamp())*1000)::bigint::text, pg_current_xact_id()::text`) // 번호를 받은 작업이 끝나면 그 앞의 기록이 모두 나간다. 번호를 답에 넣지 않으면 쓰지 않는 값이라며 받지 않고 넘어간다
	if err != nil {
		return time.Time{}, err
	}
	var ms int64
	_, err = fmt.Sscan(v, &ms)
	return time.UnixMilli(ms).UTC(), err
}

func (s Source) arrived(ctx context.Context, c *pgsum.Conn, l pgsum.LSN, wait time.Duration) error {
	for end := time.Now().Add(wait); ; {
		rows, err := c.Rows(ctx, `select coalesce(r.flush_lsn,'0/0')::text from pg_replication_slots s join pg_stat_replication r on r.pid=s.active_pid where s.slot_name=$1`, s.Slot)
		if err != nil {
			return err
		}
		if len(rows) == 1 {
			if got, err := pgsum.ParseLSN(rows[0][0]); err == nil && got >= l {
				return nil
			}
		}
		if time.Now().After(end) || ctx.Err() != nil {
			return errors.Join(ctx.Err(), fmt.Errorf("%w: 변경 기록이 %s까지 오지 않았습니다", engine.ErrUnreachable, l))
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Segments 는 받아 둔 조각의 이름이다. 아직 다 차지 않은 것(.partial)은 넣지 않는다.
func Segments(dir string) (out []string, err error) {
	l, err := os.ReadDir(dir)
	for _, e := range l {
		if segment(e.Name()) {
			out = append(out, e.Name())
		}
	}
	slices.Sort(out)
	return
}

// Trim 은 from보다 앞의 조각을 지운다. 이미 전체 사본에 필요 없는 것들이다. 시간 줄기가 달라도 뒤 16자가 자리다.
func Trim(dir, from string) error {
	if !segment(from) {
		return errors.New("조각의 이름이 아닙니다")
	}
	l, err := Segments(dir)
	for _, n := range l {
		if n[8:] < from[8:] {
			err = errors.Join(err, os.Remove(filepath.Join(dir, n)))
		}
	}
	return err
}

// Whole 은 받아 둔 조각이 from부터 빠짐없이 이어지는지다. 가운데 하나가 없으면 거기서 되살리기가 멈춘다.
func Whole(dir, from string, size uint64) error {
	l, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var have []uint64
	per := uint64(1<<32) / size
	for _, e := range l {
		n := strings.TrimSuffix(e.Name(), ".partial")
		if !segment(n) || n[8:] < from[8:] {
			continue
		}
		var hi, lo uint64
		_, _ = fmt.Sscanf(n[8:16], "%X", &hi)
		_, _ = fmt.Sscanf(n[16:], "%X", &lo)
		have = append(have, hi*per+lo)
	}
	slices.Sort(have)
	have = slices.Compact(have)
	var hi, lo uint64
	_, _ = fmt.Sscanf(from[8:16], "%X", &hi)
	_, _ = fmt.Sscanf(from[16:], "%X", &lo)
	want := hi*per + lo
	for _, n := range have {
		if n != want {
			break
		}
		want++
	}
	if len(have) == 0 || want != have[len(have)-1]+1 {
		return fmt.Errorf("%w\n%s부터 이어지지 않습니다", ErrLogBroken, from)
	}
	return nil
}

// Collect 는 받아 둔 조각들을 into에 그대로 이어 붙이고(복사하지 않는다) 빠진 것이 없는지 본 다음, 가장 앞 조각의 이름을 준다.
// 다 차지 않은 조각은 .partial이 붙은 채로 담는다. 그 뒤에 이름이 바뀌어도 담은 것은 그대로다.
func Collect(wal, into string) (from string, err error) {
	if err = os.Mkdir(into, 0o700); err != nil {
		return
	}
	l, err := os.ReadDir(wal)
	if err != nil {
		return
	}
	var size int64
	for _, e := range l {
		n := strings.TrimSuffix(e.Name(), ".partial")
		if strings.HasSuffix(n, ".history") && len(n) == 16 {
			if err = os.Link(filepath.Join(wal, n), filepath.Join(into, n)); err != nil {
				return
			}
			continue
		}
		if !segment(n) {
			continue
		}
		to := filepath.Join(into, e.Name())
		if err = os.Link(filepath.Join(wal, e.Name()), to); errors.Is(err, os.ErrNotExist) { // 그사이 다 차서 이름이 바뀌었다
			to = filepath.Join(into, n)
			err = os.Link(filepath.Join(wal, n), to)
		}
		if err != nil && !errors.Is(err, os.ErrExist) {
			return
		}
		if from == "" || n[8:] < from[8:] {
			from = n
		}
		if st, e := os.Stat(to); e == nil {
			size = max(size, st.Size())
		}
	}
	if from == "" || size < 1<<20 || size&(size-1) != 0 {
		return "", ErrNoLog
	}
	return from, Whole(into, from, uint64(size))
}
