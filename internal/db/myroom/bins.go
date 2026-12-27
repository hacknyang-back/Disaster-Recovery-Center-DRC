package myroom

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/proc"
)

// Programs 는 되살리는 데 쓰는 프로그램 넷의 자리다.
type Programs struct {
	Server, Client, Binlog, Backup string
}

func names(maria bool) [4][]string {
	if maria {
		return [4][]string{{"mariadbd", "mysqld"}, {"mariadb", "mysql"}, {"mariadb-binlog", "mysqlbinlog"}, {"mariadb-backup", "mariabackup"}}
	}
	return [4][]string{{"mysqld"}, {"mysql"}, {"mysqlbinlog"}, {"xtrabackup"}}
}

// Product 는 사람이 부르는 이름이다.
func Product(kind string, major int) string {
	n := map[string]string{"mariadb": "MariaDB", "mysql": "MySQL"}[kind]
	return fmt.Sprintf("%s %d.%d", n, major/100, major%100)
}

// find 는 프로그램 하나를 bin과 그 옆의 sbin에서 찾는다. 배포판은 서버를 /usr/sbin에 둔다.
func find(dirs []string, names []string) string {
	for _, d := range dirs {
		if d == "" {
			continue
		}
		for _, in := range []string{d, filepath.Join(filepath.Dir(d), "sbin"), filepath.Join(filepath.Dir(d), "libexec")} {
			for _, n := range names {
				if st, err := os.Stat(filepath.Join(in, n)); err == nil && st.Mode().IsRegular() && st.Mode()&0o111 != 0 {
					return filepath.Join(in, n)
				}
			}
		}
	}
	return ""
}

var (
	version = regexp.MustCompile(`\b([0-9]{1,2})\.([0-9]{1,2})\.[0-9]{1,3}`)
	errNone = errors.New("프로그램이 없습니다")
)

// Version 은 프로그램 하나의 판이다. 11.8은 1108, 8.4는 804로 적는다.
func Version(ctx context.Context, path string) (major int, maria bool, err error) {
	r, err := proc.Run(ctx, proc.Cmd{Path: path, Args: []string{"--version"}, Env: env(path)})
	if err != nil {
		return 0, false, err
	}
	said := string(r.Stdout) + r.Stderr // xtrabackup은 오류 쪽에 적는다
	m := version.FindStringSubmatch(strings.ReplaceAll(said, path, ""))
	if m == nil {
		return 0, false, errors.New("버전을 읽지 못했습니다")
	}
	a, _ := strconv.Atoi(m[1])
	b, _ := strconv.Atoi(m[2])
	return a*100 + b, strings.Contains(said, "MariaDB"), nil
}

// Look 은 서버와 판이 같은 프로그램 넷이 다 있는지 본다. 없거나 판이 다르면 무엇이 어떤지 말한다.
// 백업 도구의 판이 다르면 뜬 것을 되살리지 못하거나, 조용히 틀릴 수 있다. 억지로 쓰는 길은 두지 않는다.
func Look(ctx context.Context, kind string, major int, bin, tool string) (p Programs, err error) {
	maria := kind == "mariadb"
	n := names(maria)
	for i, to := range []*string{&p.Server, &p.Client, &p.Binlog, &p.Backup} {
		dirs := []string{bin}
		if i == 3 {
			dirs = []string{tool, bin, "/usr/bin"}
		}
		if *to = find(dirs, n[i]); *to == "" {
			at := bin
			if i == 3 && tool != "" {
				at = tool
			}
			return p, fmt.Errorf("%w: %s에 %s가 없습니다", errNone, at, n[i][0])
		}
		v, m, err := Version(ctx, *to)
		if err != nil {
			return p, fmt.Errorf("%s의 판을 읽지 못했습니다: %v", *to, err)
		}
		if v != major || m != maria {
			return p, fmt.Errorf("%s은(는) %d.%d판입니다. %s의 것이 있어야 합니다", *to, v/100, v%100, Product(kind, major))
		}
	}
	return p, nil
}

// FindBins 는 이 컴퓨터에 깔린 것 가운데 판이 맞는 프로그램 폴더다.
func FindBins(ctx context.Context, kind string, major int) string {
	l, _ := filepath.Glob("/usr/local/m*/bin")
	m, _ := filepath.Glob("/opt/m*/bin")
	for _, d := range slices.Concat([]string{"/usr/bin"}, l, m, filepath.SplitList(os.Getenv("PATH"))) {
		if !filepath.IsAbs(d) {
			continue
		}
		s := find([]string{d}, names(kind == "mariadb")[0])
		if s == "" || find([]string{d}, names(kind == "mariadb")[1]) == "" {
			continue
		}
		if v, maria, err := Version(ctx, s); err == nil && v == major && maria == (kind == "mariadb") {
			return d
		}
	}
	return ""
}

// env 는 프로그램이 제 옆의 라이브러리를 찾게 한다. 사람의 설정과 환경은 물려주지 않는다.
func env(path string) []string {
	lib := filepath.Join(filepath.Dir(filepath.Dir(path)), "lib")
	return []string{"LC_ALL=C", "TZ=UTC", "PATH=/usr/bin:/bin", "HOME=/nonexistent", "MYSQL_HISTFILE=/dev/null", "LD_LIBRARY_PATH=" + lib + ":" + filepath.Join(lib, "private")}
}
