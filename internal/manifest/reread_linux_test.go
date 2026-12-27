package manifest

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
)

// 늘 바뀌는 파일로 정한 것이 지난번과 크기도 시각도 같으면, 엔진은 열어 보지 않고 옛 내용을 이어 담는다. 읽히지 않게 됐어도 모르므로 우리가 끝까지 읽어 봐야 한다.
// 정말 읽었는지는 파일의 "마지막으로 읽은 때"로 본다.
func TestRereadsUnchangedVolatile(t *testing.T) {
	src := t.TempDir()
	put(t, src, files)
	p := filepath.Join(src, "logs/app.log")
	old := time.Now().Add(-72 * time.Hour)
	if err := os.Chtimes(p, old, old.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	read := func() int64 {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		return st.Sys().(*syscall.Stat_t).Atim.Sec
	}
	was := read()
	first, _ := build(t, src, core.Scope{Volatile: []string{"logs"}}, Options{})
	if read() != was {
		t.Skip("처음부터 읽은 때가 바뀌어 가릴 수 없다")
	}
	build(t, src, core.Scope{Volatile: []string{"logs"}}, Options{Prev: first})
	if read() == was {
		if _, err := os.ReadFile(p); err != nil || read() == was {
			t.Skip("이 디스크는 읽은 때를 적지 않는다")
		}
		t.Error("그대로인 파일을 읽어 보지 않았다")
	}
}
