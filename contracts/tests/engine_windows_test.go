package tests

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine/kopia"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/packaging/windows/answer"
)

// 공통의 TestC1ExcludeOnlyWhatWasAsked는 "data*"처럼 Windows에 없는 이름을 만든다. 같은 것을 Windows에 있을 수 있는 이름으로 묻는다.
func TestC1ExcludeOnlyWhatWasAskedWindows(t *testing.T) {
	engines(t, func(t *testing.T, e engine.Engine, _ string) {
		src := t.TempDir()
		there := map[string]bool{"cache/a": false, "sub/cache/b": true, "dataX/d": true, "keep": true, "[1]/c": false, "1/d": true, "#메모/e": false, "!중요/f": false, "중요/g": true,
			" 앞/g": false, "앞/h": true, "두  칸 끝/i": false, "두  칸/j": true, "큰 글자/ABC.txt": false, "큰 글자/ABCD.txt": true, "전각\u3000/a": false, "전각/b": true, "줄지않는\u00a0/a": false, "줄지않는/b": true}
		for f := range there {
			write(t, filepath.Join(src, filepath.FromSlash(f)), []byte(f))
		}
		_, s := openNew(t, e)
		snap, err := s.Backup(ctx, engine.BackupSpec{ReadFrom: src, RecordAs: "/i_up", Exclude: []string{"cache", "[1]", "#메모", "!중요", " 앞", "두  칸 끝", "큰 글자/ABC.txt", "전각\u3000", "줄지않는\u00a0"}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		out, err := restore(t, s, snap.ID)
		if err != nil {
			t.Fatal(err)
		}
		for f, there := range there {
			if _, err := os.Stat(filepath.Join(out, filepath.FromSlash(f))); (err == nil) != there {
				t.Errorf("%s: 있음=%v, 기대=%v", f, err == nil, there)
			}
		}
		snap, err = s.Backup(ctx, engine.BackupSpec{ReadFrom: src, RecordAs: "/i_up"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if out, err = restore(t, s, snap.ID); err != nil {
			t.Fatal(err)
		}
		for f := range there { // 빼기를 풀면 모두 다시 들어온다
			if _, err := os.Stat(filepath.Join(out, filepath.FromSlash(f))); err != nil {
				t.Errorf("전에 뺀 것이 계속 빠진다: %s", f)
			}
		}
	})
}

// 저장소 암호를 아는 사람이 나쁜 이름을 넣어 둔 사본. 하나하나 모두 거절하고, 되살릴 폴더 안팎에 아무것도 쓰지 않아야 한다.
// 공통의 TestC3NamesThatEscape는 리눅스용 엔진 설정을 직접 적어서 Windows에서 켜지지 않는다.
func TestC3NamesThatEscapeWindows(t *testing.T) {
	bin := os.Getenv("DRC_TEST_KOPIA")
	if bin == "" {
		t.Skip("NOT RUN: DRC_TEST_KOPIA에 엔진의 경로를 적어야 한다")
	}
	e := kopia.Engine{Path: bin, TempDir: t.TempDir()}
	r, s := openNew(t, e)
	raw := func(in string, args ...string) {
		x := exec.Command(bin, append([]string{"--config-file=" + filepath.Join(r.Path+"-c", "c"), "--no-use-credential-manager"}, args...)...)
		x.Env, x.Stdin = []string{"SystemRoot=" + os.Getenv("SystemRoot"), "LOCALAPPDATA=" + r.Path + "-c", "APPDATA=" + r.Path + "-c", "KOPIA_PASSWORD=" + pass, "KOPIA_CHECK_FOR_UPDATES=false"}, strings.NewReader(in)
		if out, err := x.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	raw("", "repository", "connect", "filesystem", "--path="+r.Path)
	for i, name := range []string{"../../victim", `..\..\victim`, `C:\victim`, "C:victim", "a:victim", "CON", "nul.txt", "victim.", "victim ", `sub\victim`} {
		raw("나쁜 것", "snapshot", "create", "/evil", "--stdin-file="+name)
		all := must[[]engine.Snapshot](t)(s.List(ctx))
		if len(all) != i+1 {
			t.Fatalf("나쁜 사본을 만들지 못했다: %q", name)
		}
		d := t.TempDir()
		if err := os.MkdirAll(filepath.Join(d, "a"), 0o755); err != nil {
			t.Fatal(err)
		}
		into := must[engine.EmptyDir](t)(engine.NewEmptyDir(filepath.Join(d, "a", "b")))
		if _, err := s.Restore(ctx, all[len(all)-1].ID, "", into, nil); !errors.Is(err, engine.ErrCorrupt) {
			t.Errorf("%q를 거절해야 한다: %v", name, err)
		}
		n := 0
		_ = filepath.WalkDir(d, func(string, os.DirEntry, error) error { n++; return nil })
		if n != 3 {
			t.Errorf("%q: 거절했다면서 무엇을 썼다", name)
		}
	}
}

// 공통의 TestC2Unreadable은 chmod로 못 읽는 파일을 만들어 Windows에서 건너뛴다. 여기서는 폴더 권한으로 만든다.
func TestC2UnreadableWindows(t *testing.T) {
	engines(t, func(t *testing.T, e engine.Engine, name string) {
		src := t.TempDir()
		write(t, filepath.Join(src, "읽음"), []byte("a"))
		write(t, filepath.Join(src, "못 읽음"), []byte("b"))
		if err := answer.Deny(filepath.Join(src, "못 읽음")); err != nil {
			t.Fatal(err)
		}
		_, s := openNew(t, e)
		snap, err := s.Backup(ctx, engine.BackupSpec{ReadFrom: src, RecordAs: "/i_up"}, nil)
		if !errors.Is(err, engine.ErrPartial) || snap.ID == "" || snap.Failed != 1 {
			t.Fatalf("사본과 ErrPartial이 함께 와야 한다: %+v %v", snap, err)
		}
		out, err := restore(t, s, snap.ID)
		if b, _ := os.ReadFile(filepath.Join(out, "읽음")); err != nil || string(b) != "a" {
			t.Fatalf("읽은 파일은 되살아나야 한다: %v", err)
		}
		if _, err := os.Lstat(filepath.Join(out, "못 읽음")); err == nil {
			t.Fatal("못 읽은 파일이 되살린 쪽에 있다")
		}
	})
}
