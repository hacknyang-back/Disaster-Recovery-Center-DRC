package pgroom

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/proc"
)

// Version 은 프로그램 하나의 주 버전이다.
func Version(ctx context.Context, bin, program string) (int, error) {
	r, err := proc.Run(ctx, proc.Cmd{Path: filepath.Join(bin, program), Args: []string{"--version"}, Env: env(bin)})
	if err != nil {
		return 0, err
	}
	f := strings.Fields(string(r.Stdout))
	if len(f) < 3 {
		return 0, errors.New("버전을 읽지 못했습니다")
	}
	n := f[2]
	if i := strings.IndexFunc(n, func(r rune) bool { return r < '0' || r > '9' }); i > 0 { // 18.7, 18beta1
		n = n[:i]
	}
	return strconv.Atoi(n)
}

// FindBins 는 이 컴퓨터에 깔린 PostgreSQL 프로그램 폴더 가운데 주 버전이 맞는 것이다.
func FindBins(ctx context.Context, major int) string {
	l, _ := filepath.Glob("/usr/lib/postgresql/*/bin")
	m, _ := filepath.Glob("/usr/pgsql-*/bin")
	for _, d := range slices.Concat(l, m, []string{"/usr/local/pgsql/bin", "/usr/bin"}, filepath.SplitList(os.Getenv("PATH"))) {
		if !filepath.IsAbs(d) {
			continue
		}
		if _, err := os.Stat(filepath.Join(d, "postgres")); err != nil {
			continue
		}
		if v, err := Version(ctx, d, "postgres"); err == nil && v == major {
			return d
		}
	}
	return ""
}
