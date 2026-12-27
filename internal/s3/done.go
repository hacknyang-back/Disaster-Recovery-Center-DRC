package s3

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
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

// Mark 는 저장소에 놓인 완료 표시 하나다. At은 저장소가 붙인 때, Newest는 그때 다른 장소에 있던 가장 새 자료의 때다(항목마다. 사무실의 시계).
type Mark struct {
	At     time.Time
	Newest map[string]core.SnapRef
}

const maxMarks = 20000 // 한 시간에 하나씩 두 해 치가 넘는다

// ErrFlood 는 완료 표시가 너무 많아 모두 보지 못했다는 뜻이다. 진짜 표시를 거짓 표시로 파묻은 것일 수 있다.
var ErrFlood = errors.New("완료 표시가 너무 많아 모두 보지 못했습니다")

// Dones 는 완료 표시들이다(새것부터). 골라 읽지 않고 모두 읽는다. 골라 읽으면 진짜 표시 바로 뒤에 거짓 표시를 올려 가릴 수 있다.
// 올리는 열쇠를 훔친 사람은 거짓 표시를 올릴 수 있다. 그러므로 이것으로는 "더 새 것이 있었다"고 의심만 하고, 됐다고 하지 않는다.
func Dones(ctx context.Context, r engine.Repo, read engine.Secrets) (out []Mark, err error) {
	r.Prefix = Beside(r.Prefix, "done")
	c := New(r, read)
	defer c.Close()
	var l []Object
	first, flood := map[string]int{}, false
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
	if len(l) > maxMarks {
		l, flood = l[:maxMarks], true
	}
	out = make([]Mark, len(l))
	errs := make([]error, len(l))
	var w sync.WaitGroup
	gate := make(chan struct{}, 16)
	for i, o := range l {
		out[i].At = o.Mod
		gate <- struct{}{}
		w.Go(func() {
			defer func() { <-gate }()
			out[i].Newest, errs[i] = c.mark(ctx, o)
		})
	}
	w.Wait()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err = errors.Join(errs...); err == nil && flood {
		err = ErrFlood
	}
	return
}

func (c *Client) mark(ctx context.Context, o Object) (map[string]core.SnapRef, error) {
	b, err := c.Get(ctx, o.Name, o.Version, 4<<20)
	if err != nil {
		return nil, err
	}
	var d Done
	if json.Unmarshal(b, &d) != nil || d.At.Sub(o.Mod).Abs() > 24*time.Hour { // 시계가 하루 넘게 틀리면 적힌 때를 쓸 수 없다
		return nil, nil
	}
	m := map[string]core.SnapRef{}
	for _, q := range d.Copies {
		// 그 표시를 적은 시계로 견준다. 저장소의 시계와 견주면, 사무실의 시계가 조금 빠르기만 해도 표시를 모두 버린다
		ahead := 5 * time.Minute
		if q.Kind != "folder" { // DB의 때는 DB 서버의 시계다
			ahead = 24 * time.Hour
		}
		if core.ValidID(q.Item) && q.AsOf.After(m[q.Item].AsOf) && !q.AsOf.After(d.At.Add(ahead)) {
			m[q.Item] = q
		}
	}
	return m, nil
}
