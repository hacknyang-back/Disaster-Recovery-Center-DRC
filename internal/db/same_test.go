//go:build linux

package db

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgroom"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgsrc"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgsum"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgtest"
)

// 건수와 합계가 같아도 내용이 다르면 다른 것이다. 똑같은 줄은 순서와 상관없이 같은 횟수만큼 있어야 같다.
func TestSameMeansSameRows(t *testing.T) {
	s := pgtest.New(t, "")
	s.SQL("postgres", `create database a template template0;; create database b template template0`)
	for _, c := range []struct {
		name, col, a, b string
		same            bool
	}{
		{"값만 서로 바뀜(건수와 합계는 같음)", "id int, v numeric", "(1,100),(2,200),(3,300)", "(1,200),(2,100),(3,300)", false},
		{"넣은 차례만 다름", "id int, v numeric", "(1,100),(2,200)", "(2,200),(1,100)", true},
		{"A,A,B와 B,A,A", "v text", "('A'),('A'),('B')", "('B'),('A'),('A')", true},
		{"A,A,B와 A,B", "v text", "('A'),('A'),('B')", "('A'),('B')", false},
		{"A,A,B와 A,B,B", "v text", "('A'),('A'),('B')", "('A'),('B'),('B')", false},
		{"A,A,B와 C,C,B(짝수 번 나온 줄이 통째로 바뀜)", "v text", "('A'),('A'),('B')", "('C'),('C'),('B')", false},
		{"빈 글자와 없음", "v text", "('')", "(null)", false},
		{"칸의 경계만 옮겨짐", "v text, w text", "('ab','c')", "('a','bc')", false},
	} {
		for db, rows := range map[string]string{"a": c.a, "b": c.b} {
			s.SQL(db, `drop table if exists "표";; create table "표"(`+c.col+`);; insert into "표" values `+rows)
		}
		sum := func(db string) core.DBSum {
			k := s.Admin(db)
			defer k.Close()
			must(t, errors.Join(pgsum.Fix(ctx, k), pgsum.Begin(ctx, k)))
			v, err := pgsum.Sum(ctx, k, db, nil, nil)
			must(t, err)
			return v
		}
		var got core.DBCompare
		pgsum.Diff(sum("a"), sum("b"), &got)
		if (got.ContentEqual == 1 && got.Mismatch == 0) != c.same {
			t.Errorf("%s: %+v", c.name, got)
		}
	}
}

// room 은 기준점 하나와 그 뒤의 일까지 받은 다음, 되살릴 준비를 한다.
func room(t *testing.T) (r *pgroom.Room, m core.Mark, s *pgtest.Server, wal string) {
	t.Helper()
	s = pgtest.New(t, "")
	s.SQL("postgres", `create database "가게" template template0`)
	s.SQL("가게", shop)
	d := t.TempDir()
	wal = filepath.Join(d, "wal")
	must(t, os.Mkdir(wal, 0o700))
	halt := s.Receiving(wal)
	src := s.Source()
	in, _, err := src.Check(ctx)
	must(t, err)
	base := pgtest.Empty(t, filepath.Join(d, "base"))
	_, err = src.Base(ctx, in, base, true)
	must(t, err)
	ms, none, _, err := src.Mark(ctx, wal, nil, 30*time.Second, nil)
	must(t, err)
	if len(none) > 0 || len(ms) == 0 {
		t.Fatalf("기준점을 얻지 못했다: %v", none)
	}
	for range 4 { // 조각 여러 개
		s.SQL("가게", `insert into "주문"("손님","금액","메모") select i%1000+1, i, md5(i::text) from generate_series(1,2000) i;;select pg_switch_wal()`)
	}
	log, err := src.Stamp(ctx, "drc_end", 20*time.Second)
	must(t, err)
	halt()
	r = &pgroom.Room{Bin: s.Bin, Root: base.Path(), WAL: wal, Fast: true, Srv: in.Server, Log: log}
	t.Cleanup(r.Close)
	return r, ms[0], s, wal
}

// 되살린 DB에서 한 줄만 바꿔도 잡아낸다.
func TestOneRowChanged(t *testing.T) {
	r, m, _, _ := room(t)
	must(t, r.Prepare(ctx))
	c, err := r.Start(ctx, pgroom.Goal{Name: m.Name, Open: true})
	must(t, err)
	c.Close()
	diff := func() (d core.DBCompare) {
		for _, w := range m.DBs {
			g, err := r.Sum(ctx, w.Name)
			must(t, err)
			pgsum.Diff(w, g, &d)
		}
		return
	}
	if d := diff(); d.Mismatch != 0 || d.ContentEqual != d.Tables || d.Tables == 0 {
		t.Fatalf("손대지 않았는데 다르다: %+v", d)
	}
	x, err := r.Dial(ctx, "가게")
	must(t, err)
	defer x.Close()
	// 두 손님의 잔액을 서로 바꾼다. 건수도 합계도 그대로다
	must(t, x.Exec(ctx, `update public."손님" set "잔액"="잔액"+case id when 5 then 1 else -1 end where id in (5,6)`))
	if d := diff(); d.Mismatch != 1 || len(d.Names) != 1 {
		t.Fatalf("한 표의 두 줄만 바꿨는데 잡지 못했다: %+v", d)
	}
}

// 변경 기록 한 조각이 빠졌거나, 없는 이름표나 시각을 부탁했으면 "닿지 못함"이다. 앞에서 멈춘 것을 됐다고 하지 않는다.
func TestNotReached(t *testing.T) {
	r, m, _, wal := room(t)
	l, err := pgsrc.Segments(wal)
	must(t, err)
	if len(l) < 4 {
		t.Fatalf("조각이 모자라다: %v", l)
	}
	for _, g := range []pgroom.Goal{{Name: "drc_nothing"}, {Time: time.Now().Add(time.Hour)}} {
		r2 := copyRoom(t, r, wal)
		if c, err := r2.Start(ctx, g); err == nil || !errors.Is(err, pgroom.ErrNotReached) {
			if c != nil {
				c.Close()
			}
			t.Errorf("%+v: 닿을 수 없는데 %v", g, err)
		}
		r2.Close()
	}
	gap := filepath.Join(t.TempDir(), "wal")
	must(t, os.CopyFS(gap, os.DirFS(wal)))
	must(t, os.Remove(filepath.Join(gap, l[len(l)-2])))
	r3 := copyRoom(t, r, gap)
	c, err := r3.Start(ctx, pgroom.Goal{Name: m.Name}) // 빠진 조각 앞의 기준점까지는 갈 수 있다
	must(t, err)
	c.Close()
	if c, err := r3.Start(ctx, pgroom.Goal{Name: "drc_end"}); err == nil || !errors.Is(err, pgroom.ErrNotReached) {
		if c != nil {
			c.Close()
		}
		t.Errorf("조각이 빠졌는데 %v", err)
	}
}

func copyRoom(t *testing.T, r *pgroom.Room, wal string) *pgroom.Room {
	t.Helper()
	to := filepath.Join(t.TempDir(), "base")
	pgtest.Copy(t, r.Root, to)
	n := &pgroom.Room{Bin: r.Bin, Root: to, WAL: wal, Fast: true, Srv: r.Srv, Log: r.Log}
	must(t, n.Prepare(ctx))
	t.Cleanup(n.Close)
	return n
}
