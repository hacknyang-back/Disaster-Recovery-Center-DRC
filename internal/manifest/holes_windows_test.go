package manifest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
)

// 공통의 TestSaysWhatIsNotInTheCopy는 "/usr"을 가리키는 링크를 만든다. Windows에서 전체 경로는 드라이브로 시작한다. 나머지는 같다.
func TestSaysWhatIsNotInTheCopyWindows(t *testing.T) {
	src := t.TempDir()
	put(t, src, files)
	put(t, src, map[string]string{"var/pg/PG_VERSION": "18", "var/pg/global/pg_control": "x"})
	links := map[string]string{"안": "a.txt", "sub/안": `..\a.txt`, "전체 경로": `C:\Windows`, "밖": `..\x`, "sub/밖": `..\..\x`}
	for n, to := range links {
		if err := os.Symlink(to, filepath.Join(src, n)); errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) {
			t.Skip("NOT RUN: 링크를 만들 권한이 없다")
		} else if err != nil {
			t.Fatal(err)
		}
	}
	tb, _ := build(t, src, core.Scope{}, Options{})
	_ = tb.Settle(context.Background(), src, nil)
	dst := filepath.Join(t.TempDir(), "r")
	_ = os.Mkdir(dst, 0o755)
	for _, e := range tb.Entries {
		p := filepath.Join(dst, e.Path)
		switch e.Type {
		case "d":
			_ = os.MkdirAll(p, 0o755)
		case "l":
			if err := os.Symlink(links[e.Path], p); err != nil {
				t.Fatal(e.Path, err)
			}
		default:
			b, _ := os.ReadFile(filepath.Join(src, e.Path))
			put(t, dst, map[string]string{e.Path: string(b)})
		}
	}
	if c, _ := compare(t, tb, dst); c.LinksOut != 3 || c.SkippedDB != 1 || c.Mismatch+c.Missing != 0 {
		t.Errorf("%+v", c)
	}
}
