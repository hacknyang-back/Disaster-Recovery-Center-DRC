package mysrc

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/mylog"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/mysum"
)

// ErrBusy 는 정한 시간 안에 비교할 수 있는 순간을 찾지 못한 것이다.
var ErrBusy = errors.New("비교할 수 있는 기준점을 얻지 못했습니다")

var errYield = fmt.Errorf("%w: 운영의 작업이 기다려서 그만뒀습니다", ErrBusy)

// errStall 은 모든 표를 잠그려다 못 하고 물러난 것이다. 기다리는 동안 쓰기가 멈췄으므로 여러 번 되풀이하지 않는다.
var errStall = fmt.Errorf("%w: 잠그지 못했습니다", ErrBusy)

const stalls = 3 // 백업 한 번에 물러나는 횟수

// moved 는 이 DB의 구조가 세는 동안 바뀌었다는 것이다.
type moved struct{ db string }

func (m moved) Error() string { return "세는 동안 " + m.db + "의 구조가 바뀌었습니다" }

// Mark 는 비교할 순간을 붙잡아 그 순간의 표를 모두 센다(DESIGN 6.3).
//
//  1. 모든 DB의 구조를 읽어 둔다
//  2. 읽기 전용으로 한 순간의 모습을 붙잡고, 그 모습이 변경 기록의 어느 자리인지 안다.
//     MariaDB는 서버가 그 자리를 알려 준다(binlog_snapshot_*). 아무것도 멈추지 않는다.
//     MySQL은 알려 주지 않으므로, 모든 표를 잠깐 잠그고 그동안 자리를 읽는다
//  3. 표를 센다. 한 표를 다 세면 놓아 준다
//  4. 구조를 다시 읽는다. 처음과 다르면 그 DB는 견주지 못한 것이다
func (s Source) Mark(ctx context.Context, dir string, volatile []string, budget time.Duration, step func(string)) (out []core.Mark, none []string, try core.MarkTry, err error) {
	bad := map[string]int{} // DB마다 구조가 바뀐 횟수
	end := time.Now().Add(budget)
	var why error
	stalled := 0
	for try.Tried == 0 || time.Now().Before(end) {
		try.Tried++
		var skip []string
		for d, n := range bad {
			if n >= 2 {
				skip = append(skip, d)
			}
		}
		m, e := s.attempt(ctx, dir, volatile, skip, step)
		if ctx.Err() != nil {
			return nil, nil, try, ctx.Err()
		}
		if e == nil {
			slices.Sort(skip)
			try.Got++
			for _, d := range skip {
				try.Why = append(try.Why, d+": "+moved{d}.Error())
			}
			return []core.Mark{*m}, skip, try, nil
		}
		var mv moved
		if why = e; errors.As(e, &mv) {
			bad[mv.db]++
		} else if !errors.Is(e, ErrBusy) {
			break
		}
		wait := time.Second
		if errors.Is(e, errStall) {
			if stalled++; stalled >= stalls {
				break
			}
			wait = time.Duration(stalled*stalled) * 5 * time.Second
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
		}
	}
	// 기준점을 못 얻는 것은 백업의 실패가 아니다. 까닭을 적고 "비교 못 함"으로 남긴다
	try.Why = append(try.Why, fmt.Sprintf("%.300s", why))
	c, e := s.dial(ctx)
	if e != nil {
		return nil, nil, try, e
	}
	defer c.Close()
	none, err = mysum.Databases(ctx, c)
	return nil, none, try, err
}

