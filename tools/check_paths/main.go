// check_paths 는 두 가지를 본다.
//  1. 가지 이름(common/, linux/, windows/)과 바뀐 폴더가 맞는가. 남의 폴더가 있으면 실패한다(DESIGN 16.1).
//  2. 시험 프로그램이 운영에 닿는 코드를 가져다 쓰지 않는가. 가져다 쓰면 실패한다(DESIGN 8.1).
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path"
	"slices"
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
func allowed(branch, p string, change change) bool {
	side, _, ok := strings.Cut(branch, "/")
	if !ok {
		return true // main 같은 가지는 합치는 곳이라 보지 않는다
	}
	who := owner(p)
	switch side {
	case "windows":
		return who == "windows" || p == "memory/LOG.md" || windowsMay(p, change)
	case "common", "linux":
		return who != "windows" || p == "docs/windows/STATUS.md" || p == "docs/windows/TO_VERIFY.md" || p == "docs/windows/REQUESTS.md" || p == "contracts/tests/expect_windows.json" || strings.HasPrefix(p, "internal/platform/windows/") && side == "common"
	}
	return false
}

// change 는 가지에서 그 파일이 어떻게 달라졌는지다.
type change struct {
	added bool     // 기준에는 없던 파일이다
	lines []string // 더하거나 뺀 줄(+나 -를 뗀 것)
}

// windowsMay 는 Windows 자리가 공통에서 손대도 되는 것이다(0.3에서 정했다. docs/windows/REQUESTS.md). 이 밖의 공통 파일은 부탁만 한다.
//  1. 새로 만드는 *_windows.go와 *_windows_test.go, 그리고 그 때문에 바뀌는 *_other.go의 빌드 태그 줄
//  2. third_party/engine.json
//  3. internal/engine/kopia의 사본 속 이름 확인: 새 파일 names.go와, kopia.go에서 그것을 부르는 두 줄(nameLines). 그 밖의 줄이 바뀌면 막는다
//  4. .github/workflows/windows.yml
//  5. 이 규칙 자신(tools/check_paths/)과 ROADMAP.md의 0.3 칸
func windowsMay(p string, c change) bool {
	only := func(ok func(string) bool) bool {
		return !c.added && len(c.lines) > 0 && !slices.ContainsFunc(c.lines, func(l string) bool { return !ok(l) })
	}
	switch base := path.Base(p); {
	case strings.HasSuffix(base, "_windows.go") || strings.HasSuffix(base, "_windows_test.go"):
		return c.added
	case strings.HasSuffix(base, "_other.go") || strings.HasSuffix(base, "_other_test.go"):
		return only(func(l string) bool { return strings.HasPrefix(l, "//go:build ") })
	case p == "internal/engine/kopia/kopia.go":
		return only(func(l string) bool { return slices.Contains(nameLines, strings.TrimSpace(l)) })
	case p == "internal/engine/kopia/names.go" || p == "internal/engine/kopia/names_rule_test.go":
		return c.added
	case p == "ROADMAP.md":
		return only(func(l string) bool { return strings.Contains(l, "0.3") || strings.TrimSpace(l) == "" })
	}
	return p == "third_party/engine.json" || p == ".github/workflows/windows.yml" || strings.HasPrefix(p, "tools/check_paths/")
}

// nameLines 는 kopia.go에서 바꿔도 되는 두 줄의 앞과 뒤다.
var nameLines = []string{
	`key := func(s string) (k [16]byte) { h := sha256.Sum256([]byte(s)); copy(k[:], h[:]); return }`,
	`key := func(s string) (k [16]byte) { h := sha256.Sum256([]byte(foldHere(s))); copy(k[:], h[:]); return }`,
	`if !ok || name == "" || path.Clean(name) != name || !filepath.IsLocal(filepath.FromSlash(name)) || twice || up != "." && !n.seen[key(up)] {`,
	`if !ok || name == "" || path.Clean(name) != name || !filepath.IsLocal(filepath.FromSlash(name)) || twice || up != "." && !n.seen[key(up)] || badHere(name) {`,
}

// changeOf 는 기준과 견줘 그 파일의 바뀐 줄을 읽는다.
func changeOf(base, p string) (c change, err error) {
	if _, err := out("git", "cat-file", "-e", base+":"+p); err != nil {
		c.added = true
	}
	d, err := out("git", "diff", "--unified=0", "--no-color", "--no-ext-diff", base+"...HEAD", "--", p)
	for l := range strings.Lines(d) {
		l = strings.TrimRight(l, "\r\n")
		if strings.HasPrefix(l, "+++") || strings.HasPrefix(l, "---") || l == "" || l[0] != '+' && l[0] != '-' {
			continue
		}
		c.lines = append(c.lines, l[1:])
	}
	return c, err
}

// banned 는 시험 프로그램이 가져다 쓰면 안 되는 것이다.
var banned = map[string][]string{
	"internal/drill":     {"internal/app", "internal/rescue", "web", "internal/db/pgsrc", "internal/db/mysrc", "internal/db/dbsrc"},
	"internal/db/pgroom": {"internal/db/pgsrc", "internal/app"},
	"internal/db/myroom": {"internal/db/mysrc", "internal/db/dbsrc", "internal/app"},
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
	files, err := out("git", "-c", "core.quotepath=false", "diff", "--name-only", "--no-renames", base+"...HEAD")
	if err != nil {
		say("%s와 견주지 못했습니다", base)
	}
	n := 0
	for _, f := range strings.Fields(files) {
		n++
		c, err := changeOf(base, f)
		if err != nil {
			say("%s가 어떻게 바뀌었는지 읽지 못했습니다", f)
		}
		if !allowed(branch, path.Clean(f), c) {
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
