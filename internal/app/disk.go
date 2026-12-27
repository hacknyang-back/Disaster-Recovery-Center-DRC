package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
)

const worthIt = 64 << 20 // 버려도 이만큼이 안 나면 디스크가 찬 것은 우리가 받아 둔 변경 기록 탓이 아니다

// disk 는 path가 있는 디스크의 빈자리와, 거기에 남겨 둘 만큼이다. 지키는 DB와 같은 디스크면 더 남긴다: 다 차면 운영 DB가 죽는다.
func (a *App) disk(path string) (free, floor int64, shared, ok bool) {
	free, e1 := a.plat.FreeBytes(path)
	all, e2 := a.plat.DiskBytes(path)
	if e1 != nil || e2 != nil || all <= 0 {
		return
	}
	for _, it := range a.Target().Items {
		if it.DB == nil || it.DB.DataDir == "" {
			continue
		}
		for _, p := range []string{it.DB.DataDir, filepath.Join(it.DB.DataDir, "pg_wal")} {
			shared = shared || a.plat.SameDisk(p, path) == "yes"
		}
	}
	return free, core.DiskFloor(all, shared), shared, true
}

// tight 는 need를 쓰고 나면 빈자리가 모자라는지다. 우리만 쓰는 디스크는 own일 때만 본다.
func (a *App) tight(path string, need int64, own bool) bool {
	free, floor, shared, ok := a.disk(path)
	return ok && (shared || own) && free-need < floor
}

// spare 는 큰일을 하는 동안 1초마다 디스크를 본다. 운영 DB의 디스크가 모자라게 되면 그 일을 멈춘다.
// low는 우리가 조금만 쓰는 자리라, 바닥값의 1/3 밑일 때만 멈춘다. 우리가 잠깐 쓰는 자리 때문에 변경 기록 받기를 끊지 않게, 그런 일이 도는 동안에는 brake도 기다린다.
func (a *App) spare(ctx context.Context, low string, paths ...string) (context.Context, func(error) error) {
	ctx, stop := context.WithCancelCause(ctx)
	a.mu.Lock()
	a.heavy++
	a.mu.Unlock()
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		for t := time.NewTicker(time.Second); ; {
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
			}
			if low != "" {
				if free, floor, shared, ok := a.disk(low); ok && shared && free < floor/3 {
					stop(problem(core.ProbNoSpace))
				}
			}
			for _, p := range paths {
				if a.tight(p, 0, false) {
					stop(problem(core.ProbNoSpace))
				}
			}
		}
	}()
	return ctx, func(err error) error {
		full := errors.Is(context.Cause(ctx), problem(core.ProbNoSpace))
		stop(nil)
		<-gone
		a.mu.Lock()
		a.heavy--
		a.mu.Unlock()
		if err != nil && full {
			return problem(core.ProbNoSpace)
		}
		return err
	}
}

func size(dir string) (n int64) {
	_ = filepath.WalkDir(dir, func(_ string, e os.DirEntry, err error) error {
		if err == nil && e.Type().IsRegular() {
			if i, err := e.Info(); err == nil {
				n += i.Size()
			}
		}
		return nil
	})
	return
}

// brake 는 우리가 받아 둔 변경 기록이 디스크를 채우기 전에 받기를 그만두고 자리(슬롯)를 지운다. 시점 복구가 여기서 끊긴다.
// 받아 둔 것은 다음에 담을 때 저장소로 옮기고 치운다. 그때까지 버틸 수 없을 만큼 모자라면 그냥 버린다. 백업보다 운영이 먼저다.
func (a *App) brake(ctx context.Context, it core.Item) bool {
	if it.DB == nil {
		return false
	}
	free, floor, _, ok := a.disk(a.path("db"))
	if !ok || free >= floor {
		return false
	}
	held, last := size(a.wal(it.ID)), free < floor/3
	st, now := a.dbState(it.ID), ""
	if s, err := a.store(""); err == nil {
		now = s.ID
	}
	useless := st.Store != now || len(st.Bases) == 0 // 짝이 되는 전체 사본이 아직 없다. 담아도 되살릴 수 없고, 두면 백업할 자리만 막는다
	a.mu.Lock()
	if held < worthIt || !last && (a.heavy > 0 || free+held < floor) { // 버려도 모자라기는 마찬가지면 버리지 않는다
		a.mu.Unlock()
		return false
	}
	r := a.recv[it.ID]
	cut := r != nil && !r.broken
	if cut {
		r.broken, r.err = true, problem(core.ProbNoSpace)
		r.stop()
	}
	a.mu.Unlock()
	if cut {
		<-r.done
		if src, err := a.source(it); err == nil {
			ctx, stop := context.WithTimeout(ctx, 20*time.Second)
			_, _ = src.Leave(ctx) // 못 지워도 지킴이와 DB의 한도가 있다
			stop()
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if q := a.dbState(it.ID); q.Line != st.Line || q.Store != st.Store || a.heavy > 0 { // 자리를 지우는 사이에 백업이 새 줄을 시작했다
		useless = false
	}
	if last || useless {
		if l, err := os.ReadDir(a.wal(it.ID)); err == nil {
			for _, e := range l {
				_ = os.RemoveAll(filepath.Join(a.wal(it.ID), e.Name()))
			}
		}
	}
	return cut || last || useless
}

// brakeLoop 는 10초마다 본다. 변경 기록 담기가 오래 걸리는 동안에도 봐야 하므로 따로 돈다.
func (a *App) brakeLoop(ctx context.Context) {
	for t := time.NewTicker(10 * time.Second); ; {
		for _, it := range a.Target().Items {
			a.brake(ctx, it)
		}
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}
