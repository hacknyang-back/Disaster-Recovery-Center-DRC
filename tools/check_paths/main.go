// check_paths 는 두 가지를 본다.
//  1. 가지 이름(common/, linux/, windows/)과 바뀐 폴더가 맞는가. 남의 폴더가 있으면 실패한다(DESIGN 16.1).
//  2. 시험 프로그램이 운영에 닿는 코드를 가져다 쓰지 않는가. 가져다 쓰면 실패한다(DESIGN 8.1).
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path"
	"strings"
)

const module = "github.com/hacknyang-back/Disaster-Recovery-Center-DRC/"

// owners 는 앞에서부터 맞는 것을 쓴다. 적혀 있지 않은 곳은 모두 공통이다.
var owners = []struct{ prefix, who string }{
	{"internal/platform/windows/", "windows"}, {"internal/drill/windows/", "windows"}, {"packaging/windows/", "windows"}, {"docs/windows/", "windows"},
	{"contracts/tests/expect_windows.json", "windows"},
	{"internal/platform/linux/", "linux"}, {"internal/drill/linux/", "linux"}, {"internal/db/", "linux"}, {"packaging/linux/", "linux"}, {"docs/linux/", "linux"},
}

func owner(p string) string {
	for _, o := range owners {
		if strings.HasPrefix(p, o.prefix) {
			return o.who
		}
	}
	return "common"
}

// allowed 는 이 가지에서 이 파일을 고쳐도 되는지다. 공통과 리눅스는 같은 자리가 고친다. memory/LOG.md는 발행하는 자리가 자기 세 줄을 쓴다.
func allowed(branch, p string) bool {
	side, _, ok := strings.Cut(branch, "/")
	if !ok {
		return true // main 같은 가지는 합치는 곳이라 보지 않는다
	}
	who := owner(p)
	switch side {
	case "windows":
		return who == "windows" || p == "memory/LOG.md"
	case "common", "linux":
		return who != "windows" || p == "docs/windows/STATUS.md" || p == "docs/windows/TO_VERIFY.md" || p == "contracts/tests/expect_windows.json" || strings.HasPrefix(p, "internal/platform/windows/") && side == "common"
	}
	return false
}

// banned 는 시험 프로그램이 가져다 쓰면 안 되는 것이다.
var banned = map[string][]string{
	"internal/drill":     {"internal/app", "internal/rescue", "web", "internal/db/pgsrc"},
	"internal/db/pgroom": {"internal/db/pgsrc", "internal/app"},
	"cmd/drc-fetch":      {"internal/app", "internal/rescue", "web"},
	"cmd/drc-drill":      {"internal/app", "internal/rescue", "web"},
	"internal/core":      {"internal/engine", "internal/app", "internal/platform"},
	"internal/rescue":    {"internal/app", "internal/platform/local"},
}

func out(name string, args ...string) (string, error) {
	b, err := exec.Command(name, args...).Output()
	return strings.TrimSpace(string(b)), err
}

func main() {
	bad := 0
	say := func(f string, a ...any) { bad++; fmt.Printf(f+"\n", a...) }
	base := "origin/main"
	if len(os.Args) > 1 {
		base = os.Args[1]
	}
	branch, err := out("git", "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		say("가지 이름을 읽지 못했습니다")
	}
	files, err := out("git", "diff", "--name-only", base+"...HEAD")
	if err != nil {
		say("%s와 견주지 못했습니다", base)
	}
	n := 0
	for _, f := range strings.Fields(files) {
		n++
		if !allowed(branch, path.Clean(f)) {
			say("%s 가지에서 고칠 수 없는 파일입니다: %s (%s의 것)", branch, f, owner(f))
		}
	}
	for pkg, not := range banned {
		deps, err := out("go", "list", "-deps", "./"+pkg)
		if err != nil {
			say("%s의 가져다 쓰는 것을 읽지 못했습니다", pkg)
			continue
		}
		for _, d := range strings.Fields(deps) {
			for _, b := range not {
				if d == module+b || strings.HasPrefix(d, module+b+"/") {
					say("%s가 %s를 가져다 씁니다", pkg, b)
				}
			}
		}
	}
	if bad > 0 {
		os.Exit(1)
	}
	fmt.Printf("폴더와 가져다 쓰는 것: 맞음 (가지 %s, 바뀐 파일 %d개)\n", branch, n)
}
