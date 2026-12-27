package myroom

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/mylog"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
)

// 전체 사본 폴더 안의 자리.
const (
	DataDir  = "data"
	ConfDir  = "conf"
	listName = "files.json"
)

var (
	// ErrNotReached 는 부탁한 지점에 닿기 전에 변경 기록이 끝나거나 막힌 것이다.
	ErrNotReached = errors.New("부탁한 지점까지 되살아나지 않고 더 이른 곳에서 멈췄습니다")
	// ErrStart 는 되살린 DB가 켜지지 않은 것이다.
	ErrStart = errors.New("되살린 DB가 켜지지 않습니다")
	// ErrUnsafe 는 되살리다가 이 폴더 밖을 건드릴 수 있는 사본이다.
	ErrUnsafe = errors.New("되살리면 폴더 밖을 건드릴 수 있는 사본입니다")
)

// StartPos 는 백업 도구가 적어 둔, 이 사본에 이어 돌릴 첫 자리다.
func StartPos(data string) (mylog.Pos, error) {
	for _, n := range []string{"mariadb_backup_binlog_info", "xtrabackup_binlog_info"} {
		b, err := os.ReadFile(filepath.Join(data, n))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return mylog.Pos{}, err
		}
		if f := strings.Split(strings.TrimSpace(string(b)), "\t"); len(f) >= 2 {
			return mylog.ParsePos(f[0] + ":" + f[1])
		}
		break
	}
	return mylog.Pos{}, errors.New("백업 도구가 변경 기록의 자리를 적지 않았습니다")
}

func list(root string) (map[string]int64, error) {
	out := map[string]int64{}
	data := filepath.Join(root, DataDir)
	return out, filepath.WalkDir(data, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(data, p)
		if !e.Type().IsRegular() || strings.HasSuffix(rel, ".isl") { // .isl은 표의 자료가 폴더 밖에 있다는 쪽지다
			return fmt.Errorf("%w: %.80q", ErrUnsafe, rel)
		}
		i, err := e.Info()
		if err == nil {
			out[rel] = i.Size()
		}
		return err
	})
}

// WriteList 는 뜬 파일의 이름과 크기를 적어 둔다. 백업 도구에는 빠진 파일을 알아내는 방법이 없다. 내용이 바뀐 것은 저장소와 InnoDB의 합계가 잡는다.
func WriteList(root string) error {
	l, err := list(root)
	if err != nil {
		return err
	}
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(root, ConfDir, listName), b, 0o600)
}

// Verify 는 되살린 파일이 뜬 그대로 다 있는지 본다.
func Verify(root string) error {
	b, err := os.ReadFile(filepath.Join(root, ConfDir, listName))
	want := map[string]int64{}
	if err != nil || json.Unmarshal(b, &want) != nil || len(want) == 0 {
		return engine.Detail(engine.ErrCorrupt, "뜬 파일의 목록이 없습니다")
	}
	got, err := list(root)
	if err != nil {
		return err
	}
	var bad []string
	for n, size := range want {
		if g, ok := got[n]; !ok || g != size {
			bad = append(bad, n)
		}
	}
	for n := range got {
		if _, ok := want[n]; !ok {
			bad = append(bad, n)
		}
	}
	if len(bad) > 0 {
		slices.Sort(bad)
		return engine.Detail(engine.ErrCorrupt, "뜬 것과 다른 파일: "+strings.Join(bad[:min(len(bad), 10)], ", "))
	}
	return nil
}

// Inside 는 폴더 밖을 가리키는 것이 없는지 본다.
func Inside(root string) error {
	_, err := list(root)
	return err
}
