package app

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
)

func TestWindowsSeparateLanes(t *testing.T) {
	o := newOffice(t)
	a := o.a
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	started := make(chan struct{})
	remote := a.enqueue(&Job{Kind: "copy", far: true, do: func(ctx context.Context, j *Job) (any, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}})
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("전송이 시작되지 않았다")
	}
	if a.enqueue(&Job{Kind: "copy", far: true}) != remote {
		t.Fatal("같은 전송이 두 번 들어갔다")
	}
	next := a.Copy("")
	if next == remote || a.Copy("") != next {
		t.Fatal("진행 중 들어온 수동 복사는 뒤에 한 번만 서야 한다")
	}
	must(t, a.Cancel(next.ID))
	src := t.TempDir()
	put(t, src, map[string]string{"test.txt": "sample"})
	var local struct{ Job string }
	must(t, o.web("POST", "/api/setup", map[string]string{"folder": src, "store": filepath.Join(t.TempDir(), "repo")}, &local))
	j, err := a.Wait(ctx, local.Job)
	r, ok := j.Result.(core.Run)
	if err != nil || !ok || j.Error != "" || r.Snapshot == "" {
		t.Fatalf("전송이 가까운 줄을 막았다: %v %+v", err, j)
	}
	must(t, a.Cancel(remote.ID))
	if j, err := a.Wait(ctx, remote.ID); err != nil || j.End.IsZero() || j.Error == "" {
		t.Fatalf("전송 취소: %v %+v", err, j)
	}
}
