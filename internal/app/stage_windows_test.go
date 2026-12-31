package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform"
)

type littleSpace struct{ platform.Platform }

func (littleSpace) FreeBytes(string) (int64, error) { return 1024, nil }
func TestWindowsStageLifecycle(t *testing.T) {
	o := newOffice(t)
	q := localMinio(t)
	src := t.TempDir()
	put(t, src, map[string]string{"자료": "기존 내용"})
	first := as[core.Run](t, measuredJob(t, o, "setup", map[string]string{"folder": src, "store": filepath.Join(t.TempDir(), "repo")}).Result)
	far := measureFar(t, o, q, 0)
	measuredJob(t, o, "far/copy", nil)
	w := o.a.plat.(windowsDrill)
	w.Platform = littleSpace{w.Platform}
	st, _ := o.a.Far()
	if note, err := w.DrillSpace(t.Context(), repoOf(st), q.Read.secrets(), time.Time{}, first.Bytes); problemCode(err) != core.ProbNoSpace || !strings.Contains(note, "임시 사본") {
		t.Fatal("임시 공간 부족 안내 누락", note)
	}
	if _, err := w.RestoreSpace(src, first.Bytes); problemCode(err) != core.ProbNoSpace {
		t.Fatal("복원 공간 부족 누락")
	}
	if !needsStage(repoOf(st)) || needsStage(engine.Repo{Bucket: "a", Endpoint: "s3.example.invalid"}) {
		t.Fatal("임시 사본을 만드는 조건 오류")
	}
	tmp := o.a.path("tmp")
	clean := func() {
		list, err := os.ReadDir(tmp)
		must(t, err)
		for _, d := range list {
			if strings.HasPrefix(d.Name(), "remote-") {
				t.Fatal("임시 자료가 남았다")
			}
		}
	}
	clean()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	j := o.a.Drill(first.Item, far, first.Snapshot)
	for {
		list, err := os.ReadDir(tmp)
		must(t, err)
		found := false
		for _, d := range list {
			if strings.HasPrefix(d.Name(), "remote-") {
				found = true
			}
		}
		if found {
			break
		}
		select {
		case <-j.fin:
			t.Fatal("임시 저장소를 거치지 않음")
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	must(t, o.a.Cancel(j.ID))
	done, err := o.a.Wait(ctx, j.ID)
	must(t, err)
	if done.Error == "" || as[core.Drill](t, done.Result).Result != core.ResInterrupted {
		t.Fatal("검증 취소 실패")
	}
	clean()
	o.stop()
	stale, err := os.MkdirTemp(tmp, "remote-"+w.engine.TempTag)
	must(t, err)
	put(t, stale, map[string]string{"repo/fragment": "시험 조각"})
	sibling, err := os.MkdirTemp(t.TempDir(), "remote-")
	must(t, err)
	marker := filepath.Join(sibling, "keep")
	must(t, os.WriteFile(marker, []byte("preserve"), 0600))
	o.open()
	clean()
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("재시작 후 임시 자료가 남았다")
	}
	b, err := os.ReadFile(marker)
	must(t, err)
	if string(b) != "preserve" {
		t.Fatal("임시 폴더 밖의 파일 변경")
	}
	parent := t.TempDir()
	r := as[Restored](t, measuredJob(t, o, "restore", map[string]string{"item": first.Item, "store": far, "snapshot": first.Snapshot, "parent": parent}).Result)
	if !r.OK {
		t.Fatal("취소 후 다시 복원하지 못함")
	}
}

func TestWindowsOnlyOwnTemps(t *testing.T) {
	o := newOffice(t)
	o.stop()
	var keep, remove []string
	for _, tc := range []struct{ parent, prefix string }{{"tmp", "remote-"}, {"tmp", "engine-"}, {"tmp", "truth-"}, {"tmp", "records-"}, {"work", "room-"}, {"work", "copy-"}} {
		root := filepath.Join(o.dir, tc.parent)
		for _, prefix := range []string{tc.prefix, tc.prefix + "other-", tc.prefix + o.a.tempTag + "extra-"} {
			dir, err := os.MkdirTemp(root, prefix)
			must(t, err)
			path := filepath.Join(dir, "보존")
			must(t, os.WriteFile(path, []byte("그대로"), 0600))
			keep = append(keep, path)
		}
		dir, err := os.MkdirTemp(root, tc.prefix+o.a.tempTag)
		must(t, err)
		must(t, os.WriteFile(filepath.Join(dir, "fragment"), nil, 0600))
		remove = append(remove, dir)
	}
	o.open()
	for _, p := range keep {
		b, err := os.ReadFile(p)
		must(t, err)
		if string(b) != "그대로" {
			t.Fatal("다른 자료 변경")
		}
	}
	for _, p := range remove {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatal("노아의 임시 자료가 남음")
		}
	}
}
