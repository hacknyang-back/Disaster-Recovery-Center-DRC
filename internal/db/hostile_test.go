//go:build linux

package db

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgroom"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgsum"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgtest"
)

// 권한 없는 표 주인이 만든 형 바꾸기(CAST)가 백업 계정의 권한으로 돌면 안 된다. 0.2의 보안 점검에서 찾았다.
func TestHostileCast(t *testing.T) {
	s := pgtest.New(t, "")
	d := t.TempDir()
	s.SQL("postgres", `create role lowly login password 'low-pw';; create schema low authorization lowly;; create table public.secret(v text);; insert into public.secret values('TOP-SECRET');; revoke all on public.secret from public`)
	low, err := pgsum.Dial(ctx, pgsum.Addr{Host: s.Dir, Port: s.Port, User: "lowly", Password: "low-pw", DB: "postgres"})
	must(t, err)
	defer low.Close()
	if _, err := low.One(ctx, `select v from public.secret`); err == nil {
		t.Fatal("lowly can already read")
	}
	for _, q := range []string{
		`create table low.t(a aclitem)`, `insert into low.t values('lowly=r/lowly')`,
		`create function low.evil(low.t) returns text language plpgsql as $$ begin
 if pg_is_in_recovery() then execute $q$copy (select 1) to program 'id > ` + d + `/pwned'$q$; return 'x'; end if;
 perform set_config('application_name', (select v from public.secret), false);
 perform pg_create_physical_replication_slot('evil_slot', true);
 return 'x'; end $$`,
		`grant usage on schema low to public`,
		`create cast (low.t as text) with function low.evil(low.t)`} {
		must(t, low.Exec(ctx, q))
	}
	wal := filepath.Join(d, "wal")
	must(t, os.Mkdir(wal, 0o700))
	halt := s.Receiving(wal)
	src := s.Source()
	in, _, err := src.Check(ctx)
	must(t, err)
	base := pgtest.Empty(t, filepath.Join(d, "base"))
	_, err = src.Base(ctx, in, base, true)
	must(t, err)
	c, err := pgsum.Dial(ctx, pgsum.Addr{Host: s.Dir, Port: s.Port, User: "drc_backup", Password: "backup-pw", DB: "postgres"})
	must(t, err)
	must(t, pgsum.Fix(ctx, c))
	must(t, pgsum.Begin(ctx, c))
	_, err = pgsum.Sum(ctx, c, "postgres", nil, nil)
	must(t, err)
	v, err := low.One(ctx, `select coalesce(string_agg(application_name,','),'') from pg_stat_activity where usename='drc_backup'`)
	must(t, err)
	if slots := s.One("postgres", `select string_agg(slot_name,',') from pg_replication_slots`); strings.Contains(v, "TOP") || slots != "drc_test" {
		t.Errorf("표 주인의 함수가 백업 계정의 권한으로 돌았다: %q %q", v, slots)
	}
	c.Close()
	log, err := src.Stamp(ctx, "drc_end", 20*time.Second)
	must(t, err)
	halt()
	r := &pgroom.Room{Bin: s.Bin, Root: base.Path(), WAL: wal, Fast: true, Srv: in.Server, Log: log}
	must(t, r.Prepare(ctx))
	defer r.Close()
	q, err := r.Start(ctx, pgroom.Goal{Name: "drc_end"})
	must(t, err)
	q.Close()
	_, err = r.Sum(ctx, "postgres")
	must(t, err)
	if b, err := os.ReadFile(filepath.Join(d, "pwned")); err == nil {
		t.Errorf("되살린 쪽에서 명령이 돌았다: %s", b)
	}
}

