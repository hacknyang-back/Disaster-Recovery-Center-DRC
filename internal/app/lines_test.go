//go:build linux

package app

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgtest"
)

// 0.2를 내기 전에 새 에이전트가 찾은 허점들이다. 모두 고치기 전에는 실패했다.

func pause() time.Time {
	time.Sleep(60 * time.Millisecond)
	n := time.Now()
	time.Sleep(60 * time.Millisecond)
	return n
}

func (w *dbWorld) swapIn(data string, origin bool) {
	t, pg := w.t, w.pg
	pg.Stop()
	must(t, os.Rename(pg.Data(), pg.Data()+fmt.Sprintf(".old%d", time.Now().UnixNano())))
	pgtest.Copy(t, data, pg.Data())
	if origin {
		for _, n := range []string{"postgresql.conf", "postgresql.auto.conf", "pg_hba.conf", "pg_ident.conf"} {
			if b, err := os.ReadFile(filepath.Join(pg.Data(), n+".origin")); err == nil {
				must(t, os.WriteFile(filepath.Join(pg.Data(), n), b, 0o600))
			}
		}
	}
	_ = os.Remove(filepath.Join(pg.Data(), "postmaster.pid"))
	pg.Start()
}

func (w *dbWorld) to(snap string, at time.Time) (Restored, string) {
	w.t.Helper()
	j := w.wait(w.a.RestoreAt(w.item, "", snap, "", w.t.TempDir(), at))
	r, _ := j.Result.(Restored)
	return r, j.Error + "\n" + j.Detail
}

// 되살린 DB로 운영을 다시 연 다음에도, 사고 직전까지의 옛 사본은 그대로 되살아나야 한다. DB의 고유 번호는 같고 자리는 뒤로 돌아간다.
func TestOldLineSurvivesGoingBack(t *testing.T) {
	w := newDB(t)
	w.backup()
	w.pg.SQL("shop", `insert into "주문"("손님","금액") select 1, i from generate_series(1,10) i`)
	p := pause()
	for range 6 {
		w.pg.SQL("shop", `insert into "로그"(m) values('w');;select pg_switch_wal()`)
	}
	w.log()
	w.backup()
	c := w.backup()
	w.pg.SQL("shop", `insert into "주문"("손님","금액") select 777, i from generate_series(1,333) i`)
	want := w.pg.One("shop", sumOf)
	q := pause()
	w.pg.SQL("shop", `insert into "로그"(m) values('q 뒤')`)
	w.log()
	back, said := w.to("", p)
	if !back.OK {
		t.Fatalf("p로 되돌리지 못했다: %s", said)
	}
	w.swapIn(filepath.Join(back.Path, "data"), true)
	w.backup()
	w.backup()
	r, said := w.to(c.Snapshot, q)
	if !r.OK {
		t.Fatalf("운영을 다시 연 뒤 옛 사본이 되살아나지 않는다: %s", said)
	}
	if got := w.query(filepath.Join(r.Path, "data"), sumOf); got != want {
		t.Fatalf("되살린 것 %s, 사고 직전 %s", got, want)
	}
}

// 같은 주소에 다른 빈 DB가 와 있으면 되살려 봐서 같아도 초록이 아니다. 빈 것끼리는 언제나 같다.
func TestEmptyServerIsNotGreen(t *testing.T) {
	w := newDB(t)
	w.backup()
	w.drill()
	if c := w.cell(); c.State != core.Proven {
		t.Fatalf("%+v", c)
	}
	e := pgtest.New(t, "")
	e.SQL("postgres", `create database shop template template0`)
	e.SQL("shop", orders)
	e.SQL("shop", `truncate "주문";; truncate "로그"`)
	e.Stop()
	b, err := os.ReadFile(filepath.Join(e.Data(), "postgresql.auto.conf"))
	must(t, err)
	must(t, os.WriteFile(filepath.Join(e.Data(), "postgresql.auto.conf"), []byte(strings.ReplaceAll(string(b), e.Dir, w.pg.Dir)), 0o600))
	w.swapIn(e.Data(), false)
	r := w.backup()
	w.drill()
	if c := w.cell(); !r.SuddenChange || c.State == core.Proven || !slices.ContainsFunc(r.Problems, func(p core.Problem) bool { return p.Code == "other_server" }) {
		t.Fatalf("빈 서버로 바뀌었는데 %s: %+v", c.State, r)
	}
	x, _, err := w.a.open(ctx, "")
	must(t, err)
	defer x.Close()
	all, err := x.List(ctx)
	must(t, err)
	if k, _ := w.a.keep(r, all); len(k.Always) < 2 {
		t.Fatal("옛 사본을 정리하려 한다")
	}
}

// 서버는 같은데 표를 통째로 비운 날도 사람에게 묻는다. 조금 지운 날은 묻지 않는다.
func TestEmptiedTableAsks(t *testing.T) {
	w := newDB(t)
	w.backup()
	w.pg.SQL("shop", `delete from "주문" where id%10=0`)
	if r := w.backup(); r.SuddenChange {
		t.Fatal("조금 지웠는데 부른다")
	}
	w.pg.SQL("shop", `truncate "주문"`)
	if r := w.backup(); !r.SuddenChange {
		t.Fatal("표가 비었는데 말하지 않는다")
	}
	w.drill()
	if c := w.cell(); c.State == core.Proven {
		t.Fatal("초록이다")
	}
}

