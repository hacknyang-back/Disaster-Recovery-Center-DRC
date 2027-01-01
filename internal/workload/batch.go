package workload

import (
	"context"
	"runtime"
	"sync"
)

// Parallel은 매번 지정한 범위 안의 항목만 처리한다. 정렬과 판정은 호출자가
// 일꾼 종료 후 원래 순서대로 한다. 중단된 작업의 일부 결과는 사용하지 않는다.
func Parallel(ctx context.Context, n int, fn func(worker, index int)) error {
	workers := min(4, runtime.GOMAXPROCS(0), n)
	if v := Get(ctx); v.Gentle || n < 32 {
		workers = 1
	} else if v.ProbeWorkers > 0 {
		workers = min(workers, v.ProbeWorkers)
	}
	run := func(w int) {
		for i := w; i < n && ctx.Err() == nil; i += workers {
			fn(w, i)
		}
	}
	if workers == 1 {
		run(0)
	} else {
		var wg sync.WaitGroup
		for w := range workers {
			wg.Go(func() { run(w) })
		}
		wg.Wait()
	}
	return ctx.Err()
}
