package s3

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
)

// whole 은 조각 하나가 아니라 저장소 전체의 탈인지다. 조각 하나의 탈로 나머지의 잠금 늘리기를 멈추지 않는다.
func whole(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, engine.ErrUnreachable) || errors.Is(err, ErrKey) || errors.Is(err, ErrClock)
}

// again 은 잠깐 바쁘거나 끊긴 것을 몇 번 다시 해 본다.
func again[T any](ctx context.Context, f func() (T, error)) (v T, err error) {
	for try := 1; ; try++ {
		if v, err = f(); !errors.Is(err, engine.ErrUnreachable) || try >= 4 {
			return
		}
		select {
		case <-time.After(time.Duration(try) * time.Second):
		case <-ctx.Done():
			return v, ctx.Err()
		}
	}
}

// known은 우리가 올린 이름들이다(engine.Sent). 그 밖의 조각이 섞여 있으면 남이 손댄 것이다. 엔진은 새 색인을 보면 믿는다.
// 올리는 열쇠만 훔쳐도, 덮거나 숨기지 않고 가짜 색인을 더해 진짜를 못 찾게 할 수 있다. nil이면 보지 않는다.
//
// Keep 은 잠금 지기다(DESIGN 7.4). 모든 조각의 처음 판을 보고, 남은 날이 below보다 적으면 days로 늘린다.
//
// 처음 판을 지키는 까닭: 남이 같은 이름으로 쓰레기를 덮으면 가장 새 판은 쓰레기다. 새 판만 늘리면 진짜가 먼저 풀린다.
// 숨겨진 것도 늘린다. 안 늘리면 모두 숨기고 잠금이 끝나기를 기다릴 수 있다.
func Keep(ctx context.Context, r engine.Repo, read, lock engine.Secrets, days, below int, now time.Time, known map[string]bool, p engine.Progress) (v core.CheckValue, err error) {
	type piece struct {
		first  Object
		vers   []Object
		all    []Object // 숨김 표시까지
		hidden bool
	}
	c, k := New(r, read), New(r, lock)
	defer c.Close()
	defer k.Close()
	all := map[string]*piece{}
	err = c.Versions(ctx, "", func(o Object) error {
		if !ours.MatchString(o.Name) { // 남이 올린 쓰레기의 잠금까지 늘려 요금을 키우지 않는다
			return nil
		}
		q := all[o.Name]
		if q == nil {
			q = &piece{}
			all[o.Name] = q
		}
		q.all = append(q.all, o)
		if o.Hidden {
			q.hidden = q.hidden || o.Latest
			return nil
		}
		// 목록은 새 판부터 준다. 시각이 같으면 뒤에 나온 것이 더 옛것이다
		if len(q.vers) == 0 || !o.Mod.After(q.first.Mod) {
			q.first = o
		}
		q.vers = append(q.vers, o)
		return nil
	})
	if err != nil {
		return
	}
	now = now.Add(c.Skew()) // 잠금은 저장소의 시계로 풀린다. 이 컴퓨터의 시계가 늦으면 이미 풀린 것을 잠겼다고 보게 된다
	var mu sync.Mutex
	var wg sync.WaitGroup
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	work := make(chan Object)
	done := int64(0)
	want := now.Add(time.Duration(days) * 24 * time.Hour)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for o := range work {
				l, err := again(ctx, func() (Lock, error) { return k.Lock(ctx, o.Name, o.Version) })
				if whole(err) {
					stop(err)
					return
				}
				open := l.Mode != "COMPLIANCE" || !l.Until.After(now)
				short := open || l.Until.Sub(now) < time.Duration(below)*24*time.Hour
				if short {
					l, err = again(ctx, func() (Lock, error) {
						if err := k.Extend(ctx, o.Name, o.Version, want); err != nil {
							return l, err
						}
						return k.Lock(ctx, o.Name, o.Version) // 됐다는 말만 믿지 않고 다시 읽는다
					})
					if whole(err) {
						stop(err)
						return
					}
					open = l.Mode != "COMPLIANCE" || !l.Until.After(now)
					short = err != nil || l.Until.Sub(now) < time.Duration(below)*24*time.Hour
				}
				mu.Lock()
				if open {
					v.Unlocked++
				}
				if short {
					v.Unextended++
				}
				if v.Floor.IsZero() || l.Until.Before(v.Floor) {
					v.Floor = l.Until
				}
				if done++; p != nil {
					p(done, int64(len(all)))
				}
				mu.Unlock()
			}
		}()
	}
feed:
	for n, q := range all {
		if known != nil && !known[n] && len(q.vers) > 0 && q.vers[0].Mod.After(v.Touched) {
			v.Touched, v.Strange = q.vers[0].Mod, v.Strange+1
		} else if known != nil && !known[n] {
			v.Strange++
		}
		if at := foreign(q.all); at.After(v.Touched) {
			v.Touched = at
		}
		if q.hidden || len(q.vers) == 0 {
			v.Hidden++
		}
		if len(q.vers) > 1 {
			v.Second++
		}
		if len(q.vers) > 0 {
			v.Objects++
		}
		// 처음 판과 가장 새 판을 지킨다. 덮은 쓰레기를 수없이 만들어 요금을 늘리는 장난은 따라가지 않는다
		for i, o := range q.vers {
			if o != q.first && i > 0 {
				continue
			}
			select {
			case work <- o:
			case <-ctx.Done():
				break feed
			}
		}
	}
	close(work)
	wg.Wait()
	if err = context.Cause(ctx); err != nil {
		return
	}
	v.OK = v.Unextended == 0 && v.Unlocked == 0 && v.Objects > 0
	return v, nil
}
