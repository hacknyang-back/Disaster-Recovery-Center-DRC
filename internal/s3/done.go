package s3

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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

// Mark 는 저장소에 놓인 완료 표시 하나다. At은 저장소가 붙인 때, Copies는 그때 다른 장소에 있다고 적은 것이다(적힌 때는 사무실의 시계).
type Mark struct {
	At     time.Time
	Copies []core.SnapRef
}

const (
	maxMarks     = 50000     // 한 시간에 하나씩 다섯 해 치가 넘는다
	maxMarkSize  = 1 << 20   // 하나
	maxMarkBytes = 256 << 20 // 모두
)

// ErrMarks 는 완료 표시를 다 보지 못했다는 뜻이다. 진짜 표시를 거짓 표시로 파묻은 것일 수 있다.
var ErrMarks = errors.New("완료 표시를 다 보지 못했습니다")

// Dones 는 완료 표시들이다(새것부터). 골라 읽지 않고 모두 읽는다. 골라 읽으면 진짜 표시 바로 뒤에 거짓 표시를 올려 가릴 수 있다.
// 올리는 열쇠를 훔친 사람은 거짓 표시를 올릴 수 있다. 그러므로 이것으로는 "더 새 것이 있었다"고 의심만 하고, 됐다고 하지 않는다.
// 다 읽지 못해도 읽은 것은 준다.
func Dones(ctx context.Context, r engine.Repo, read engine.Secrets) (out []Mark, err error) {
	r.Prefix = Beside(r.Prefix, "done")
	c := New(r, read)
	defer c.Close()
	first := map[string]Object{}
	if _, err = again(ctx, func() (int, error) {
		clear(first)
		return 0, c.Versions(ctx, "", func(o Object) error {
			if q, ok := first[o.Name]; !o.Hidden && (!ok || !o.Mod.After(q.Mod)) { // 덮었으면 처음 판
				first[o.Name] = o
			}
			return nil
		})
	}); err != nil {
		return
	}
	l := slices.SortedFunc(maps.Values(first), func(a, b Object) int { return b.Mod.Compare(a.Mod) })
	missed, sum := 0, int64(0)
	if len(l) > maxMarks {
		if l[maxMarks/100].Mod.Sub(l[maxMarks].Mod) < 90*24*time.Hour { // 오래 써서 많은 것이면 석 달 앞의 표시는 없어도 된다. 짧은 사이에 몰려 있으면 누가 파묻은 것이다
			missed = len(l) - maxMarks
		}
		l = l[:maxMarks]
	}
	out = make([]Mark, len(l))
	errs := make([]error, len(l))
	var w sync.WaitGroup
	gate := make(chan struct{}, 32)
	for i, o := range l {
		out[i].At = o.Mod
		if sum += o.Size; o.Size > maxMarkSize || sum > maxMarkBytes {
			errs[i] = ErrMarks
			continue
		}
		gate <- struct{}{}
		w.Go(func() {
			defer func() { <-gate }()
			var d Done
			b, err := again(ctx, func() ([]byte, error) { return c.Get(ctx, o.Name, o.Version, maxMarkSize) })
			if err == nil {
				err = json.Unmarshal(b, &d)
			}
			for _, q := range d.Copies {
				if err == nil && core.ValidID(q.Item) && q.Snapshot != "" {
					out[i].Copies = append(out[i].Copies, q)
				}
			}
			errs[i] = err
		})
	}
	w.Wait()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var last error
	for _, e := range errs {
		if e != nil {
			missed, last = missed+1, e
		}
	}
	if missed > 0 {
		err = fmt.Errorf("%w(%d개). %v", ErrMarks, missed, last)
	}
	return
}
