package kopia

import (
	"context"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/proc"
)

// StageS3 는 시험 칸이 직접 닿지 못하는 저장소의 암호화된 조각을
// 빈 폴더에 받는다. 원격에서 온 이름을 처리하는 동안 쓰기 울타리를 친다.
func (e Engine) StageS3(ctx context.Context, r engine.Repo, sec engine.Secrets, at time.Time, into engine.EmptyDir) error {
	if !r.S3() {
		return engine.ErrNoRepo
	}
	s, err := e.Open(ctx, r, sec, engine.OpenOpts{ReadOnly: true, At: at})
	if err != nil {
		return err
	}
	defer s.Close()
	if err := into.Recheck(); err != nil {
		return err
	}
	x := s.(*session)
	_, _, err = x.start1(ctx, proc.Cmd{Args: []string{"repository", "sync-to", "filesystem", "--no-delete", "--no-update", "--path=" + into.Path()}, Write: []string{x.dir, into.Path()}})
	return err
}
