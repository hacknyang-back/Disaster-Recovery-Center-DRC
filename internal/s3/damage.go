package s3

import (
	"context"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
)

// Damage 는 누가 지금의 모습을 건드렸는지다. 숨긴 것과, 처음과 다른 내용으로 덮은 것만 센다.
// 숨긴 것을 노아가 같은 내용으로 다시 올린 것은 다친 것이 아니다.
type Damage struct {
	Hidden, Covered int
	Before          time.Time // 이 시각의 모습은 아직 멀쩡하다. 저장소의 시계
	Last            time.Time // 멀쩡한 것 가운데 가장 나중에 올라온 때
}

func (d Damage) Any() bool { return d.Hidden+d.Covered > 0 }

func See(ctx context.Context, r engine.Repo, read engine.Secrets) (d Damage, err error) {
	type piece struct {
		first, last Object
		hidden      time.Time // 지금 숨겨져 있으면, 그 앞에 있던 판 다음의 첫 숨김
		open        bool
	}
	c := New(r, read)
	defer c.Close()
	all := map[string]*piece{}
	err = c.Versions(ctx, "", func(o Object) error {
		q := all[o.Name]
		if q == nil {
			q = &piece{}
			all[o.Name] = q
		}
		if o.Hidden {
			if o.Latest {
				q.open = true
			}
			if q.hidden.IsZero() || o.Mod.Before(q.hidden) {
				q.hidden = o.Mod
			}
			return nil
		}
		if o.Latest {
			q.last = o
		}
		if q.first.Version == "" || !o.Mod.After(q.first.Mod) {
			q.first = o
		}
		return nil
	})
	if err != nil {
		return
	}
	hurt := func(at time.Time) {
		if d.Before.IsZero() || at.Before(d.Before) {
			d.Before = at
		}
	}
	for _, q := range all {
		switch {
		case q.open:
			d.Hidden++
			hurt(q.hidden)
		case q.last.Version != q.first.Version && (q.last.Size != q.first.Size || q.last.Tag != q.first.Tag):
			d.Covered++
			hurt(q.last.Mod)
		case q.first.Mod.After(d.Last):
			d.Last = q.first.Mod
		}
	}
	if d.Any() {
		d.Before = d.Before.Add(-time.Second)
	}
	return
}
