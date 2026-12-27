package drill

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/myroom"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgroom"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgsum"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform"
)

// DB 사본의 정해진 자리.
const (
	LogDir    = "log" // 변경 기록 사본. log.json과 wal/
	WALDir    = "wal"
	MarksName = "marks.json"
	LogName   = "log.json"
)

// DBJob 에는 비밀도, 접속할 주소도 없다. 칸 안에 푼 폴더를 스스로 켜고, 스스로 만든 소켓으로만 들어간다.
type DBJob struct {
	DB    bool           `json:"db"` // 언제나 참. 폴더 비교와 가른다
	Room  string         `json:"room"`
	Item  string         `json:"item"`
	Bin   string         `json:"bin"`            // DB 프로그램
	Tool  string         `json:"tool,omitempty"` // 백업 도구가 다른 폴더에 있으면 그 자리
	Libc  string         `json:"libc"`
	At    time.Time      `json:"at,omitzero"` // 이 시각까지. 비우면 받아 둔 끝까지
	Keep  bool           `json:"keep"`        // 진짜 되살리기: 끝난 뒤 사람이 켤 수 있게 둔다
	Probe platform.Probe `json:"probe"`
}

type DBResult struct {
	Proof   platform.Proof `json:"proof"`
	Problem string         `json:"problem,omitempty"`
	Detail  string         `json:"detail,omitempty"`
	BadBase bool           `json:"bad_base,omitempty"` // 전체 사본의 파일이 빠졌거나 바뀌었다
	AsOf    time.Time      `json:"as_of,omitzero"`     // 어느 순간까지 되살렸나
	Scope   core.Scope     `json:"scope"`
	DB      core.DBCompare `json:"db"`
	Rows    int64          `json:"rows"`
	Start   float64        `json:"start"`
	Replay  float64        `json:"replay"`
	Compare float64        `json:"compare"`
	Notes   []string       `json:"notes,omitempty"`
	Doubts  []string       `json:"doubts,omitempty"`  // 견준 것은 같아도 초록이라고 할 수 없는 까닭
	Missing []string       `json:"missing,omitempty"` // 꼭 있어야 하는데 없거나 빈 표
}