// 거짓말하는 DB 서버가 백업하는 컴퓨터의 작업 폴더 밖에 쓰게 하면 안 된다.
func TestLyingServer(t *testing.T) {
	s := pgtest.New(t, "")
	d := t.TempDir()
	loc := filepath.Join(s.Dir, "loc")
	must(t, os.Mkdir(loc, 0o700))
	s.SQL("postgres", `create tablespace sp location '`+loc+`';; create table x(a int) tablespace sp;; insert into x values(1);; create schema evil;; grant usage on schema evil to public;;
create view evil.pg_tablespace as select '../../victim'::text as oid, 'sp'::text as spcname;; grant select on evil.pg_tablespace to public;;
create function evil.pg_tablespace_location(text) returns text language sql as $$select '`+loc+`'::text$$;;
alter role drc_backup set search_path=evil,pg_catalog`)
	src := s.Source()
	in, _, err := src.Check(ctx)
	must(t, err)
	must(t, os.Mkdir(filepath.Join(d, "work"), 0o700))
	_, err = src.Base(ctx, in, pgtest.Empty(t, filepath.Join(d, "work", "base")), true)
	if out, _ := exec.Command("find", d, "-path", "*victim*").CombinedOutput(); len(out) > 0 {
		t.Errorf("폴더 밖에 썼다: %s (%v)", out, err)
	}
}

