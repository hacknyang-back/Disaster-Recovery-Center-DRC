package app

import (
	"fmt"
	"strings"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/manifest"
)

func checkScope(kind string, s core.Scope) error {
	for _, l := range [][]string{s.Exclude, s.Volatile, s.Must} {
		if len(l) > 500 {
			return fmt.Errorf("한 번에 500개까지 정할 수 있습니다")
		}
		for _, x := range l {
			if len(x) > 1024 || strings.ContainsAny(x, "\x00\n\r") {
				return fmt.Errorf("쓸 수 없는 이름입니다: %.40q", x)
			}
		}
	}
	return manifest.CheckScope(s)
}