// DB 는 되살린 DB를 네트워크 없는 칸에서 켜서, 기준점마다 멈춰 원본의 기록과 견주고, 부탁한 끝까지 간다.
func DB(ctx context.Context, in io.Reader) (r DBResult) {
	fail := func(err error) DBResult {
		r.Problem, r.Detail = engine.Code(err), err.Error()
		switch {
		case errors.Is(err, pgroom.ErrNotReached), errors.Is(err, myroom.ErrNotReached):
			r.Problem = core.ProbNotReached
		case errors.Is(err, pgroom.ErrStart), errors.Is(err, myroom.ErrStart):
			r.Problem = "db_not_started"
		case errors.Is(err, pgroom.ErrUnsafe), errors.Is(err, myroom.ErrUnsafe):
			r.Problem = "db_unsafe"
		}
		return r
	}
	var j DBJob
	if err := json.NewDecoder(in).Decode(&j); err != nil {
		return fail(errors.New("부탁을 읽지 못했습니다"))
	}
	if r.Proof = j.Probe.Try(); !r.Proof.OK(true) {
		r.Problem, r.Detail = core.ProbNoIsolation, fmt.Sprint(r.Proof.Leaks)
		return
	}
	var m core.Marks
	var l core.LogHead
	if err := pgroom.ReadJSON(filepath.Join(j.Room, TruthDir, MarksName), core.FormatMarks, &m); err != nil {
		r.BadBase = true
		return fail(fmt.Errorf("%w: 원본의 기록을 읽지 못했습니다: %v", engine.ErrCorrupt, err))
	}
	if err := pgroom.ReadJSON(filepath.Join(j.Room, LogDir, LogName), core.FormatLog, &l); err != nil {
		return fail(fmt.Errorf("%w: 변경 기록의 첫 장을 읽지 못했습니다: %v", engine.ErrCorrupt, err))
	}
	if m.Item != j.Item || l.Item != j.Item || m.Server.System != l.System || !core.KnownDB(m.Server.Kind) {
		return fail(fmt.Errorf("%w: 서로 다른 DB의 기록이 섞여 있습니다", engine.ErrCorrupt))
	}
	r.Scope, r.Notes, r.Missing = m.Scope, m.Notes, m.Missing()
	r.DB = core.DBCompare{Mark: "none", MarksTried: m.Try.Tried, MarksGot: m.Try.Got, SchemaEqual: true, IndexCheck: "not_needed"}
	if m.Server.Kind != "postgres" {
		return myDB(ctx, j, m, l, r, fail)
	}

	t0 := time.Now()
	root := filepath.Join(j.Room, DataDir)
	if err := pgroom.Verify(ctx, j.Bin, filepath.Join(root, "data")); err != nil {
		r.BadBase = errors.Is(err, engine.ErrCorrupt)
		return fail(err)
	}
	p := &pgroom.Room{Bin: j.Bin, Root: root, WAL: filepath.Join(j.Room, LogDir, WALDir), Fast: !j.Keep, Srv: m.Server, Log: l}
	if err := p.Prepare(ctx); err != nil {
		p.Close()
		return fail(err)
	}
	defer p.Close()
	r.Start = time.Since(t0).Seconds()
	start := func(g pgroom.Goal) (*pgsum.Conn, error) {
		t := time.Now()
		c, err := p.Start(ctx, g)
		r.Replay += time.Since(t).Seconds()
		return c, err
	}

	exact := map[string]bool{}
	seen := map[string]core.DBSum{}
	for _, k := range m.Marks {
		for _, d := range k.DBs {
			seen[d.Name] = d
		}
		if !j.At.IsZero() && !k.At.Before(j.At) { // 부탁한 시각 뒤의 기준점은 지나칠 수 없다
			continue
		}
		c, err := start(pgroom.Goal{Name: k.Name})
		if err != nil {
			return fail(err)
		}
		t := time.Now()
		ok, rows, err := p.Compare(ctx, c, k, &r.DB)
		c.Close()
		r.Compare += time.Since(t).Seconds()
		if err != nil {
			return fail(err)
		}
		if ok {
			r.Rows += rows
			for _, d := range k.DBs {
				exact[d.Name] = true
			}
			if r.DB.MarkAt.IsZero() || k.At.Before(r.DB.MarkAt) {
				r.DB.MarkAt = k.At
			}
		}
	}

	goal, asOf := pgroom.Goal{Name: l.Name}, l.At
	if l.Name == "" { // 끊긴 줄의 끝. 이름표를 남길 수 없었으므로 시각으로 멈춘다
		goal = pgroom.Goal{Time: l.At}
	}
	if !j.At.IsZero() && j.At.Before(l.At) {
		goal, asOf = pgroom.Goal{Time: j.At}, j.At
	}
	c, err := start(goal) // 못 닿으면 실패다. 끝까지 돌려 놓고 부탁한 시각이라고 하지 않는다. 담을 때 이름표 뒤에 작업 하나를 끝내 두므로, l.At보다 앞의 시각에는 반드시 멈출 곳이 있다
	if err != nil {
		return fail(err)
	}
	r.DB.Reached, r.AsOf = true, asOf

	// 비교하지 못한 DB도 표를 읽을 수는 있는지 본다. 읽혔다고 같은 것은 아니므로 "비교 못 함"으로 센다
	t := time.Now()
	names, err := pgsum.Databases(ctx, c)
	c.Close()
	if err != nil {
		return fail(fmt.Errorf("%w: %v", pgroom.ErrStart, err))
	}
	opened := false
	open := func() error { // 쓸 수 있게 연다. 원본에서 끝나지 않은 작업은 이때 취소된다
		if opened {
			return nil
		}
		c, err := start(pgroom.Goal{Name: goal.Name, Time: goal.Time, Open: true})
		if err == nil {
			opened = true
			c.Close()
		}
		return err
	}
	for _, n := range names {
		if exact[n] {
			continue
		}
		s, err := p.Sum(ctx, n)
		is := func(why string) bool {
			return slices.ContainsFunc(s.Tables, func(t core.TableSum) bool { return t.Why == why })
		}
		if err == nil && is("locked") { // 원본에서 누가 표를 통째로 붙잡고 있던 순간이면, 그 잠금까지 되살아나 읽을 수 없다
			if err = open(); err == nil {
				s, err = p.Sum(ctx, n)
			}
		}
		if err == nil && is("unreadable") {
			err = fmt.Errorf("%w: 읽지 못하는 표가 있습니다", engine.ErrCorrupt)
		}
		if err != nil {
			return fail(fmt.Errorf("%s: %w", n, err))
		}
		r.DB.Names = append(r.DB.Names, n+" (비교할 수 있는 기준점을 얻지 못함)")
		if len(exact) > 0 {
			n := max(1, len(s.Tables))
			r.DB.Tables += n
			r.DB.Skipped += n
		} else {
			r.DB.Tables += len(s.Tables)
		}
	}
	for _, n := range m.NoMark { // 접속을 막아 둔 DB는 여기서도 열 수 없다. 사본에는 들어 있지만 견주지 못했다고 말한다
		if !exact[n] && !slices.Contains(names, n) {
			r.DB.Names = append(r.DB.Names, n+" (접속할 수 없어 비교하지 못함)")
			r.DB.Tables++
			if len(exact) > 0 {
				r.DB.Skipped++
			}
		}
	}
	switch {
	case len(exact) > 0:
		r.DB.Mark = "exact"
	case len(seen) > 0:
		r.DB.Mark = "not_comparable"
	}
	r.Compare += time.Since(t).Seconds()

	if want := m.Server.Libc; want != j.Libc || want == "" { // 글자 정렬이 다르면 글자 색인이 틀어질 수 있다
		r.DB.IndexCheck = "not_done"
		if err := open(); err != nil {
			return fail(err)
		}
		t := time.Now()
		ok, said, err := p.Amcheck(ctx)
		r.Compare += time.Since(t).Seconds()
		switch {
		case err != nil:
			r.Notes = append(r.Notes, "색인을 확인하지 못했습니다: "+err.Error())
		case ok:
			r.DB.IndexCheck = "ok"
		default:
			r.DB.IndexCheck = "failed"
			r.Notes = append(r.Notes, said)
		}
	} else if j.Keep {
		if err := open(); err != nil {
			return fail(err)
		}
	}
	if p.Stop(); !j.Keep {
		if err := pgroom.Inside(root); err != nil {
			return fail(err)
		}
	}
	if j.Keep {
		if err := p.Leave(); err != nil {
			return fail(err)
		}
		_ = os.RemoveAll(filepath.Join(j.Room, LogDir))
	}
	return r
}
