package app

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	win "golang.org/x/sys/windows"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine/kopia"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform/windows"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/s3"
)

// 되살리는 엔진은 쓰기 울타리 안에서 돈다. 그런데 울타리를 친 프로그램은 Windows가 공유 폴더에 들여보내지 않는다(두 겹이 저마다 막는다. TestFenceReadsShare).
// 울타리를 빼면 안 된다: 노아의 주인은 공유 폴더의 저장소를 마음대로 바꿀 수 있고 암호도 안다. 위험한 이름을 넣은 사본으로 바꿔치면, 시스템의 힘으로 도는 엔진이 아무 데나 쓰게 된다.
// 그래서 저장소를 우리만 쓰는 폴더로 먼저 받아 온 다음 울타리 안에서 되살린다.

type overShare struct {
	engine.Engine
	work, tempTag string
	join          func(string) error // 공유 폴더면 맡긴 계정으로 먼저 잇는다. PC를 켠 뒤 처음 하는 일이 "목록 보기"일 수도 있다
}

func (e overShare) Open(ctx context.Context, r engine.Repo, s engine.Secrets, o engine.OpenOpts) (engine.Session, error) {
	if !r.S3() {
		if err := e.join(r.Path); err != nil {
			return nil, err
		}
	}
	x, err := e.Engine.Open(ctx, r, s, o)
	if err != nil {
		return nil, err
	}
	return winSession{x, e, r, s, o}, nil
}

type winSession struct {
	engine.Session
	e overShare
	r engine.Repo
	s engine.Secrets
	o engine.OpenOpts
}

func (x winSession) Backup(ctx context.Context, b engine.BackupSpec, p engine.Progress) (engine.Snapshot, error) {
	return kopia.LongBackup(ctx, x.Session, b, p)
}

// S3의 용량 오류도 5xx로 올 수 있다. 회선 문제로 안내하면
// 자리를 비우지 않은 채 같은 복사를 계속 시도하게 된다.
func (x winSession) CopyTo(ctx context.Context, dst engine.Repo, sec engine.Secrets, limits engine.Limits, p engine.Progress) (engine.CopyStats, error) {
	stats, err := x.Session.CopyTo(ctx, dst, sec, limits, p)
	// 저장소가 연결을 끊은 경우에만 한 번 새 연결로 목록부터 다시 본다.
	// 이미 받은 조각은 공통 엔진이 건너뛴다. 종료 요청, 권한, 용량과 충돌은 재시도하지 않는다.
	if errors.Is(err, engine.ErrUnreachable) && (errors.Is(err, win.WSAECONNRESET) || errors.Is(err, win.WSAECONNABORTED) || errors.Is(err, io.ErrUnexpectedEOF)) {
		select {
		case <-ctx.Done():
			return stats, ctx.Err()
		case <-time.After(time.Second):
		}
		progress := p
		if p != nil {
			offset := stats.Bytes
			progress = func(n, total int64) {
				if total > 0 {
					total += offset
				}
				p(n+offset, total)
			}
		}
		next, e := x.Session.CopyTo(ctx, dst, sec, limits, progress)
		next.Blobs += stats.Blobs
		next.Bytes += stats.Bytes
		next.Already = stats.Already
		stats, err = next, e
	}
	var response *s3.Error
	if errors.As(err, &response) && (response.Status == 507 || response.Code == "XMinioStorageFull" || response.Code == "QuotaExceeded") {
		return stats, engine.ErrFull
	}
	return stats, err
}

func (x winSession) Restore(ctx context.Context, id, sub string, into engine.EmptyDir, p engine.Progress) (engine.RestoreStats, error) {
	if x.r.S3() || windows.ShareOf(x.r.Path) == "" {
		return x.Session.Restore(ctx, id, sub, into, p)
	}
	tmp, err := os.MkdirTemp(x.e.work, "copy-"+x.e.tempTag)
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

// openWindows 는 공통의 Open에, 공유 폴더에서 되살리는 길과 뺄 것이 많은 백업을 더한 것이다.
func openWindows(o Options) (*App, error) {
	a, err := Open(o)
	if err == nil {
		if err := a.readLoad(); err != nil {
			_ = a.Close()
			return nil, err
		}
		a.plat = windowsDrill{a.plat, kopia.Engine{Path: a.o.Engine, TempDir: a.path("tmp"), TempTag: a.tempTag}}
		a.eng = overShare{a.eng, a.path("work"), a.tempTag, a.reach}
	}
	return a, err
}
