package pgsrc

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
	r, err := proc.Run(ctx, proc.Cmd{Path: filepath.Join(s.BinDir, "pg_receivewal"), Env: s.env(), Dir: dir,
		Args: append(s.at(), "--directory="+dir, "--slot="+s.Slot, "--synchronous", "--no-loop", "--status-interval=5")})
	if err != nil {
		return err
	}
	switch {
	case strings.Contains(r.Stderr, "has already been removed"), strings.Contains(r.Stderr, "can no longer"), strings.Contains(r.Stderr, "was invalidated"),
		strings.Contains(r.Stderr, "replication slot") && strings.Contains(r.Stderr, "does not exist"):
		return fmt.Errorf("%w\n%s", ErrLogBroken, r.Stderr)
	}
	return engine.Detail(fail(r.Stderr), r.Stderr)
}

// Stamp 는 변경 기록에 이름표를 남기고, 받는 쪽이 거기까지 받을 때까지 기다린다. 여기까지는 우리 손에 있다.
func (s Source) Stamp(ctx context.Context, name string, wait time.Duration) (h core.LogHead, err error) {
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
	return h, s.arrived(ctx, c, lsn, wait)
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

func push(ctx context.Context, c *pgsum.Conn) (time.Time, error) {
	v, err := c.One(ctx, `select (extract(epoch from clock_timestamp())*1000)::bigint::text from (select pg_current_xact_id()) x`) // 번호를 받은 작업이 끝나면 그 앞의 기록이 모두 나간다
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
		return "", errors.New("받아 둔 변경 기록이 없습니다")
	}
	return from, Whole(into, from, uint64(size))
}
