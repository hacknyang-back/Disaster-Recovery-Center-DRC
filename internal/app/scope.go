package app

import (
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/manifest"
)

const maxScope = 64 << 10 // 정한 이름은 기록마다 함께 적히므로 모두 합쳐 이만큼까지다

// tidy 는 같은 것을 가리키는 여러 모양("a/", "a/../b")을 하나로 맞춘다. 기록표와 엔진이 다르게 읽지 않게 하려는 것이다.
func tidy(s core.Scope) core.Scope {
	for _, l := range []*[]string{&s.Exclude, &s.Volatile, &s.Must} {
		var out []string
		for _, x := range *l {
			if x != "" {
				x = path.Clean(filepath.ToSlash(x))
			}
			if !slices.Contains(out, x) {
				out = append(out, x)
			}
		}
		*l = out
	}
	return s
}

func checkScope(kind string, s core.Scope) error {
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
	return manifest.CheckScope(s)
}
