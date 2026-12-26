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
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/proc"
)

// ErrBusy 는 정한 시간 안에 비교할 수 있는 순간을 찾지 못한 것이다.
var ErrBusy = errors.New("비교할 수 있는 기준점을 얻지 못했습니다")

type view struct {
	db   string
	c    *pgsum.Conn // 순간을 붙잡고 세는 연결
	hold *pgsum.Conn // 표를 미리 잠가 두는 연결. 잠그는 동안 순간이 흘러가지 않게 따로 둔다
	held bool        // hold가 표를 잡고 있다. 못 잡았으면 다음에 꼭 다시 연다
}

// Mark 는 운영을 멈추지 않고 비교할 순간을 붙잡아 그 순간의 표를 모두 센다(DESIGN 6.3).
//
//  1. 셀 표에 읽기 잠금을 미리 잡아 둔다
//  2. 다른 연결이 읽기 전용으로 한 순간의 모습을 붙잡고, 곧바로 변경 기록에 이름표를 남긴다
//  3. 그 뒤에 본 모습도 같으면, 붙잡은 모습과 이름표 사이에 끝난 작업이 없다
//  4. 그래도 남는 틈 하나(기록에는 끝났는데 아직 진행 중으로 보이는 작업)를, 받아 둔 변경 기록을 읽어 미리 거른다
//  5. 표를 센다
//
// 마지막 확인은 되살린 DB에서 한 번 더 한다. 여기서 거른 것은 헛수고를 줄일 뿐이다.
// 먼저 모든 DB를 한 순간으로 붙잡아 본다. 바빠서 안 되면 DB마다 따로 붙잡는다. 서로 다른 DB의 순간은 같지 않아도 된다.
func (s Source) Mark(ctx context.Context, wal string, volatile []string, budget time.Duration, step func(string)) (out []core.Mark, none []string, try core.MarkTry, err error) {
	c, err := s.dial(ctx, home)
	if err != nil {
		return
	}
	defer c.Close()
	names, err := pgsum.Databases(ctx, c)
	if err != nil {
		return
	}
	first, err := c.One(ctx, `select pg_current_wal_insert_lsn()::text`) // 이보다 앞에서 끝났다고 적힌 작업이 1초 뒤에도 진행 중으로 보일 일은 드물다
	if err != nil {
		return
	}
	select {
	case <-time.After(time.Second):
	case <-ctx.Done():
		return nil, nil, try, ctx.Err()
	}
	groups := [][]string{names}
	if len(names) > 1 {
		for _, n := range names {
			groups = append(groups, []string{n})
		}
	}
	for i, g := range groups {
		b := budget
		if i == 0 && len(groups) > 1 {
			b = min(budget/4, 5*time.Second)
		}
		m, n, e := s.group(ctx, c, wal, first, g, volatile, b, step)
		if try.Tried += n; errors.Is(e, ErrBusy) {
			if i > 0 || len(groups) == 1 {
				none = append(none, g...)
			}
			continue
		}
		if e != nil {
			return nil, nil, try, e
		}
		try.Got++
		if out = append(out, *m); i == 0 {
			break
		}
	}
	return
}

func (s Source) group(ctx context.Context, c *pgsum.Conn, wal, first string, names, volatile []string, budget time.Duration, step func(string)) (m *core.Mark, tried int, err error) {
	var vs []*view
	defer func() {
		for _, v := range vs {
			v.c.Close()
			v.hold.Close()
		}
	}()
	for _, n := range names {
		v := &view{db: n}
		if v.c, err = s.dial(ctx, n); err != nil {
			return nil, 0, fmt.Errorf("%s: %w", n, err)
		}
		if v.hold, err = s.dial(ctx, n); err != nil {
			v.c.Close()
			return nil, 0, fmt.Errorf("%s: %w", n, err)
		}
		vs = append(vs, v)
		if err = errors.Join(pgsum.Fix(ctx, v.c), pgsum.Fix(ctx, v.hold)); err != nil {
			return
		}
	}
	for end := time.Now().Add(budget); ctx.Err() == nil && (tried == 0 || time.Now().Before(end)); {
		tried++
		if m, err = s.attempt(ctx, c, vs, wal, first, tried%20 == 1); err != nil {
			return nil, tried, err
		}
		if m != nil {
			return m, tried, s.count(ctx, c, vs, m, volatile, step)
		}
	}
	return nil, tried, errors.Join(ctx.Err(), ErrBusy)
}

