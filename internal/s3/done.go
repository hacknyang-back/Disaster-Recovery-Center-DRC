package s3

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
)

// Done 은 복사가 끝날 때마다 남기는 완료 표시다. 시각은 여기에 적은 것이 아니라 저장소가 이 파일에 붙인 것을 믿는다.
type Done struct {
	Format string         `json:"format"`
	At     time.Time      `json:"at"`
	Copies []core.SnapRef `json:"copies"`
}

// Dones 는 완료 표시들이 놓인 때(새것부터)와, 항목마다 다른 장소에 있어야 할 가장 새 전체 사본(want)과 변경 기록(logs)이다.
// 올리는 열쇠를 훔친 사람은 거짓 표시를 올릴 수 있다. 그러므로 이것으로는 "더 새 것이 있었다"고 의심만 하고, 됐다고 하지 않는다.
func Dones(ctx context.Context, r engine.Repo, read engine.Secrets) (times []time.Time, want, logs map[string]core.SnapRef, err error) {
	r.Prefix = Beside(r.Prefix, "done")
	c := New(r, read)
	defer c.Close()
	var l []Object
	first := map[string]int{}
	err = c.Versions(ctx, "", func(o Object) error {
		if o.Hidden {
			return nil
		}
		if i, ok := first[o.Name]; !ok {
			first[o.Name] = len(l)
			l = append(l, o)
		} else if !o.Mod.After(l[i].Mod) { // 덮었으면 처음 판
			l[i] = o
		}
		return nil
	})
	if err != nil {
		return
	}
	slices.SortFunc(l, func(a, b Object) int { return b.Mod.Compare(a.Mod) })
	want, logs = map[string]core.SnapRef{}, map[string]core.SnapRef{}
	next := time.Duration(0) // 모두 읽지 않는다. 가장 새것과, 갈수록 뜸하게 옛것을 본다. 공격한 뒤에 올라간 표시에는 지워진 사본이 없다
	for _, o := range l {
		times = append(times, o.Mod)
		if l[0].Mod.Sub(o.Mod) < next {
			continue
		}
		next = max(next*2, time.Hour)
		b, err := c.Get(ctx, o.Name, o.Version, 4<<20)
		if ctx.Err() != nil {
			return nil, nil, nil, ctx.Err()
		}
		var d Done
		if err != nil || json.Unmarshal(b, &d) != nil {
			continue
		}
		for _, q := range d.Copies {
			to := want
			if q.Kind == engine.KindLog {
				to = logs
			}
			if core.ValidID(q.Item) && q.Snapshot != "" && q.AsOf.After(to[q.Item].AsOf) && !q.AsOf.After(o.Mod.Add(5*time.Minute)) {
				to[q.Item] = q
			}
		}
	}
	return
}
