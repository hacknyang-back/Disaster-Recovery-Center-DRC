//go:build linux

package proc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// 울타리를 치고 켠 프로그램은 정한 곳에만 쓴다. 그 일이 끝난 뒤 우리는 그대로 어디에나 쓸 수 있어야 한다.
func TestFence(t *testing.T) {
	d := t.TempDir()
	in, out := filepath.Join(d, "안"), filepath.Join(d, "밖")
	for _, p := range []string{in, out} {
		if err := os.Mkdir(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	probe := make(chan error, 1)
	go func() { runtime.LockOSThread(); probe <- fence([]string{in}) }() // 이 스레드도 버린다
	if err := <-probe; errors.Is(err, ErrNoFence) {
		t.Skip("NOT RUN: 이 커널에는 울타리(Landlock)가 없다")
	}
	if err := os.WriteFile(filepath.Join(out, "있던 것"), []byte("그대로"), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 20 {
		r, err := Run(context.Background(), Cmd{Path: "/bin/sh", Write: []string{in}, Args: []string{"-c",
			`echo a > "$1/a" || exit 9; echo b > "$2/b" && exit 1; echo c > "$2/있던 것" && exit 2; mkdir "$2/d" && exit 3; mv "$2/있던 것" "$1/e" && exit 4; ln -s x "$2/l" && exit 5; exit 0`, "sh", in, out}})
		if err != nil || r.Code != 0 {
			t.Fatalf("%d %v %s", r.Code, err, r.Stderr)
		}
		if err := os.WriteFile(filepath.Join(out, "우리"), nil, 0o600); err != nil {
			t.Fatalf("울타리가 우리에게까지 남았다: %v", err)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(out, "있던 것")); string(b) != "그대로" {
		t.Error("울타리 밖의 파일이 바뀌었다")
	}
}