// passing 은 잠깐 겹친 것이라 다시 해 보면 되는 오류다: 잠금을 못 얻음, 방금 지워진 표, 서로 기다림.
func passing(err error) bool {
	return slices.Contains([]string{"55P03", "42P01", "40P01", "XX000"}, pgsum.State(err))
}

// attempt 는 한 번 해 본다. 얻지 못했으면 nil이다. 붙잡기와 이름표 사이에는 아무것도 하지 않는다: 바쁜 DB에서는 1천분의 1초가 길다.
func (s Source) attempt(ctx context.Context, c *pgsum.Conn, vs []*view, wal, first string, relock bool) (*core.Mark, error) {
	m := &core.Mark{Name: core.NewID("drc_m")}
	for _, v := range vs {
		if relock || !v.held { // 가끔 놓았다가 다시 잡는다. 오래 잡고 있으면 구조를 바꾸려는 사람이 기다린다
			v.held = false
			_ = v.hold.Exec(ctx, `rollback`)
			if err := v.hold.Exec(ctx, `begin transaction read only`); err != nil {
				return nil, err
			}
			if err := pgsum.Lock(ctx, v.hold); passing(err) {
				return nil, nil
			} else if err != nil {
				return nil, err
			}
			v.held = true
		}
		_ = v.c.Exec(ctx, `rollback`)
		if err := pgsum.Begin(ctx, v.c); err != nil {
			return nil, err
		}
	}
	for i, v := range vs {
		snap, err := pgsum.Snapshot(ctx, v.c)
		if err != nil {
			return nil, err
		}
		if i > 0 && m.Snapshot != snap {
			return nil, nil // DB끼리 다른 순간을 보고 있다
		}
		m.Snapshot = snap
	}
	var err error
	if m.LSN, err = c.One(ctx, `select pg_create_restore_point($1)::text`, m.Name); err != nil {
		return nil, err
	}
	now, err := pgsum.Snapshot(ctx, c)
	if err != nil || now != m.Snapshot {
		return nil, err
	}
	if m.At, err = push(ctx, c); err != nil {
		return nil, err
	}
	l, err := pgsum.ParseLSN(m.LSN)
	if err != nil {
		return nil, err
	}
	if err := s.arrived(ctx, c, l, 20*time.Second); err != nil {
		return nil, err
	}
	f, err := pgsum.ParseLSN(first)
	if err != nil {
		return nil, err
	}
	const far = 64 << 20 // 너무 앞에서부터 읽지 않는다. 놓친 것은 되살린 뒤의 확인이 잡는다
	if l > f+far {
		f = l - far
	}
	ids, err := s.committed(ctx, wal, f, l)
	if err != nil {
		return nil, err
	}
	for _, x := range ids {
		if !Seen(m.Snapshot, x) {
			return nil, nil // 이름표 앞에서 끝났는데 우리 모습에는 진행 중이다
		}
	}
	for _, v := range vs { // 잠근 뒤에 새로 생긴 표가 있으면 그 표는 잠기지 않았다
		a, err := pgsum.Lockable(ctx, v.c)
		if err != nil {
			return nil, err
		}
		if b, err := pgsum.Lockable(ctx, v.hold); err != nil || a != b {
			return nil, err
		}
		if err := pgsum.Lock(ctx, v.c); passing(err) {
			return nil, nil
		} else if err != nil {
			return nil, err
		}
		if err := v.hold.Exec(ctx, `rollback`); err != nil {
			return nil, err
		}
	}
	return m, nil
}

// Seen 은 작업 x가 이 모습에서 끝난 것으로 보이는지다. x는 32비트 번호라 아래쪽만 견준다.
func Seen(snapshot string, x uint32) bool {
	lo, hi, open := parts(snapshot)
	switch {
	case int32(x-uint32(lo)) < 0:
		return true
	case int32(x-uint32(hi)) >= 0:
		return false
	}
	return !slices.ContainsFunc(open, func(o uint64) bool { return uint32(o) == x })
}

