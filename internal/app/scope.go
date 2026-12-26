package app

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/text/unicode/norm"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/manifest"
)

// onDisk 는 규칙에 적은 이름을 디스크에서 쓰는 이름으로 맞춘다. 한글은 같아 보여도 두 가지로 적힐 수 있다(맥에서 온 파일은 자모를 풀어 적는다).
// 맞추지 않으면 빼기로 한 폴더가 빠지지 않는다. 같은 이름이 있으면 그대로 둔다.
func onDisk(root, rule string, seen map[string][]os.DirEntry) string {
	at, parts := root, strings.Split(rule, "/")
	for i, p := range parts {
		if _, err := os.Lstat(filepath.Join(at, p)); err != nil {
			l, ok := seen[at]
			if !ok { // 규칙이 많아도 폴더 하나는 한 번만 읽는다
				l, _ = os.ReadDir(at)
				seen[at] = l
			}
			j := slices.IndexFunc(l, func(e os.DirEntry) bool { return norm.NFC.String(e.Name()) == norm.NFC.String(p) })
			if j < 0 {
				break
			}
			parts[i] = l[j].Name()
		}
		at = filepath.Join(at, parts[i])
	}
	return strings.Join(parts, "/")
}

const maxScope = 64 << 10 // 정한 이름은 기록마다 함께 적히므로 모두 합쳐 이만큼까지다

// tidy 는 같은 것을 가리키는 여러 모양("a/", "a/../b")을 하나로 맞춘다. 기록표와 엔진이 다르게 읽지 않게 하려는 것이다.
func tidy(s core.Scope, root string) core.Scope {
	seen := map[string][]os.DirEntry{}
	for _, l := range []*[]string{&s.Exclude, &s.Volatile, &s.Must} {
		var out []string
		for _, x := range *l {
			if x != "" {
				if x = path.Clean(filepath.ToSlash(x)); root != "" && filepath.IsLocal(x) {
					x = onDisk(root, x, seen)
				}
			}
			if !slices.Contains(out, x) {
				out = append(out, x)
			}
		}
		*l = out
	}
	return s
}

// fewRules 는 수와 길이만 본다. 디스크를 읽기 전에 부른다.
func fewRules(s core.Scope) error {
	total := 0
	for _, l := range [][]string{s.Exclude, s.Volatile, s.Must} {
		if len(l) > 500 {
			return fmt.Errorf("한 번에 500개까지 정할 수 있습니다")
		}
		for _, x := range l {
			if len(x) > 1024 || strings.ContainsAny(x, "\x00\n\r") {
				return fmt.Errorf("쓸 수 없는 이름입니다: %.40q", x)
			}
			if total += len(x); total > maxScope {
				return fmt.Errorf("정한 이름이 모두 합쳐 너무 깁니다. 윗폴더 하나로 묶어 주세요")
			}
		}
	}
	return nil
}

func checkScope(kind string, s core.Scope) error {
	if err := fewRules(s); err != nil {
		return err
	}
	if kind != "folder" {
		if len(s.Exclude) > 0 {
			return errors.New("DB는 통째로 뜨므로 일부를 뺄 수 없습니다")
		}
		return nil
	}
	return manifest.CheckScope(s)
}
