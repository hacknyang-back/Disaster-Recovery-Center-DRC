//go:build windows

package windows

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// 받아 오는 도중에 커진 파일을 끝없이 받지 않는다.
func TestBringStopsAtMeasuredSize(t *testing.T) {
	d := t.TempDir()
	from := filepath.Join(d, "s")
	if err := os.MkdirAll(filepath.Join(from, "안"), 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(from, "안", "묶음")
	if err := os.WriteFile(p, make([]byte, 1000), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Bring(context.Background(), from, filepath.Join(d, "a")); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(d, "a", "안", "묶음")); err != nil || len(b) != 1000 {
		t.Errorf("그대로 받아야 한다: %d %v", len(b), err)
	}
	if err := copyOne(p, filepath.Join(d, "b"), 999); !errors.Is(err, errGrew) {
		t.Errorf("재어 둔 크기보다 크면 멈춰야 한다: %v", err)
	}
}

// 공유 폴더의 맨 위는 끝에 \가 붙기도 하고 안 붙기도 한다. filepath.Rel로 견주면 끝나지 않는다.
func TestInside(t *testing.T) {
	for _, c := range []struct {
		p, dir string
		want   bool
	}{
		{`\\nas\s\`, `\\nas\s`, true}, {`\\nas\s`, `\\nas\s\`, true}, {`\\nas\s\안`, `\\nas\s`, true}, {`\\nas\s2`, `\\nas\s`, false},
		{`C:\`, `C:\`, true}, {`c:\회사\문서`, `C:\회사`, true}, {`C:\회사`, `C:\`, true}, {`C:\회사2`, `C:\회사`, false}, {`C:\회사`, `C:\회사\문서`, false}, {`D:\회사`, `C:\회사`, false}, {`C:\회사\..\남`, `C:\회사`, false},
	} {
		if got := Inside(c.p, c.dir); got != c.want {
			t.Errorf("%s 안에 %s: %v", c.dir, c.p, got)
		}
	}
}
