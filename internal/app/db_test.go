//go:build linux

package app

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgsum"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgtest"
)

const orders = `create table "주문"(id bigserial primary key, "손님" int, "금액" numeric, "때" timestamptz default clock_timestamp());;
create table "로그"(t timestamptz default clock_timestamp(), m text);;
insert into "주문"("손님","금액") select i%100+1, i*10 from generate_series(1,20000) i;;
insert into "로그"(m) select '접속 '||i from generate_series(1,100) i`

type dbWorld struct {
	*world
	pg *pgtest.Server
}

func newDB(t *testing.T) *dbWorld { return newDBOn(t, pgtest.New(t, "")) }

func newDBOn(t *testing.T, pg *pgtest.Server) *dbWorld {
	t.Helper()
	pg.SQL("postgres", `create database shop template template0`)
	pg.SQL("shop", orders)
	if bin == "" {
		t.Skip("NOT RUN: DRC_TEST_KOPIA에 엔진의 경로를 적어야 한다")
	}
	d := t.TempDir()
	w := &world{t: t, dir: filepath.Join(d, "state"), src: "", dst: filepath.Join(d, "외장 디스크", "노아"), now: time.Now()}
	must(t, os.MkdirAll(filepath.Dir(w.dst), 0o755))
	w.open()
	_, err := w.a.AddOffice(ctx, w.dst)
	must(t, err)
	id, c, err := w.a.AddDB(ctx, "postgres", core.DBConn{Host: pg.Dir, Port: pg.Port, User: "drc_backup", BinDir: pg.Bin}, "backup-pw", "주문 DB")
	if err != nil {
		t.Fatalf("%v %+v", err, c)
	}
	w.item = id
	w.away()
	return &dbWorld{w, pg}
}

func (w *dbWorld) log() core.Run {
	w.t.Helper()
	it, err := w.a.item(w.item)
	must(w.t, err)
	r, err := w.a.SaveLog(ctx, it)
	if err != nil {
		w.t.Fatalf("변경 기록 담기: %v %+v", err, r)
	}
	return r
}

func (w *dbWorld) query(data, sql string) string {
	w.t.Helper()
	bin := w.pg.Bin
	must(w.t, exec.Command(filepath.Join(bin, "pg_ctl"), "-D", data, "-l", filepath.Join(filepath.Dir(data), "db.log"), "-w", "start").Run())
	defer func() { _ = exec.Command(filepath.Join(bin, "pg_ctl"), "-D", data, "-m", "fast", "-w", "stop").Run() }()
	c, err := pgsum.Dial(ctx, pgsum.Addr{Host: "/tmp", Port: 5433, User: "대장", DB: "shop"})
	must(w.t, err)
	defer c.Close()
	must(w.t, c.Exec(ctx, `set search_path=public`))
	v, err := c.One(ctx, sql)
	must(w.t, err)
	return v
}

// 0.2의 완료 기준: 표를 지우기 직전으로 되돌려 모두 같다.
func TestDropTableAndGoBack(t *testing.T) {
	w := newDB(t)
	if r := w.backup(); r.Result != core.ResOK || r.Marks == nil || r.Marks.Got == 0 {
		t.Fatalf("%+v", r)
	}
	if d := w.drill(); d.Result != core.ResOK || d.DB == nil || d.DB.Mark != "exact" || !d.DB.Reached || d.DB.ContentEqual != d.DB.Tables {
		t.Fatalf("%+v %+v", d, d.DB)
	}
	if c := w.a.Verdict().Cells[0]; c.State != core.Proven {
		t.Fatalf("%+v", c)
	}
	w.pg.SQL("shop", `insert into "주문"("손님","금액") select 7, i from generate_series(1,333) i`)
	want := w.pg.One("shop", `select count(*)||' '||sum("금액") from "주문"`)
	time.Sleep(50 * time.Millisecond)
	before := time.Now()
	time.Sleep(50 * time.Millisecond)
	w.pg.SQL("shop", `drop table "주문"`)
	w.log()

	j := w.wait(w.a.RestoreAt(w.item, "", "", "", t.TempDir(), before))
	r, _ := j.Result.(Restored)
	if j.Error != "" || !r.OK {
		t.Fatalf("%s %s %+v", j.Error, j.Detail, r)
	}
	if got := w.query(filepath.Join(r.Path, "data"), `select count(*)||' '||sum("금액") from "주문"`); got != want {
		t.Fatalf("지우기 직전과 다르다: %s, 원본 %s", got, want)
	}
	if b, _ := os.ReadFile(filepath.Join(r.Path, "data", "postgresql.conf")); !strings.Contains(string(b), "listen_addresses = ''") {
		t.Error("되살린 DB가 밖에 열릴 수 있다")
	}
	if !strings.Contains(r.Start, "pg_ctl") {
		t.Error(r.Start)
	}
	// 끝까지 되살리면 표가 없는 것이 맞다
	j = w.wait(w.a.RestoreAt(w.item, "", "", "", t.TempDir(), time.Time{}))
	if r, _ = j.Result.(Restored); j.Error != "" || w.query(filepath.Join(r.Path, "data"), `select count(*)::text from pg_class where relname='주문'`) != "0" {
		t.Fatalf("%s %s", j.Error, j.Detail)
	}
	// 전체를 뜨기 전의 시각으로는 되돌릴 수 없다고 말한다
	if j = w.wait(w.a.RestoreAt(w.item, "", "", "", t.TempDir(), before.Add(-24*time.Hour))); j.Error == "" {
		t.Error("없는 시각으로 되살렸다고 한다")
	}
}