func parts(snapshot string) (lo, hi uint64, open []uint64) {
	f := strings.SplitN(snapshot, ":", 3)
	if len(f) != 3 {
		return
	}
	lo, _ = strconv.ParseUint(f[0], 10, 64)
	hi, _ = strconv.ParseUint(f[1], 10, 64)
	for _, x := range strings.Split(f[2], ",") {
		if n, err := strconv.ParseUint(x, 10, 64); err == nil {
			open = append(open, n)
		}
	}
	return
}

// committed 는 받아 둔 변경 기록의 두 자리 사이에서 끝났다고 적힌 작업들이다.
func (s Source) committed(ctx context.Context, wal string, from, to pgsum.LSN) (out []uint32, err error) {
	d, err := os.MkdirTemp(filepath.Dir(wal), "look-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(d)
	l, err := os.ReadDir(wal)
	if err != nil {
		return nil, err
	}
	tli := ""
	for _, e := range l { // 다 차지 않은 조각도 읽을 수 있게 이름을 바꿔 붙인다. 그사이 다 차서 이름이 바뀌었을 수 있다
		n := strings.TrimSuffix(e.Name(), ".partial")
		if segment(n) {
			if os.Link(filepath.Join(wal, e.Name()), filepath.Join(d, n)) != nil {
				_ = os.Link(filepath.Join(wal, n), filepath.Join(d, n))
			}
			tli = max(tli, n[:8])
		}
	}
	t, err := strconv.ParseUint(tli, 16, 32)
	if err != nil {
		return nil, errors.New("받아 둔 변경 기록이 없습니다")
	}
	r, err := proc.Run(ctx, proc.Cmd{Path: filepath.Join(s.BinDir, "pg_waldump"), Env: []string{"LC_ALL=C"},
		Args: []string{"--path=" + d, "--timeline=" + strconv.FormatUint(t, 10), "--start=" + from.String(), "--end=" + to.String(), "--rmgr=Transaction"}})
	if err != nil {
		return nil, err
	}
	if r.Over || r.Code != 0 {
		return nil, fmt.Errorf("변경 기록을 읽지 못했습니다\n%.2000s", r.Stderr)
	}
	for line := range strings.Lines(string(r.Stdout)) {
		if !strings.Contains(line, "desc: COMMIT") {
			continue
		}
		_, x, _ := strings.Cut(line, "tx:")
		x, _, _ = strings.Cut(x, ",")
		n, err := strconv.ParseUint(strings.TrimSpace(x), 10, 32)
		if strings.Contains(line, "COMMIT_PREPARED") { // 두 단계로 끝내는 작업은 번호가 뒤에 있다
			_, x, _ = strings.Cut(line, "COMMIT_PREPARED ")
			x, _, _ = strings.Cut(x, ":")
			n, err = strconv.ParseUint(strings.TrimSpace(x), 10, 32)
		}
		if err != nil {
			return nil, fmt.Errorf("변경 기록의 한 줄을 읽지 못했습니다: %.200s", line)
		}
		out = append(out, uint32(n))
	}
	return out, nil
}

// count 는 DB마다 차례로 센다. 우리 때문에 기다리는 작업이 하나라도 생기면 곧바로 그만둔다. 운영이 먼저다.
func (s Source) count(ctx context.Context, c *pgsum.Conn, vs []*view, m *core.Mark, volatile []string, step func(string)) error {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	pids := []string{}
	for _, v := range vs {
		pids = append(pids, strconv.Itoa(int(v.c.PID())), strconv.Itoa(int(v.hold.PID())))
	}
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
			n, err := c.One(ctx, `select count(*)::text from pg_stat_activity where pg_blocking_pids(pid) && $1::int[]`, "{"+strings.Join(pids, ",")+"}")
			if err != nil && ctx.Err() == nil {
				stop(fmt.Errorf("기다리는 작업이 있는지 보지 못했습니다: %w", err))
			} else if err == nil && n != "0" {
				stop(fmt.Errorf("%w: 운영의 작업이 기다려서 세기를 그만뒀습니다", ErrBusy))
			}
		}
	}()
	defer func() { stop(nil); <-gone }()
	for _, v := range vs {
		d, err := pgsum.Sum(ctx, v.c, v.db, volatile, step)
		if err != nil {
			if e := context.Cause(ctx); e != nil {
				return e
			}
			return err
		}
		if err := v.c.Exec(ctx, `commit`); err != nil { // 다 센 DB의 잠금은 바로 푼다
			return err
		}
		m.DBs = append(m.DBs, d)
	}
	return nil
}