func (s Source) attempt(ctx context.Context, dir string, volatile, skip []string, step func(string)) (*core.Mark, error) {
	c, err := s.dial(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	if err := mysum.Fix(ctx, c); err != nil {
		return nil, err
	}
	names, err := mysum.Databases(ctx, c)
	if err != nil {
		return nil, err
	}
	names = slices.DeleteFunc(names, func(n string) bool { return slices.Contains(skip, n) })
	schema := func() (map[string][]core.TableSum, error) {
		out := map[string][]core.TableSum{}
		for _, n := range names {
			l, err := mysum.Schema(ctx, c, n)
			if errors.Is(err, mysum.ErrMoved) {
				return nil, moved{n}
			}
			if err != nil {
				return nil, fmt.Errorf("%s의 구조: %w", n, err)
			}
			out[n] = l
		}
		return out, nil
	}
	before, err := schema()
	if err != nil {
		return nil, err
	}
	var at mylog.Pos
	if c.Maria {
		at, err = freezeMaria(ctx, c)
	} else {
		at, err = s.freezeMySQL(ctx, c)
	}
	if err != nil {
		return nil, err
	}
	m := &core.Mark{Name: core.NewID("drc_m"), LSN: at.String()}
	_, when, err := now(ctx, c)
	if err != nil {
		return nil, err
	}
	m.At = when
	if err := arrived(ctx, dir, at, 20*time.Second); err != nil {
		return nil, err
	}
	var table atomic.Pointer[string]
	watching, off := s.watch(ctx, c, &table)
	defer off()
	for _, n := range names {
		l, err := mysum.Sum(watching, c, n, volatile, func(db, name string) {
			if table.Store(&name); step != nil {
				step(db + ": " + name)
			}
		})
		if e := context.Cause(watching); e != nil && ctx.Err() == nil {
			return nil, e
		}
		if errors.Is(err, mysum.ErrMoved) {
			return nil, moved{n}
		}
		if err != nil {
			return nil, err
		}
		m.DBs = append(m.DBs, core.DBSum{Name: n, Tables: l})
	}
	if err := c.Exec(ctx, `commit`); err != nil {
		return nil, err
	}
	if n, err := mysum.Databases(ctx, c); err != nil {
		return nil, err
	} else if n = slices.DeleteFunc(n, func(n string) bool { return slices.Contains(skip, n) }); !slices.Equal(n, names) {
		return nil, fmt.Errorf("%w: 세는 동안 DB가 생기거나 없어졌습니다", ErrBusy)
	}
	after, err := schema()
	if err != nil {
		return nil, err
	}
	for i := range m.DBs {
		d := &m.DBs[i]
		if !slices.Equal(before[d.Name], after[d.Name]) {
			return nil, moved{d.Name}
		}
		d.Schema = after[d.Name]
	}
	return m, nil
}

// freezeMaria 는 순간을 붙잡고, 그 모습에 꼭 맞는 변경 기록의 자리를 서버에게 듣는다. 아무도 기다리지 않는다.
func freezeMaria(ctx context.Context, c *mysum.Conn) (p mylog.Pos, err error) {
	if err = c.Exec(ctx, `start transaction with consistent snapshot, read only`); err != nil {
		return
	}
	rows, err := c.Rows(ctx, `show status where variable_name in ('binlog_snapshot_file','binlog_snapshot_position')`)
	if err != nil {
		return
	}
	v := map[string]string{}
	for _, r := range rows {
		v[r[0]] = r[1]
	}
	return mylog.ParsePos(v["Binlog_snapshot_file"] + ":" + v["Binlog_snapshot_position"])
}

// stallMax 는 MySQL에서 모든 표를 잠그려고 기다리는 가장 긴 시간이다. 넘으면 그만두고 나중에 다시 한다.
const stallMax = 300 * time.Millisecond

// freezeMySQL 은 모든 표를 잠깐 잠그고, 그동안 순간을 붙잡고 자리를 읽는다.
// 오래 도는 물음이 하나라도 있으면 시작하지 않는다: 잠그려는 우리가 그 뒤에 서고, 뒤에 온 업무가 모두 우리 뒤에 선다.
func (s Source) freezeMySQL(ctx context.Context, c *mysum.Conn) (p mylog.Pos, err error) {
	l, err := s.dial(ctx)
	if err != nil {
		return
	}
	defer l.Close() // 어떻게 끝나든 잠금이 풀린다
	k, err := s.dial(ctx)
	if err != nil {
		return
	}
	defer k.Close()
	if err = l.Exec(ctx, `set session lock_wait_timeout=1`); err != nil {
		return
	}
	n, err := k.One(ctx, `select count(*) from performance_schema.processlist where command in ('Query','Execute') and time>=1 and id not in (?,?,?)`, l.ID(), k.ID(), c.ID())
	if err != nil {
		return
	}
	if n != "0" {
		return p, fmt.Errorf("%w: 오래 도는 물음이 있어 잠그지 않았습니다", ErrBusy)
	}
	stop := time.AfterFunc(stallMax, func() { // 서버가 스스로 그만두지 않아도 우리가 끊는다
		_ = k.Exec(context.Background(), "kill "+strconv.FormatUint(l.ID(), 10))
	})
	defer stop.Stop()
	t0 := time.Now()
	defer func() { // 잠그려고 한 번이라도 줄을 섰으면, 어디서 틀어졌든 세 번 가운데 하나로 센다
		if err != nil && ctx.Err() == nil && !errors.Is(err, errStall) {
			err = fmt.Errorf("%w: %v", errStall, err)
		}
	}()
	if err = l.Exec(ctx, `flush tables with read lock`); err != nil {
		if ctx.Err() == nil {
			err = fmt.Errorf("%w. %.0f밀리초를 기다리고 그만뒀습니다(%v)", errStall, float64(time.Since(t0).Milliseconds()), err)
		}
		return
	}
	if err = c.Exec(ctx, `start transaction with consistent snapshot, read only`); err != nil {
		return
	}
	if p, err = position(ctx, l); err != nil {
		return p, fmt.Errorf("%w: %v", ErrBusy, err)
	}
	// 풀렸다는 답이 와야 끝까지 잠겨 있었던 것이다. 가운데에 끊겼으면 자리와 모습이 어긋날 수 있다
	if err = l.Exec(ctx, `unlock tables`); err != nil {
		return p, fmt.Errorf("%w: %v", ErrBusy, err)
	}
	return p, nil
}

// watch 는 세는 동안, 우리가 읽고 있는 표를 기다리는 작업이 있는지 본다. 있으면 곧바로 손을 뗀다. 기다리는 작업 뒤에 업무가 모두 줄을 서기 때문이다.
func (s Source) watch(parent context.Context, me *mysum.Conn, table *atomic.Pointer[string]) (context.Context, func()) {
	ctx, stop := context.WithCancelCause(parent)
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		c, err := s.dial(ctx)
		if err != nil {
			stop(fmt.Errorf("%w: 기다리는 작업이 있는지 보지 못했습니다", ErrBusy))
			return
		}
		defer c.Close()
		from := "performance_schema.processlist"
		if c.Maria {
			from = "information_schema.processlist"
		}
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(500 * time.Millisecond):
			}
			t := table.Load()
			if t == nil {
				continue
			}
			n, err := c.One(ctx, `select count(*) from `+from+` where id<>? and (state in ('Waiting for table flush','Waiting for global read lock','Waiting for backup lock') or state like 'Waiting for table metadata lock%' and locate(convert(? using utf8mb4), convert(coalesce(info,'') using utf8mb4))>0)`, me.ID(), *t)
			if err != nil && ctx.Err() == nil {
				stop(fmt.Errorf("%w: 기다리는 작업이 있는지 보지 못했습니다", ErrBusy))
			} else if err == nil && n != "0" {
				stop(errYield)
			}
		}
	}()
	return ctx, func() { stop(nil); <-gone }
}
