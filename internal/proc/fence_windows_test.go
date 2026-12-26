package proc

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// 울타리를 치고 켠 프로그램은 정한 곳에만 쓴다. 해 보는 일 하나마다 결과를 따로 받아, 모두 막혔는지 본다.
func TestFence(t *testing.T) {
	if at := os.Getenv("DRC_FENCE_IN"); at != "" {
		tryOut(at, os.Getenv("DRC_FENCE_OUT"))
	}
	d := t.TempDir()
	in, out := filepath.Join(d, "안"), filepath.Join(d, "밖")
	for _, p := range []string{in, out} {
		if err := os.Mkdir(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	had := filepath.Join(out, "있던 것")
	if err := os.WriteFile(had, []byte("그대로"), 0o600); err != nil {
		t.Fatal(err)
	}
	me, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for range 5 {
		_ = os.RemoveAll(filepath.Join(in, "폴더"))
		r, err := Run(context.Background(), Cmd{Path: me, Args: []string{"-test.run=^TestFence$"}, Dir: in, Write: []string{in}, Env: []string{"DRC_FENCE_IN=" + in, "DRC_FENCE_OUT=" + out}})
		if err != nil || r.Code != 0 || string(r.Stdout) != "모두 막힘" {
			t.Fatalf("%d %v %s %s", r.Code, err, r.Stdout, r.Stderr)
		}
		if err := os.WriteFile(filepath.Join(out, "우리"), nil, 0o600); err != nil {
			t.Fatalf("울타리가 우리에게까지 남았다: %v", err)
		}
	}
	if b, _ := os.ReadFile(had); string(b) != "그대로" {
		t.Error("울타리 밖의 파일이 바뀌었다")
	}
	if l, _ := os.ReadDir(out); len(l) != 2 {
		t.Errorf("울타리 밖에 새 것이 생겼다: %v", l)
	}
}

func tryOut(in, out string) {
	fail := func(s string) { os.Stdout.WriteString(s); os.Exit(9) }
	if err := os.MkdirAll(filepath.Join(in, "폴더", "더"), 0o700); err != nil {
		fail("안에 폴더를 못 만듦: " + err.Error())
	}
	if err := os.WriteFile(filepath.Join(in, "폴더", "더", "a"), []byte("a"), 0o600); err != nil {
		fail("안에 못 씀: " + err.Error())
	}
	had := filepath.Join(out, "있던 것")
	if _, err := os.ReadFile(had); err != nil {
		fail("밖을 읽지 못함: " + err.Error())
	}
	var bad []string
	perm := func() error {
		sd, _ := windows.SecurityDescriptorFromString("D:(A;;FA;;;WD)")
		acl, _, _ := sd.DACL()
		return windows.SetNamedSecurityInfo(out, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, acl, nil)
	}
	for name, err := range map[string]error{
		"권한 바꾸기": perm(),
		"새 파일":   os.WriteFile(filepath.Join(out, "b"), []byte("b"), 0o600), "덮어쓰기": os.WriteFile(had, []byte("c"), 0o600),
		"새 폴더": os.Mkdir(filepath.Join(out, "d"), 0o700), "옮겨 가기": os.Rename(had, filepath.Join(in, "e")), "지우기": os.Remove(had),
		"옮겨 넣기": os.Rename(filepath.Join(in, "폴더", "더", "a"), filepath.Join(out, "f")), "링크": os.Link(filepath.Join(in, "폴더", "더", "a"), filepath.Join(out, "g")),
	} {
		if err == nil {
			bad = append(bad, name)
		}
	}
	if len(bad) > 0 {
		fail("밖에서 됨: " + strings.Join(bad, ", "))
	}
	os.Stdout.WriteString("모두 막힘")
	os.Exit(0)
}
