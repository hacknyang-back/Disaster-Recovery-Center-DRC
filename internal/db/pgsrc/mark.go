package pgsrc

import (
	"cmp"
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

// errYield 는 우리 때문에 운영의 작업이 기다려서 곧바로 손을 뗀 것이다. 조금 뒤에 다시 해 볼 수 있다.
var errFull = fmt.Errorf("%w: DB에 남은 연결 자리가 없습니다", ErrBusy)

var errYield = fmt.Errorf("%w: 운영의 작업이 기다려서 그만뒀습니다", ErrBusy)

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

const together = 8 // 한 순간으로 묶어 볼 DB의 수. DB마다 연결을 둘씩 쓰므로 많으면 업무가 접속하지 못한다

// spare 는 업무가 쓸 자리를 넉넉히 남기고 n개를 더 연결해도 되는지다. 남은 자리의 4분의 1까지만 쓴다.
func spare(ctx context.Context, c *pgsum.Conn, n int) (bool, error) {
	v, err := c.One(ctx, `select (current_setting('max_connections')::int - current_setting('superuser_reserved_connections')::int - (select count(*) from pg_stat_activity where backend_type='client backend'))::text`)
	if err != nil {
		return false, err
	}
	free, err := strconv.Atoi(v)
	return n*4 <= free, err
}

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
	slices.SortStableFunc(names, func(a, b string) int { // 먼저 세고 먼저 비켜 준다
		return cmp.Compare(b2i(b == "template1"), b2i(a == "template1"))
	})
	first, err := c.One(ctx, `select pg_current_wal_insert_lsn()::text`) // 이보다 앞에서 끝났다고 적힌 작업이 1초 뒤에도 진행 중으로 보일 일은 드물다
	if err != nil {
		return
	}
	select {
	case <-time.After(time.Second):
	case <-ctx.Done():
		return nil, nil, try, ctx.Err()
	}
	var groups [][]string
	all := len(names) == 1
	if !all && len(names) <= together {
		if all, err = spare(ctx, c, 2*len(names)+1); err != nil {
			return
		}
	}
	if all {
		groups = append(groups, names)
	}
	if len(names) > 1 {
		for _, n := range names {
			groups = append(groups, []string{n})
		}
	}
	for i, g := range groups {
		b, whole := budget, len(g) > 1
		if whole {
			b = min(budget/4, 5*time.Second)
		}
		// template1에 붙어 있는 동안은 아무도 CREATE DATABASE를 할 수 없다(5초 기다리다 실패한다). 짧게 붙었다가 비켜 주기를 되풀이한다
		short := !whole && g[0] == "template1"
		var m *core.Mark
		var e error
		for k, end := 0, time.Now().Add(b); ; k++ {
			left := time.Until(end)
			if short {
				left = min(left, 3*time.Second)
			}
			var n int
			m, n, e = s.group(ctx, wal, first, g, volatile, left, step)
			try.Tried += n
			if ctx.Err() != nil {
				return nil, nil, try, ctx.Err()
			}
			if whole || !errors.Is(e, ErrBusy) || !(short || errors.Is(e, errYield) && k < 3) || time.Now().Add(2*time.Second).After(end) {
				break
			}
			select { // 기다리던 작업이 먼저 끝나게 한다
			case <-time.After(2 * time.Second):
			case <-ctx.Done():
			}
		}
		if e != nil { // 기준점을 못 얻는 것은 백업의 실패가 아니다. 까닭을 적고 "비교 못 함"으로 남긴다
			if !whole {
				none = append(none, g...)
			}
			if (!errors.Is(e, ErrBusy) || errors.Is(e, errFull)) && len(try.Why) < 5 {
				try.Why = append(try.Why, fmt.Sprintf("%.300s", strings.Join(g, ", ")+": "+e.Error()))
			}
			continue
		}
		try.Got++
		if out = append(out, *m); i == 0 && all {
			break
		}
	}
	return
}

