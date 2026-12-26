package s3

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
)

// Keep 은 잠금 지기다(DESIGN 7.4). 모든 조각의 처음 판을 보고, 남은 날이 below보다 적으면 days로 늘린다.
//
// 처음 판을 지키는 까닭: 남이 같은 이름으로 쓰레기를 덮으면 가장 새 판은 쓰레기다. 새 판만 늘리면 진짜가 먼저 풀린다.
// 숨겨진 것도 늘린다. 안 늘리면 모두 숨기고 잠금이 끝나기를 기다릴 수 있다.
func Keep(ctx context.Context, r engine.Repo, read, lock engine.Secrets, days, below int, now time.Time, p engine.Progress) (v core.CheckValue, err error) {
	type piece struct {
		first  Object
		vers   []Object
		hidden bool
	}
	c, k := New(r, read), New(r, lock)
	defer c.Close()
	defer k.Close()
	all := map[string]*piece{}
	err = c.Versions(ctx, "", func(o Object) error {
		q := all[o.Name]
		if q == nil {
			q = &piece{}
			all[o.Name] = q
		}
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
	now = now.Add(c.Skew) // 잠금은 저장소의 시계로 풀린다. 이 컴퓨터의 시계가 늦으면 이미 풀린 것을 잠겼다고 보게 된다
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
				l, err := k.Lock(ctx, o.Name, o.Version)
				if err != nil {
					stop(err)
					return
				}
				open := l.Mode != "COMPLIANCE" || !l.Until.After(now)
				short := open || l.Until.Sub(now) < time.Duration(below)*24*time.Hour
				if short {
					if err = k.Extend(ctx, o.Name, o.Version, want); err == nil { // 됐다는 말만 믿지 않고 다시 읽는다
						l, err = k.Lock(ctx, o.Name, o.Version)
					}
					if errors.Is(err, context.Canceled) {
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
	for _, q := range all {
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