// VM을 옛 모습으로 되돌리면 같은 DB, 같은 슬롯인데 자리만 뒤로 간다. 앞뒤가 다른 기록을 이어 붙이고 됐다고 하면 안 된다.
func TestRolledBackServer(t *testing.T) {
	for _, overtake := range []bool{false, true} {
		t.Run(fmt.Sprint("앞질러 감=", overtake), func(t *testing.T) {
			w := newDB(t)
			w.backup()
			w.log()
			w.pg.Stop()
			snap := filepath.Join(t.TempDir(), "vm")
			pgtest.Copy(t, w.pg.Data(), snap)
			_ = os.Remove(filepath.Join(snap, "postmaster.pid"))
			w.pg.Start()
			for range 3 {
				w.pg.SQL("shop", `insert into "로그"(m) values('w');;select pg_switch_wal()`)
			}
			w.log()
			if overtake {
				w.a.hush(w.item) // 일꾼이 꺼져 있던 사이의 일이다
			}
			w.swapIn(snap, false)
			if overtake {
				for range 8 {
					w.pg.SQL("shop", `insert into "로그"(m) values('새 삶');;select pg_switch_wal()`)
				}
			}
			it, err := w.a.item(w.item)
			must(t, err)
			if r, err := w.a.SaveLog(ctx, it); err == nil || !slices.ContainsFunc(r.Problems, func(p core.Problem) bool { return p.Code == core.ProbLogBroken }) {
				t.Fatalf("이어 붙였다: %+v %v", r, err)
			}
			if c := w.cell(); c.State != core.Fail {
				t.Fatalf("빨강이 아니다: %+v", c)
			}
			w.backup() // 새 줄을 시작한다
			w.log()
			if r, said := w.to("", time.Time{}); !r.OK {
				t.Fatalf("새 줄이 되살아나지 않는다: %s", said)
			}
		})
	}
}

// 아무도 쓰지 않는 한가한 DB도, 화면이 미리 넣어 주는 시각(마지막 사본, 초까지)으로 되돌아간다.
func TestIdleDatabaseGoesBack(t *testing.T) {
	w := newDB(t)
	w.backup()
	for range 2 {
		time.Sleep(1200 * time.Millisecond)
		w.log()
		at := w.cell().Newest.AsOf.Truncate(time.Second)
		if r, said := w.to("", at); !r.OK || !r.AsOf.Equal(at) {
			t.Fatalf("%s: %+v %s", at, r, said)
		}
	}
}

// 접속을 막아 둔 DB와 아직 채우지 않은 뷰. 하나는 견줄 수 없다고 말하고, 하나는 백업을 멈추지 않는다.
func TestOddDatabasesAreSaid(t *testing.T) {
	w := newDB(t)
	w.pg.SQL("shop", `create materialized view mv as select 1 a with no data`)
	if r := w.backup(); r.Result != core.ResOK {
		t.Fatalf("채우지 않은 뷰 하나 때문에: %+v", r)
	}
	w.drill()
	if c := w.cell(); c.State != core.Proven {
		t.Fatalf("%+v", c)
	}
	w.pg.SQL("postgres", `create database arch template template0`)
	w.pg.SQL("arch", `create table old(a int);; insert into old select generate_series(1,100)`)
	w.pg.SQL("postgres", `alter database arch allow_connections false`)
	r := w.backup()
	d := w.drill()
	if c := w.cell(); r.Result != core.ResPartial || c.State == core.Proven || !strings.Contains(strings.Join(d.DB.Names, " "), "arch") {
		t.Fatalf("견주지 못한 DB를 말하지 않는다: %s %+v", c.State, d.DB)
	}
	// 지우다가 끊긴 DB. 서버도 쓰지 못한다
	w.pg.SQL("postgres", `create database gone template template0`)
	w.pg.SQL("postgres", `update pg_database set datconnlimit=-2 where datname='gone'`)
	r = w.backup()
	d = w.drill()
	if r.Result != core.ResPartial || d.Result != core.ResPartial || !strings.Contains(strings.Join(d.DB.Names, " "), "gone") {
		t.Fatalf("지우다 만 DB 하나로 시험이 실패한다: %s %s %+v", r.Result, d.Result, d.Problems)
	}
	w.pg.SQL("postgres", `revoke connect on database shop from public`)
	it, err := w.a.item(w.item)
	must(t, err)
	if c, err := w.a.CheckDB(ctx, "postgres", *it.DB, "backup-pw"); err != nil || c.OK {
		t.Fatalf("접속할 수 없는 DB가 있는데 백업할 수 있다고 한다: %+v %v", c, err)
	}
}

// 비밀번호를 바꿔도 사본과 기록은 이어진다.
func TestChangeDBPassword(t *testing.T) {
	w := newDB(t)
	w.backup()
	w.pg.SQL("postgres", `alter role drc_backup password 'new-pw'`)
	if _, err := w.a.ChangeDB(ctx, w.item, "", "틀린것", "", ""); err == nil {
		t.Skip("이 시험용 DB는 비밀번호를 묻지 않는다")
	}
	if _, err := w.a.ChangeDB(ctx, w.item, "", "new-pw", w.pg.Bin, ""); err != nil {
		t.Fatal(err)
	}
	w.log()
}