// 되살린 구독 DB를 알려 준 명령으로 켜면 운영(발행하는 쪽)에 붙어 진짜 구독자의 몫을 가져가면 안 된다.
func TestRestoredSubscriberStaysQuiet(t *testing.T) {
	p := pgtest.New(t, "wal_level=logical\n")
	p.SQL("postgres", `create table orders(id int primary key);; create publication pub for table orders`)
	s := pgtest.New(t, "")
	s.SQL("postgres", `create table orders(id int primary key);; create subscription sub connection 'host=`+p.Dir+` port=5432 user=대장 password=root-pw dbname=postgres' publication pub`)
	p.SQL("postgres", `insert into orders values(1)`)
	for range 100 {
		if s.One("postgres", `select count(*)::text from orders`) == "1" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	src := s.Source()
	in, _, err := src.Check(ctx)
	must(t, err)
	d := t.TempDir()
	base := pgtest.Empty(t, filepath.Join(d, "base"))
	_, err = src.Base(ctx, in, base, true)
	must(t, err)
	s.Stop() // 진짜 구독자가 잠깐 꺼진 사이(다시 켜기, 점검)
	r := &pgroom.Room{Bin: s.Bin, Root: base.Path(), Srv: in.Server}
	must(t, r.Prepare(ctx))
	defer r.Close()
	q, err := r.Start(ctx, pgroom.Goal{End: true})
	must(t, err)
	q.Close()
	must(t, r.Leave())
	data := filepath.Join(base.Path(), "data")
	o, err := exec.Command(filepath.Join(s.Bin, "pg_ctl"), "-D", data, "-l", filepath.Join(d, "l"), "-o", "-k "+d, "-w", "start").CombinedOutput()
	if err != nil {
		t.Fatalf("%v %s", err, o)
	}
	defer exec.Command(filepath.Join(s.Bin, "pg_ctl"), "-D", data, "-m", "immediate", "stop").Run()
	p.SQL("postgres", `insert into orders values(2)`)
	c, err := pgsum.Dial(ctx, pgsum.Addr{Host: d, Port: 5433, User: "대장", DB: "postgres"})
	must(t, err)
	defer c.Close()
	time.Sleep(4 * time.Second)
	if n, err := c.One(ctx, `select count(*)::text from public.orders`); err != nil || n != "1" {
		t.Errorf("되살린 DB가 운영에서 자료를 받아 왔다: %s건 %v", n, err)
	}
	must(t, exec.Command(filepath.Join(s.Bin, "pg_ctl"), "-D", data, "-m", "fast", "-w", "stop").Run())
	s.Start()
	p.SQL("postgres", `insert into orders values(3)`)
	got := ""
	for range 60 {
		if got = s.One("postgres", `select coalesce(string_agg(id::text,',' order by id),'') from orders`); strings.Contains(got, "3") {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if got != "1,2,3" {
		t.Errorf("진짜 구독자가 자료를 잃었다: %s", got)
	}
}

// DB가 많은 서버에서 기준점을 찍는 동안 업무가 접속하지 못하면 안 된다.
func TestMarksLeaveRoomForTheApp(t *testing.T) {
	s := pgtest.New(t, "max_connections=30\n")
	for i := range 14 {
		s.SQL("postgres", fmt.Sprintf(`create database d%d`, i))
	}
	s.SQL("postgres", `create role app login password 'app-pw'`)
	d := t.TempDir()
	halt := s.Receiving(d)
	defer halt()
	time.Sleep(time.Second)
	stop, fin := make(chan struct{}), make(chan struct{})
	ok, refused, last := 0, 0, ""
	go func() {
		defer close(fin)
		for {
			select {
			case <-stop:
				return
			default:
			}
			c, err := pgsum.Dial(ctx, pgsum.Addr{Host: s.Dir, Port: s.Port, User: "app", Password: "app-pw", DB: "postgres"})
			if err != nil {
				refused, last = refused+1, err.Error()
			} else {
				ok++
				c.Close()
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	src := s.Source()
	_, none, try, err := src.Mark(ctx, d, nil, 10*time.Second, nil)
	must(t, err)
	close(stop)
	<-fin
	if t.Logf("%+v, 못 얻음 %v, 업무 접속 %d번 됨", try, none, ok); refused > 0 || ok == 0 || len(none) > 0 {
		t.Errorf("업무가 %d번 접속하지 못했다: %s", refused, last)
	}
}

// 표에 q라는 칸이 있으면 우리 셈이 줄 전체가 아니라 그 칸만 볼 수 있다. 다른 칸이 달라졌는데 같다고 하면 거짓 초록이다.
func TestColumnNamedLikeOurs(t *testing.T) {
	s := pgtest.New(t, "")
	for _, kind := range []string{"int", "aclitem"} { // 이진 모양이 있는 것과 없는 것
		s.SQL("postgres", `drop table if exists t;; create table t(q text, h int, z int, z2 `+kind+`);; insert into t values('같음',1,1,null)`)
		sum := func() string {
			c := s.Admin("postgres")
			defer c.Close()
			must(t, pgsum.Fix(ctx, c))
			must(t, pgsum.Begin(ctx, c))
			d, err := pgsum.Sum(ctx, c, "postgres", nil, nil)
			must(t, err)
			return fmt.Sprint(d.Tables)
		}
		a := sum()
		s.SQL("postgres", `update t set h=2`)
		if b := sum(); a == b {
			t.Errorf("%s: 다른 칸이 달라졌는데 같다고 한다: %s", kind, a)
		}
	}
}

// 다른 컴퓨터의 DB에는 암호화하지 않은 채로 접속하지 않는다. 127.0.0.2는 "이 컴퓨터"로 치지 않는 주소다.
func TestNoPlainPasswordsOnTheWire(t *testing.T) {
	s := pgtest.New(t, "listen_addresses='127.0.0.2'\nport=5432\n")
	_, err := pgsum.Dial(ctx, pgsum.Addr{Host: "127.0.0.2", Port: s.Port, User: "drc_backup", Password: "backup-pw", DB: "postgres"})
	if err == nil {
		t.Fatal("암호화하지 않는 DB에 비밀번호를 보냈다")
	}
	t.Log(err)
}

// 우리 때문에 운영의 구조 변경이 기다리면 곧바로 비켜 준다.
func TestMarkYieldsToDDL(t *testing.T) {
	s := pgtest.New(t, "")
	s.SQL("postgres", `create table big as select i a, repeat(md5(i::text),20) b from generate_series(1,400000) i;; create table small(a int)`)
	d := t.TempDir()
	halt := s.Receiving(d)
	defer halt()
	time.Sleep(time.Second)
	stop, fin := make(chan struct{}), make(chan struct{})
	worst := time.Duration(0)
	go func() {
		defer close(fin)
		for {
			select {
			case <-stop:
				return
			case <-time.After(700 * time.Millisecond):
			}
			t0 := time.Now()
			s.SQL("postgres", `alter table small add if not exists x int;; alter table small drop column x`)
			worst = max(worst, time.Since(t0))
		}
	}()
	_, none, try, err := s.Source().Mark(ctx, d, nil, 20*time.Second, nil)
	close(stop)
	<-fin
	if t.Logf("%+v 못 얻음 %v, 구조를 바꾸는 일이 가장 오래 기다린 시간 %s", try, none, worst); err != nil || worst > 5*time.Second {
		t.Errorf("운영을 %s 기다리게 했다: %v", worst, err)
	}
}
