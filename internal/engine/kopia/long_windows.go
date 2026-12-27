package kopia

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf16"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
)

// Windows의 명령줄은 32,767자까지다. 뺄 것이 수백 개면 한 번에 넘기지 못해 백업이 통째로 실패한다. 그때만 나눠서 넘긴다.
const longLine = 16000

// LongBackup 은 Backup과 같다. 뺄 것이 많으면 여러 번에 나눠 건다. 그 다음은 공통의 Backup을 그대로 옮긴 것이다(TestCopiedFromCommon이 지킨다).
func LongBackup(ctx context.Context, s engine.Session, b engine.BackupSpec, p engine.Progress) (engine.Snapshot, error) {
	parts := batches(b.Exclude)
	x, ok := s.(*session)
	if !ok || len(parts) < 2 {
		return s.Backup(ctx, b, p)
	}
	var none engine.Snapshot
	if x.ro {
		return none, engine.ErrDenied
	}
	if !filepath.IsAbs(b.ReadFrom) || !strings.HasPrefix(b.RecordAs, "/") {
		return none, errors.New("절대 경로가 아닙니다")
	}
	src := "drc@drc:" + b.RecordAs
	if _, err := x.run(ctx, "policy", "set", src, "--no-auto-maintenance", "--clear-ignore"); err != nil {
		return none, err
	}
	for _, l := range parts { // 더하기만 하므로 앞의 것에 쌓인다
		if _, err := x.run(ctx, slices.Concat([]string{"policy", "set", src, "--no-auto-maintenance"}, l)...); err != nil {
			return none, err
		}
	}
	args := []string{"snapshot", "create", "--no-auto-maintenance", "--json", "--override-source=" + src}
	for k, v := range b.Tags {
		args = append(args, "--tags="+k+":"+v)
	}
	if b.Rehash {
		args = append(args, "--force-hash=100")
	}
	out, err := x.run(ctx, append(args, "--", b.ReadFrom)...)
	if ctx.Err() != nil {
		return none, ctx.Err()
	}
	var j jsonSnap
	if json.Unmarshal(lastJSON(out), &j) != nil || j.ID == "" {
		if err == nil {
			err = fmt.Errorf("%w: 엔진이 사본 번호를 주지 않았습니다", engine.ErrUnknown)
		}
		return none, err
	}
	all, lerr := x.List(ctx)
	if lerr != nil {
		return none, lerr
	}
	i := slices.IndexFunc(all, func(s engine.Snapshot) bool { return s.ID == j.ID })
	if i < 0 {
		return none, fmt.Errorf("%w: 끝났다고 했지만 목록에 새 사본이 없습니다", engine.ErrUnknown)
	}
	if all[i].Failed > 0 {
		return all[i], engine.Detail(engine.ErrPartial, fmt.Sprintf("%d개", all[i].Failed))
	}
	return all[i], err
}

func batches(exclude []string) (out [][]string) {
	n := 0
	for _, e := range exclude {
		a := "--add-ignore=" + ignorePattern(e)
		size := len(utf16.Encode([]rune(a))) + 8 // 따옴표와 빈칸
		if len(out) == 0 || n+size > longLine {
			out, n = append(out, nil), 0
		}
		out[len(out)-1], n = append(out[len(out)-1], a), n+size
	}
	return
}
