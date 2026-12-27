// Package dbrescue 는 DB의 사본을 새 폴더에 되살린다. 받은 것을 떼어 놓은 칸 안에서 켜서 부탁한 시각까지 돌리고, 원본의 기록과 견준 다음 꺼 둔다.
// 운영 DB에 닿는 코드는 여기에도 없다. 켜는 것은 사람이 한다.
package dbrescue

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgroom"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/drill"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform"
)

type Spec struct {
	Host   drill.Host
	Item   string
	Into   engine.EmptyDir
	Truth  string // 원본 기록 사본
	Base   engine.Snapshot
	Log    engine.Snapshot
	At     time.Time // 이 시각까지. 비우면 끝까지
	Bin    string    // PostgreSQL 프로그램 폴더. 비우면 찾는다
	Hidden []string  // 칸에서 보이면 안 되는 자리(운영 DB의 폴더, 저장소)
	Say    func(string)
	Prog   engine.Progress
}

type Result struct {
	drill.DBResult
	Fetch float64
	Bin   string
	Major int
	Data  string // 되살린 데이터 폴더
	Base  bool   // 안 됐을 때, 전체 사본 쪽이 탈인가
	Odd   bool   // 다 받았는데 켜지지 않거나 부탁한 데까지 가지 않는다. 변경 기록의 탈일 수 있다
}

