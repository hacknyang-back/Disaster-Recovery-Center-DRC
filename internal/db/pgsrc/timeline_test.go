package pgsrc

import (
	"os"
	"path/filepath"
	"testing"
)

// pg_waldump는 --timeline을 줘도 처음 발견한 파일로 조각 크기를 판독한다.
func TestTailDirectoryOnlySealedTimeline(t *testing.T) {
	wal := t.TempDir()
	const good = "0000000A0000000000000002"
	const other = "0000000B0000000000000003"
	for _, name := range []string{good + ".partial", other} {
		if err := os.WriteFile(filepath.Join(wal, name), make([]byte, 8192), 0600); err != nil {
			t.Fatal(err)
		}
	}
	dir, got, err := plainTimeline(wal, "10")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	files, err := os.ReadDir(dir)
	if err != nil || got != "10" || len(files) != 1 || files[0].Name() != good {
		t.Fatalf("timeline=%q files=%v err=%v", got, files, err)
	}
	if d, _, err := plainTimeline(wal, "12"); err == nil {
		os.RemoveAll(d)
		t.Fatal("없는 시간줄에 다른 조각을 대신 썼다")
	}
	for _, name := range []string{good + ".partial", other} {
		if _, err := os.Stat(filepath.Join(wal, name)); err != nil {
			t.Fatal(err)
		}
	}
}
