//go:build linux

package fire

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSealed(t *testing.T) {
	d := t.TempDir()
	desk, old := filepath.Join(d, "desk"), filepath.Join(d, "old")
	for _, x := range []string{desk, old} {
		if err := os.Mkdir(x, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	h, _ := os.UserHomeDir()
	var out bytes.Buffer
	p := NewPC{Desk: desk, Gone: []string{old, h}}
	if err := p.Run(t.Context(), nil, &out, "/bin/bash", "-c", "id -u; env; pwd; echo hi > /home/new/x"); err != nil {
		t.Fatalf("%v %s", err, out.String())
	}
	t.Log(out.String())
	if b, _ := os.ReadFile(filepath.Join(desk, "x")); string(b) != "hi\n" || strings.HasPrefix(out.String(), "0\n") {
		t.Fatal("새 폴더에 쓰지 못했거나 관리자로 돌았다")
	}
	// 보이는 것이 있으면 시작하지 않는다
	for name, q := range map[string]NewPC{
		"보이는 옛것": {Desk: desk, Gone: []string{old, "/etc/passwd"}},
		"없는 옛것":  {Desk: desk, Gone: []string{filepath.Join(d, "없음")}},
		"적지 않음":  {Desk: desk},
	} {
		if err := q.Run(t.Context(), nil, &out, "/bin/touch", "/home/new/started"); !errors.Is(err, ErrNotSealed) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(desk, "started")); err == nil {
		t.Error("확인이 안 됐는데 시작했다")
	}
}
