package app

import (
	"context"
	"os"
	"path/filepath"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform/windows"
)

// 되살리는 엔진은 쓰기 울타리 안에서 돈다. 그런데 울타리를 친 프로그램은 Windows가 공유 폴더에 들여보내지 않는다(두 겹이 저마다 막는다. TestFenceReadsShare).
// 울타리를 빼면 안 된다: 노아의 주인은 공유 폴더의 저장소를 마음대로 바꿀 수 있고 암호도 안다. 위험한 이름을 넣은 사본으로 바꿔치면, 시스템의 힘으로 도는 엔진이 아무 데나 쓰게 된다.
// 그래서 저장소를 우리만 쓰는 폴더로 먼저 받아 온 다음 울타리 안에서 되살린다.

type overShare struct {
	engine.Engine
	work string
}

func (e overShare) Open(ctx context.Context, r engine.Repo, s engine.Secrets, o engine.OpenOpts) (engine.Session, error) {
	x, err := e.Engine.Open(ctx, r, s, o)
	if err != nil || windows.ShareOf(r.Path) == "" {
		return x, err
	}
	return shareSession{x, e, r, s, o}, nil
}

type shareSession struct {
	engine.Session
	e overShare
	r engine.Repo
	s engine.Secrets
	o engine.OpenOpts
}

func (x shareSession) Restore(ctx context.Context, id, sub string, into engine.EmptyDir, p engine.Progress) (engine.RestoreStats, error) {
	tmp, err := os.MkdirTemp(x.e.work, "copy-")
	if err != nil {
		return engine.RestoreStats{}, err
	}
	defer os.RemoveAll(tmp)
	r, o := x.r, x.o
	r.Path, o.ReadOnly, o.CacheDir = filepath.Join(tmp, "s"), true, ""
	if err := windows.Bring(ctx, x.r.Path, r.Path); err != nil {
		return engine.RestoreStats{}, err
	}
	y, err := x.e.Engine.Open(ctx, r, x.s, o)
	if err != nil {
		return engine.RestoreStats{}, err
	}
	defer y.Close()
	return y.Restore(ctx, id, sub, into, p)
}

// openWindows 는 공통의 Open에 공유 폴더에서 되살리는 길을 더한 것이다.
func openWindows(o Options) (*App, error) {
	a, err := Open(o)
	if err == nil {
		a.eng = overShare{a.eng, a.path("work")}
	}
	return a, err
}