// 슬롯을 잃으면 빨강이 되고, 전체를 다시 뜨면 낫는다.
func TestLostSlot(t *testing.T) {
	w := newDB(t)
	w.backup()
	w.log()
	it, _ := w.a.item(w.item)
	src, err := w.a.source(it)
	must(t, err)
	_, err = src.Leave(ctx)
	must(t, err)
	for end := time.Now().Add(40 * time.Second); !w.a.broken1(it.ID) && time.Now().Before(end); {
		time.Sleep(200 * time.Millisecond)
	}
	if r, err := w.a.SaveLog(ctx, it); err == nil || r.Problems[0].Code != core.ProbLogBroken {
		t.Fatalf("끊긴 것을 모른다: %+v %v", r, err)
	}
	if c := w.a.Verdict().Cells[0]; c.State != core.Fail {
		t.Fatalf("빨강이어야 한다: %+v", c)
	}
	if !w.a.cut(w.a.Evidence(), it.ID, 0) {
		t.Error("일정이 전체를 다시 뜨지 않는다")
	}
	if r := w.backup(); r.Result != core.ResOK {
		t.Fatalf("%+v", r)
	}
	w.log()
	if d := w.drill(); d.Result != core.ResOK {
		t.Fatalf("%+v", d)
	}
	if c := w.a.Verdict().Cells[0]; c.State != core.Proven {
		t.Fatalf("다시 떴는데 낫지 않았다: %+v", c)
	}
	must(t, w.a.RemoveItem(it.ID))
	if n := w.pg.One("postgres", `select count(*)::text from pg_replication_slots`); n != "0" {
		t.Errorf("그만 지키는데 슬롯이 %s개 남았다", n)
	}
}

// 비밀번호가 상태 폴더의 비밀 자리 말고 다른 곳에 남지 않는다.
func TestDBPasswordStaysPut(t *testing.T) {
	w := newDB(t)
	w.backup()
	w.log()
	n := 0
	_ = filepath.WalkDir(w.dir, func(p string, e os.DirEntry, err error) error {
		if err == nil && e.Type().IsRegular() {
			if b, _ := os.ReadFile(p); strings.Contains(string(b), "backup-pw") {
				if n++; filepath.Base(filepath.Dir(p)) != "secrets" {
					t.Errorf("비밀번호가 %s에 있다", p)
				}
			}
		}
		return nil
	})
	if n != 1 {
		t.Errorf("%d곳", n)
	}
	// 받는 프로그램이 도는 동안, 우리가 켠 것들의 명령줄을 본다(환경 변수는 같은 계정만 읽을 수 있다)
	kids, saw := map[string]bool{fmt.Sprint(os.Getpid()): true}, false
	b, _ := exec.Command("ps", "-eo", "pid=,ppid=,args=", "--sort=start_time").Output()
	for range 5 {
		for _, l := range strings.Split(string(b), "\n") {
			f := strings.Fields(l)
			if len(f) < 3 || !kids[f[1]] {
				continue
			}
			kids[f[0]] = true
			saw = saw || strings.Contains(l, "pg_receivewal")
			if strings.Contains(l, "backup-pw") {
				t.Errorf("명령줄에 비밀번호가 보인다: %s", f[2])
			}
		}
	}
	if !saw {
		t.Error("변경 기록을 받는 프로그램이 돌고 있지 않다. 볼 것을 못 봤다")
	}
	if s := fmt.Sprintf("%+v", w.a.State()); strings.Contains(s, "backup-pw") {
		t.Error("화면에 나가는 자료에 비밀번호가 있다")
	}
}
