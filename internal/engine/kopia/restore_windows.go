package kopia

import (
	"context"
	"errors"
	"fmt"
	"path"
	"path/filepath"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/proc"
)

// RestoreFile 은 사본 속의 파일 하나를 새 폴더에 되살린다. 공통의 Restore는 폴더인 줄 알고 먼저 풀어 본 다음, 엔진이 "이미 있다"고 거절하면 파일 이름으로 다시 푼다.
// Windows의 엔진은 거절하지 않고 끝없이 다시 해 본다(시험이 6분 동안 끝나지 않아 드러났다). 그래서 파일인 것을 알면 처음부터 이름을 준다.
func (x *session) RestoreFile(ctx context.Context, id, sub string, into engine.EmptyDir, p engine.Progress) error {
	base := path.Base(sub)
	if !hexID.MatchString(id) || !filepath.IsLocal(filepath.FromSlash(sub)) || BadOnWindows(base) {
		return engine.Detail(engine.ErrCorrupt, fmt.Sprintf("되살릴 수 없는 이름입니다: %.200q", sub))
	}
	if err := into.Recheck(); err != nil {
		return err
	}
	n := &names{prefix: id + "/" + sub + "/", seen: map[[16]byte]bool{}}
	if _, _, err := x.start1(ctx, proc.Cmd{Args: []string{"ls", "-r", "--no-error-summary", "--", id + "/" + sub}, Out: n}); err == nil {
		return errors.New("파일이 아니라 폴더입니다")
	}
	stop := watch(into.Path(), p)
	defer stop()
	_, _, err := x.start1(ctx, proc.Cmd{Args: []string{"snapshot", "restore", "--no-overwrite-files", "--no-overwrite-directories", "--no-overwrite-symlinks", "--no-ignore-permission-errors", "--skip-owners",
		"--", id + "/" + sub, filepath.Join(into.Path(), base)}, Write: []string{x.dir, into.Path()}})
	return err
}
