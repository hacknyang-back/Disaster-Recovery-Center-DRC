package pgroom

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgsum"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/proc"
)

// Compare 는 기준점 하나에서 멈춘 DB(c)를 원본의 기록과 견줘 out에 더한다. 같은 순간이라고 확인되지 않으면 견주지 않고 거짓을 돌려준다.
func (r *Room) Compare(ctx context.Context, c *pgsum.Conn, m core.Mark, out *core.DBCompare) (exact bool, rows int64, err error) {
	if err = r.at(ctx, c, m.LSN); err != nil {
		return
	}
	bad, err := hidden(ctx, c, m.Snapshot)
	if err != nil || bad > 0 { // 원본은 "아직 진행 중"으로 봤는데 여기서는 끝나 있다. 두 순간이 다르므로 견주지 않는다
		return false, 0, err
	}
	for _, d := range m.DBs {
		got, err := r.Sum(ctx, d.Name)
		if err != nil {
			return false, rows, fmt.Errorf("%s: %w", d.Name, err)
		}
		for _, t := range got.Tables {
			rows += t.Rows
		}
		pgsum.Diff(d, got, out)
	}
	return true, rows, nil
}

// Dial 은 켜져 있는 DB 하나에 붙는다.
func (r *Room) Dial(ctx context.Context, db string) (*pgsum.Conn, error) {
	return pgsum.Dial(ctx, pgsum.Addr{Host: r.run, Port: 5432, User: r.Srv.Admin, DB: db})
}

// Sum 은 켜져 있는 DB 하나의 표를 모두 읽는다.
func (r *Room) Sum(ctx context.Context, db string) (core.DBSum, error) {
	c, err := r.Dial(ctx, db)
	if err != nil {
		return core.DBSum{}, err
	}
	defer c.Close()
	if err := errors.Join(pgsum.Fix(ctx, c), pgsum.Begin(ctx, c)); err != nil {
		return core.DBSum{}, err
	}
	return pgsum.Sum(ctx, c, db, nil, nil)
}

// at 은 되살아난 자리가 부탁한 자리인지 DB에 직접 묻는다.
func (r *Room) at(ctx context.Context, c *pgsum.Conn, want string) error {
	w, err := pgsum.ParseLSN(want)
	if err != nil {
		return err
	}
	v, err := c.One(ctx, `select coalesce(pg_last_wal_replay_lsn(),'0/0')::text`)
	if err != nil {
		return err
	}
	if got, err := pgsum.ParseLSN(v); err != nil || got < w {
		return fmt.Errorf("%w\n%s까지 가야 하는데 %s에서 멈췄습니다", ErrNotReached, want, v)
	}
	return nil
}

// hidden 은 원본의 모습에서 아직 끝나지 않았던 작업 가운데 여기서 끝난 것으로 나오는 수다.
func hidden(ctx context.Context, c *pgsum.Conn, snapshot string) (int, error) {
	f := strings.SplitN(snapshot, ":", 3)
	if len(f) != 3 {
		return 0, errors.New("기준점의 모습을 읽지 못했습니다")
	}
	hi, err := strconv.ParseUint(f[1], 10, 64)
	if err != nil {
		return 0, err
	}
	v, err := c.One(ctx, `select pg_snapshot_xmax(pg_current_snapshot())::text`)
	if err != nil {
		return 0, err
	}
	next, err := strconv.ParseUint(v, 10, 64)
	if err != nil {
		return 0, err
	}
	if next > hi+10_000_000 {
		return 0, errors.New("기준점의 모습과 되살린 DB가 너무 멉니다")
	}
	n, err := c.One(ctx, `select count(*)::text from (select unnest(string_to_array(nullif($1,''),','))::text x union all select g::text from generate_series($2::bigint,$3::bigint-1) g) q where pg_xact_status(x::xid8)='committed'`, f[2], f[1], v)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(n)
}

// Amcheck 는 글자 정렬이 다른 컴퓨터에서 되살렸을 때 색인을 하나씩 확인한다. DB가 열려 있어야 한다.
func (r *Room) Amcheck(ctx context.Context) (ok bool, detail string, err error) {
	x, err := proc.Run(ctx, proc.Cmd{Path: filepath.Join(r.Bin, "pg_amcheck"), Env: env(r.Bin),
		Args: []string{"--all", "--install-missing", "--heapallindexed", "--no-dependent-toast", "--host=" + r.run, "--port=5432", "--username=" + r.Srv.Admin, "--no-password"}})
	if err != nil {
		return false, "", err
	}
	said := string(x.Stdout[:min(len(x.Stdout), 2000)]) + x.Stderr
	if x.Code != 0 && x.Code != 2 { // 2만 "색인이 틀어졌다"이다. 나머지는 확인을 못 한 것이다
		return false, "", errors.New(said)
	}
	return x.Code == 0, said, nil
}
