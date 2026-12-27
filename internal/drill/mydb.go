package drill

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/mylog"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/myroom"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
)

// myDB 는 MariaDB와 MySQL이다. PostgreSQL과 순서가 같다: 맞추고, 켜고, 기준점마다 멈춰 견주고, 부탁한 끝까지 간다.
// 다른 것은 돌리는 방법이다. PostgreSQL은 DB가 스스로 돌리다가 멈추고, 이쪽은 켜 둔 DB에 변경 기록을 그 자리까지만 넣어 준다.
func myDB(ctx context.Context, j DBJob, m core.Marks, l core.LogHead, r DBResult, fail func(error) DBResult) DBResult {
	t0 := time.Now()
	p := &myroom.Room{Bin: j.Bin, Tool: j.Tool, Root: filepath.Join(j.Room, DataDir), Logs: filepath.Join(j.Room, LogDir, WALDir), Fast: !j.Keep, Srv: m.Server, Log: l}
	defer p.Close()
	if err := p.Prepare(ctx); err != nil {
		r.BadBase = errors.Is(err, engine.ErrCorrupt)
		return fail(err)
	}
	if err := p.Boot(ctx); err != nil {
		return fail(err)
	}
	r.Start = time.Since(t0).Seconds()
	replay := func(to mylog.Pos) error {
		t := time.Now()
		defer func() { r.Replay += time.Since(t).Seconds() }()
		return p.Replay(ctx, to)
	}
	t := time.Now()
	_, statements, err := p.Check()
	if err != nil {
		return fail(err)
	}
	stop, err := p.End()
	if err != nil {
		return fail(err)
	}
	asOf := l.At
	if !j.At.IsZero() && j.At.Before(l.At) {
		mixed, unsure := 0, 0
		if stop, mixed, unsure, err = p.When(j.At); err != nil {
			return fail(err)
		}
		if asOf = j.At; m.Server.Kind == "mariadb" { // 그 초에 끝난 것은 넣지 않았다
			asOf = j.At.Truncate(time.Second)
			r.Notes = append(r.Notes, "MariaDB는 작업의 시각을 초까지만 적습니다. "+core.Stamp(asOf)+" 앞의 초까지 끝난 작업을 넣었습니다")
		}
		if unsure > 0 {
			r.Notes = append(r.Notes, fmt.Sprintf("이 시각 앞에 시작했지만 언제 끝났는지 알 수 없는 작업이 %d개 있어 모두 넣었습니다. 그때 노아가 DB를 보고 있지 않았습니다. 오래 걸린 삭제나 변경이 이 시각에 돌고 있었으면 그 결과까지 들어 있습니다", unsure))
			r.Doubts = append(r.Doubts, core.ProbClockMixed)
		}
		if mixed > 0 { // 서버의 시계가 뒤로 갔거나, 오래 걸린 명령이거나, 누가 시각을 정해 두고 쓴 것이다
			r.Notes = append(r.Notes, fmt.Sprintf("멈춘 곳 뒤에 시각이 더 앞선 작업이 %d개 있습니다. 시각과 순서가 뒤섞인 곳입니다. 앞뒤의 내용을 직접 확인하세요", mixed))
			r.Doubts = append(r.Doubts, core.ProbClockMixed)
		}
	}
	r.Replay += time.Since(t).Seconds()

	exact := map[string]bool{}
	seen := 0
	for _, k := range m.Marks {
		seen += len(k.DBs)
		if !j.At.IsZero() && !k.At.Before(j.At) {
			continue
		}
		at, err := mylog.ParsePos(k.LSN)
		if err != nil {
			return fail(fmt.Errorf("%w: %v", engine.ErrCorrupt, err))
		}
		if at.Num() > stop.Num() { // 부탁한 시각에 멈출 자리가 기준점보다 앞이다. 지나칠 수 없다
			continue
		}
		if err := replay(at); err != nil {
			return fail(err)
		}
		t := time.Now()
		rows, err := p.Compare(ctx, k, &r.DB)
		r.Compare += time.Since(t).Seconds()
		if err != nil {
			return fail(err)
		}
		r.Rows += rows
		for _, d := range k.DBs {
			exact[d.Name] = true
		}
		if r.DB.MarkAt.IsZero() || k.At.Before(r.DB.MarkAt) {
			r.DB.MarkAt = k.At
		}
	}
	if err := replay(stop); err != nil {
		return fail(err)
	}
	r.DB.Reached, r.AsOf = true, asOf

	// 비교하지 못한 DB도 표를 읽을 수는 있는지 본다. 읽혔다고 같은 것은 아니므로 "비교 못 함"으로 센다
	t = time.Now()
	names, err := p.Databases(ctx)
	if err != nil {
		return fail(fmt.Errorf("%w: %v", myroom.ErrStart, err))
	}
	for _, n := range names {
		if exact[n] {
			continue
		}
		s, err := p.Sum(ctx, n)
		if err == nil && slices.ContainsFunc(s.Tables, func(t core.TableSum) bool { return t.Why == "unreadable" }) {
			err = fmt.Errorf("%w: 읽지 못하는 표가 있습니다", engine.ErrCorrupt)
		}
		if err != nil {
			return fail(fmt.Errorf("%s: %w", n, err))
		}
		r.DB.Names = append(r.DB.Names, n+" (비교할 수 있는 기준점을 얻지 못함)")
		r.DB.Tables += max(1, len(s.Tables))
		if len(exact) > 0 {
			r.DB.Skipped += max(1, len(s.Tables))
		}
	}
	for _, n := range m.NoMark {
		if !exact[n] && !slices.Contains(names, n) {
			r.DB.Names = append(r.DB.Names, n+" (되살린 것에 없어 비교하지 못함)")
			r.DB.Tables++
			if len(exact) > 0 {
				r.DB.Skipped++
			}
		}
	}
	switch {
	case len(exact) > 0:
		r.DB.Mark = "exact"
	case seen > 0:
		r.DB.Mark = "not_comparable"
	}
	// 명령으로 적힌 기록은 다시 돌리면 원본과 다를 수 있다. 기준점에서 같았어도 그 뒤는 모른다.
	// MIXED도 봐주지 않는다. 서버가 안전하다고 고른 것인지, 누가 제 연결만 STATEMENT로 바꾼 것인지 기록에는 남지 않는다
	format := []string{m.Server.Settings["binlog_format"], l.Settings["binlog_format"]}
	if slices.Contains(format, "STATEMENT") || statements > 0 {
		r.Doubts = append(r.Doubts, core.ProbStatement)
	}
	r.Compare += time.Since(t).Seconds()
	if j.Keep {
		if err := p.Leave(ctx); err != nil {
			return fail(err)
		}
		_ = os.RemoveAll(filepath.Join(j.Room, LogDir))
		return r
	}
	p.Stop()
	if err := myroom.Inside(p.Root); err != nil {
		return fail(err)
	}
	return r
}
