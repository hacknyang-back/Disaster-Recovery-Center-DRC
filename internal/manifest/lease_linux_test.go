package manifest

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
)

func lease(t *testing.T, f *os.File, kind int) error {
	t.Helper()
	const setLease = 1024
	if _, _, e := syscall.Syscall(syscall.SYS_FCNTL, f.Fd(), setLease, uintptr(kind)); e != 0 {
		return e
	}
	return nil
}

// 다른 프로그램이 쓰기 임대를 쥔 파일은 읽을 수 없는 파일이 아니다. 곧 놓으면 읽고, 놓지 않으면 "바뀌는 중"이라고 한다. "못 읽음"으로 적으면 사본에서 빠진다.
func TestLeaseIsNotUnreadable(t *testing.T) {
	src := t.TempDir()
	put(t, src, map[string]string{"문서": "내용", "로그": "내용"})
	open := map[string]*os.File{} // 한 파일을 둘이 열고 있으면 임대를 주지 않는다. 그래서 다시 쓴다
	for _, name := range []string{"문서", "로그"} {
		f, err := os.OpenFile(filepath.Join(src, name), os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		open[name] = f
		if err := lease(t, f, syscall.F_WRLCK); err != nil {
			t.Skip("NOT RUN: 이 파일 시스템에는 임대가 없다:", err)
		}
		time.AfterFunc(400*time.Millisecond, func() { _ = lease(t, f, syscall.F_UNLCK) })
	}
	tb, _ := build(t, src, core.Scope{Volatile: []string{"로그"}}, Options{})
	for _, e := range tb.Entries {
		if e.Why != "" || (e.Hash == "") != e.Vol {
			t.Errorf("곧 놓았는데 읽지 못했다: %+v", e)
		}
	}
	if err := lease(t, open["문서"], syscall.F_WRLCK); err != nil {
		t.Fatal(err)
	}
	if tb, _ = build(t, src, core.Scope{}, Options{}); len(tb.Unread()) != 0 {
		t.Fatalf("쥐고 있을 뿐인 파일을 못 읽는다고 했다: %v", tb.Unread())
	}
	for _, e := range tb.Entries {
		if e.Path == "문서" && e.Why != WhyChanging {
			t.Errorf("%+v", e)
		}
	}
}
