//go:build linux

package kopia

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/proc"
)

// 일하는 도중에 저장소 폴더가 사라지면 엔진은 끝나지 않고 되풀이한다. 노아가 끝내고 "닿지 않음"이라고 말해야 한다.
func TestStoreVanishesWhileWorking(t *testing.T) {
	d := t.TempDir()
	repo := filepath.Join(d, "repo")
	mark := func() {
		if err := errors.Join(os.MkdirAll(repo, 0o700), os.WriteFile(filepath.Join(repo, repoMark), nil, 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	mark()
	slow := filepath.Join(d, "slow") // 끝나지 않는 엔진
	if err := os.WriteFile(slow, []byte("#!/bin/sh\nexec /bin/sleep 60\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	x := &session{e: Engine{Path: slow}, dir: d, repo: engine.Repo{Path: repo}}
	go func() { time.Sleep(time.Second); _ = os.RemoveAll(repo) }()
	t0 := time.Now()
	_, _, err := x.start1(t.Context(), proc.Cmd{})
	if !errors.Is(err, engine.ErrUnreachable) || time.Since(t0) > 25*time.Second {
		t.Fatalf("%s 뒤에 %v", time.Since(t0), err)
	}

	// 엔진이 "깨졌다"고 말하며 끝나도, 저장소가 없어졌으면 닿지 않음이다
	mark()
	if err := os.WriteFile(slow, []byte("#!/bin/sh\nrm -rf '"+repo+"'\necho 'BLOB not found' >&2\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := x.start1(t.Context(), proc.Cmd{}); !errors.Is(err, engine.ErrUnreachable) {
		t.Fatalf("없어진 것을 깨졌다고 한다: %v", err)
	}
	mark()
	if err := os.WriteFile(slow, []byte("#!/bin/sh\necho 'BLOB not found' >&2\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := x.start1(t.Context(), proc.Cmd{}); !errors.Is(err, engine.ErrCorrupt) {
		t.Fatalf("깨진 것을 닿지 않는다고 한다: %v", err)
	}
	if err := os.WriteFile(slow, []byte("#!/bin/sh\nexec /bin/sleep 60\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	// 잠깐 안 보인 것으로는 끝내지 않는다
	mark()
	ctx, stop, _ := whileThere(t.Context(), x.repo, 20*time.Millisecond)
	defer stop()
	for range 5 {
		_ = os.RemoveAll(repo)
		time.Sleep(60 * time.Millisecond)
		mark()
		time.Sleep(60 * time.Millisecond)
	}
	if ctx.Err() != nil {
		t.Fatal("잠깐 끊긴 것으로 일을 멈춘다")
	}
	// 사람이 그만두게 한 것은 닿지 않음이 아니다
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if _, _, err := x.start1(ctx, proc.Cmd{}); err == nil || errors.Is(err, engine.ErrUnreachable) {
		t.Fatalf("%v", err)
	}
}

// 끝내는 사이에 폴더가 돌아와도, 끝낸 까닭은 닿지 않은 것이다. "도중에 끊김"으로 적으면 시험이 실패로 세어진다.
func TestBackWhileStopping(t *testing.T) {
	repo := t.TempDir()
	mark := filepath.Join(repo, repoMark)
	if err := os.WriteFile(mark, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, stop, lost := whileThere(t.Context(), engine.Repo{Path: repo}, 5*time.Millisecond)
	defer stop()
	_ = os.Remove(mark)
	<-ctx.Done()
	if err := os.WriteFile(mark, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if !lost() {
		t.Error("사라졌던 것을 잊는다")
	}
}
