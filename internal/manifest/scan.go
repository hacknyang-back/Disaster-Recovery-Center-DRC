package manifest

import (
	"context"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/workload"
	"io/fs"
	"runtime"
	"time"
)

// 각 순회마다 새 핸들로 변경 시각을 읽는다. 경로 정렬과 누락 판정은 한 곳에서
// 유지한다. 디렉터리 오류를 앞의 항목보다 먼저 처리하지 않는다.
func scan(ctx context.Context, root string, s core.Scope, live []string, visit func(string, string, fs.FileInfo, error, int64), skip func(string)) error {
	type row struct {
		rel, p string
		i      fs.FileInfo
		err    error
		chg    int64
	}
	var batch []row
	measure := workload.Get(ctx).Measure
	var started time.Time
	reset := func() {
		if measure != nil {
			started = time.Now()
		}
	}
	elapsed := func() {
		if measure != nil {
			measure("enumerate_ns", time.Since(started).Nanoseconds())
		}
	}
	flush := func() {
		if len(batch) == 0 {
			return
		}
		if workload.Parallel(ctx, len(batch), func(_, k int) {
			v := &batch[k]
			if v.err == nil && v.i != nil && !v.i.IsDir() {
				end := workload.Time(ctx, "change_ns")
				v.chg = ctime(v.i)
				end()
			}
		}) == nil {
			for _, v := range batch {
				visit(v.rel, v.p, v.i, v.err, v.chg)
			}
		}
		clear(batch)
		batch = batch[:0]
	}
	reset()
	err := walk(root, s, live, func(rel, p string, i fs.FileInfo, err error) {
		elapsed()
		if runtime.GOOS != "windows" {
			var c int64
			if i != nil && !i.IsDir() {
				c = ctime(i)
			}
			visit(rel, p, i, err, c)
		} else {
			batch = append(batch, row{rel, p, i, err, 0})
			if len(batch) >= 256 {
				flush()
			}
		}
		reset()
	}, skip)
	elapsed()
	if err != nil {
		return err
	}
	flush()
	return ctx.Err()
}