func (s Source) group(ctx context.Context, wal, first string, names, volatile []string, budget time.Duration, step func(string)) (m *core.Mark, tried int, err error) {
	defer func() {
		if k := pgsum.State(err); k == "53300" { // 연결 자리가 없다. 업무가 먼저다
			err = errFull
		}
	}()
	c, err := s.dial(ctx, home)
	if err != nil {
		return
	}
	defer c.Close()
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
	ctx, off := s.watch(ctx, vs)
	defer func() {
		if e := context.Cause(ctx); err != nil && e != nil { // 연결을 끊은 까닭은 감시가 안다
			err = e
		}
		off()
	}()
	for end := time.Now().Add(budget); ctx.Err() == nil && (tried == 0 || time.Now().Before(end)); {
		tried++
		if m, err = s.attempt(ctx, c, vs, wal, first, tried%20 == 1); err != nil {
			return nil, tried, err
		}
		if m != nil {
			return m, tried, s.count(ctx, vs, m, volatile, step)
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

// plain 은 받아 둔 조각을 옆의 새 폴더에 .partial을 뗀 이름으로 이어 붙인다(복사하지 않는다). pg_waldump는 그 이름만 읽는다.
func plain(wal string) (d, timeline string, err error) {
	return plainTimeline(wal, "")
}

func plainTimeline(wal, only string) (d, timeline string, err error) {
	if d, err = os.MkdirTemp(filepath.Dir(wal), "look-"); err != nil {
		return
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(d)
		}
	}()
	l, err := os.ReadDir(wal)
	if err != nil {
		return
	}
	// pg_waldump는 --timeline으로 거르기 전에 디렉터리에서 처음 만난
	// 조각의 머리를 읽는다. Tail에서는 검산한 시간줄의 조각만 노출한다.
	if only != "" {
		n, err := strconv.ParseUint(only, 10, 32)
		if err != nil {
			return d, "", err
		}
		only = fmt.Sprintf("%08X", n)
	}
	tli := ""
	for _, e := range l { // 그사이 다 차서 이름이 바뀌었을 수 있다
		n := strings.TrimSuffix(e.Name(), ".partial")
		if segment(n) && strings.HasPrefix(n, only) {
			if os.Link(filepath.Join(wal, e.Name()), filepath.Join(d, n)) != nil {
				_ = os.Link(filepath.Join(wal, n), filepath.Join(d, n))
			}
			tli = max(tli, n[:8])
		}
	}
	t, err := strconv.ParseUint(tli, 16, 32)
	if err != nil {
		return d, "", errors.New("받아 둔 변경 기록이 없습니다")
	}
	return d, strconv.FormatUint(t, 10), nil
}

// committed 는 받아 둔 변경 기록의 두 자리 사이에서 끝났다고 적힌 작업들이다.
func (s Source) committed(ctx context.Context, wal string, from, to pgsum.LSN) (out []uint32, err error) {
	d, tli, err := plain(wal)
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(d)
	r, err := proc.Run(ctx, proc.Cmd{Path: filepath.Join(s.BinDir, "pg_waldump"), Env: []string{"LC_ALL=C"},
		Args: []string{"--path=" + d, "--timeline=" + tli, "--start=" + from.String(), "--end=" + to.String(), "--rmgr=Transaction"}})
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

// watch 는 표를 잠근 첫 순간부터 지켜본다. 우리 때문에 기다리는 작업이 하나라도 생기면 곧바로 손을 뗀다. 운영이 먼저다.
func (s Source) watch(parent context.Context, vs []*view) (context.Context, func()) {
	ctx, stop := context.WithCancelCause(parent)
	pids := []string{}
	for _, v := range vs {
		pids = append(pids, strconv.Itoa(int(v.c.PID())), strconv.Itoa(int(v.hold.PID())))
	}
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		c, err := s.dial(ctx, home)
		if err != nil {
			stop(fmt.Errorf("%w: 기다리는 작업이 있는지 보지 못했습니다", ErrBusy))
			return
		}
		defer c.Close()
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
			// 잠금을 기다리는 우리 뒤에 줄을 선 것도 센다. 우리끼리 기다리는 것은 뺀다
			n, err := c.One(ctx, `select count(*)::text from pg_stat_activity where pid <> all($1::int[]) and wait_event_type='Lock' and pg_blocking_pids(pid) && $1::int[]`, "{"+strings.Join(pids, ",")+"}")
			if err != nil && ctx.Err() == nil {
				stop(fmt.Errorf("%w: 기다리는 작업이 있는지 보지 못했습니다", ErrBusy))
			} else if err == nil && n != "0" {
				stop(errYield)
			}
		}
	}()
	return ctx, func() { stop(nil); <-gone }
}

// count 는 DB마다 차례로 센다.
func (s Source) count(ctx context.Context, vs []*view, m *core.Mark, volatile []string, step func(string)) error {
	for _, v := range vs {
		d, err := pgsum.Sum(ctx, v.c, v.db, volatile, step)
		if err != nil {
			return err
		}
		if err := v.c.Exec(ctx, `commit`); err != nil {
			return err
		}
		v.c.Close() // 다 센 DB에서는 바로 나온다
		v.hold.Close()
		m.DBs = append(m.DBs, d)
	}
	return nil
}