// Restore 는 끝까지 한다. 오류로 끝나도 받은 자료는 지우지 않는다.
func Restore(ctx context.Context, x engine.Session, s Spec) (r Result, err error) {
	if s.Say == nil {
		s.Say = func(string) {}
	}
	root := s.Into.Path()
	t0 := time.Now()
	fetch := func(id, dir string) error {
		d, err := engine.NewEmptyDir(filepath.Join(root, dir))
		if err == nil {
			_, err = x.Restore(ctx, id, "", d, s.Prog)
		}
		return err
	}
	// 작은 기록부터 받아 켤 수 있는지 본다. 큰 자료를 몇 시간 받고 나서 PostgreSQL이 없다고 하지 않는다. 여기 것이 없어 안 된 일을 자료가 깨졌다고 하지도 않는다
	r.Base = true // 원본의 기록은 전체 사본에 딸린 것이다. 이것을 못 읽으면 앞의 전체 사본으로 간다
	if err := fetch(s.Truth, drill.TruthDir); err != nil {
		return r, err
	}
	var m core.Marks
	if err := pgroom.ReadJSON(filepath.Join(root, drill.TruthDir, drill.MarksName), core.FormatMarks, &m); err != nil {
		return r, engine.Detail(engine.ErrCorrupt, "원본의 기록을 읽지 못했습니다: "+err.Error())
	}
	r.Base = false
	if runtime.GOOS == "windows" { // Windows의 PostgreSQL은 리눅스에서 뜬 파일을 켜지 못한다. 깔라고 하면 헛수고를 시킨다
		return r, fmt.Errorf("이 DB(PostgreSQL %d)는 리눅스에서 만든 사본입니다. Windows에서는 켤 수 없습니다. 리눅스 컴퓨터에서 같은 종이로 되살리세요", m.Server.Major)
	}
	if r.Major, r.Bin = m.Server.Major, s.Bin; r.Bin == "" {
		if r.Bin = pgroom.FindBins(ctx, r.Major); r.Bin == "" {
			return r, fmt.Errorf("이 컴퓨터에 PostgreSQL %d이 없습니다. 깔고 다시 하세요(폴더는 --pg로 알려 줄 수 있습니다)", r.Major)
		}
	}
	if v, err := pgroom.Version(ctx, r.Bin, "postgres"); err != nil || v != r.Major {
		return r, fmt.Errorf("이 DB에는 PostgreSQL %d의 프로그램이 있어야 합니다. %s에 있는 것은 쓸 수 없습니다", r.Major, r.Bin)
	}
	for _, n := range []string{"pg_verifybackup", "pg_waldump", "pg_ctl"} {
		if _, err := os.Stat(filepath.Join(r.Bin, n)); err != nil {
			return r, fmt.Errorf("%s에 %s가 없습니다. PostgreSQL %d의 서버 묶음을 모두 깔고 다시 하세요", r.Bin, n, r.Major)
		}
	}
	for _, p := range []struct{ id, dir string }{{s.Log.ID, drill.LogDir}, {s.Base.ID, drill.DataDir}} {
		r.Base = p.id == s.Base.ID
		if err := fetch(p.id, p.dir); err != nil {
			return r, err
		}
	}
	r.Base, r.Fetch = false, time.Since(t0).Seconds()
	in, ro, err := drill.BindPG(r.Bin)
	if err != nil {
		return r, err
	}
	s.Say("받은 DB를 떼어 놓은 칸에서 켜서 부탁한 지점까지 돌리고, 원본의 기록과 견줍니다")
	pr := platform.Probe{Hidden: s.Hidden, DenyWrite: append([]string{"/usr"}, s.Hidden...)}
	home, err := os.UserHomeDir()
	if err == nil && home != "/" {
		pr.Hidden, pr.DenyWrite = append(pr.Hidden, home), append(pr.DenyWrite, home)
	}
	if err := s.Host.Run(ctx, "drc-drill", root, ro, false, &pr, func() any {
		return drill.DBJob{DB: true, Room: drill.InRoom, Item: s.Item, Bin: in, Libc: s.Host.Plat.Describe().Libc, At: s.At, Keep: true, Probe: pr}
	}, &r.DBResult); err != nil {
		return r, err
	}
	if r.Problem != "" {
		text := core.ProblemText([]core.Problem{{Code: r.Problem}}) + "\n" + r.Detail
		r.Base, r.Odd = r.BadBase, r.Problem == core.ProbNotReached || r.Problem == "db_not_started"
		if r.Problem == "corrupt" { // 받은 것이 깨져 있다. 앞의 사본이면 될 수도 있다
			return r, engine.Detail(engine.ErrCorrupt, text)
		}
		return r, errors.New(text)
	}
	// 칸 안의 DB가 폴더를 링크로 바꿔 놓았으면 아래의 옮기기가 엉뚱한 자리를 건드린다. 칸이 끝난 뒤에 여기서 다시 본다
	for _, n := range []string{"", "data", "ts", "conf"} {
		if st, err := os.Lstat(filepath.Join(root, drill.DataDir, n)); err == nil && !st.IsDir() {
			return r, fmt.Errorf("%w: %s", pgroom.ErrUnsafe, n)
		}
	}
	if err := pgroom.Inside(filepath.Join(root, drill.DataDir)); err != nil {
		return r, err
	}
	// 사람이 찾기 쉽게 한 겹 올린다. 표 공간의 링크는 상대 경로라 함께 옮기면 그대로 맞는다
	deep := filepath.Join(root, ".받은 것")
	if err := os.Rename(filepath.Join(root, drill.DataDir), deep); err != nil {
		return r, err
	}
	for _, n := range []string{"data", "ts", "conf"} {
		if err := os.Rename(filepath.Join(deep, n), filepath.Join(root, n)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return r, err
		}
	}
	_ = os.Remove(deep)
	r.Data = filepath.Join(root, "data")
	return r, nil
}

// Said 는 결과를 한 줄로 말한다. 부탁한 시각까지 가지 못했으면 거기까지의 내용이 모두 같아도 됐다고 하지 않는다.
func (r Result) Said(at time.Time) (ok bool, text string) {
	ok, text = core.DBText(r.DB, r.Rows, r.AsOf, r.Missing, r.Scope)
	if !at.IsZero() && r.AsOf.Before(at) {
		return false, "부탁한 시각(" + core.Stamp(at) + ")까지의 변경 기록이 저장소에 없습니다. 그보다 앞에서 멈췄습니다. " + text
	}
	return
}

// HowToStart 는 되살린 DB를 켜 보는 명령이다.
func (r Result) HowToStart() string {
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	return fmt.Sprintf("%s -D %s -l %s start", q(filepath.Join(r.Bin, "pg_ctl")), q(r.Data), q(filepath.Join(filepath.Dir(r.Data), "db.log")))
}
