package main

import "testing"

// Windows 가지에서 공통을 고칠 수 있는 것은 정한 것뿐이다. 되는 것과 안 되는 것을 함께 적어, 규칙이 넓어지면 떨어지게 한다.
func TestWindowsMay(t *testing.T) {
	add := change{added: true, lines: []string{"package x"}}
	edit := func(l ...string) change { return change{lines: l} }
	for _, c := range []struct {
		p    string
		c    change
		want bool
	}{
		{"internal/proc/proc_windows.go", add, true},
		{"internal/proc/proc_windows.go", edit("x"), false}, // 있던 것을 고치는 것은 아니다
		{"internal/platform/local/local_windows.go", edit("x"), false},
		{"internal/app/run_windows_test.go", add, true},
		{"internal/proc/proc_other.go", edit("//go:build !linux", "//go:build !linux && !windows"), true},
		{"internal/proc/proc_other.go", edit("//go:build !linux", "func group() {}"), false},
		{"internal/proc/new_other.go", add, false},
		{"internal/engine/kopia/kopia.go", edit("	"+nameLines[0], "	"+nameLines[1]), true},
		{"internal/engine/kopia/kopia.go", edit(`	args := []string{"snapshot"}`), false},
		{"internal/engine/kopia/kopia.go", edit(nameLines[3], "if badHere(name) || true {"), false},
		{"internal/engine/kopia/names.go", add, true},
		{"internal/engine/kopia/other.go", add, false},
		{"third_party/engine.json", edit("x"), true},
		{"third_party/pin.go", edit("x"), false},
		{".github/workflows/windows.yml", add, true},
		{".github/workflows/other.yml", add, false},
		{"ROADMAP.md", edit("| 0.3 | Windows 간편 |"), true},
		{"ROADMAP.md", edit("| 0.4 | x |"), false},
		{"internal/app/app.go", edit("x"), false},
		{"internal/app/windows.go", add, false},
		{"README.md", edit("x"), false},
		{"packaging/windows/setup/main.go", add, true},
		{"memory/LOG.md", edit("x"), true},
		{"memory/gate.sh", edit("x"), false},
	} {
		if got := allowed("windows/0.3", c.p, c.c); got != c.want {
			t.Errorf("%s %q: %v", c.p, c.c.lines, got)
		}
	}
	if allowed("linux/0.2", "internal/platform/windows/vss.go", add) || allowed("linux/0.2", "packaging/windows/a", add) {
		t.Error("리눅스 가지가 Windows 폴더를 고칠 수 있다")
	}
}
