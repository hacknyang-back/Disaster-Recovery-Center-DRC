//go:build linux

package app

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgsrc"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgtest"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/guard"
)

// 일꾼은 멀쩡하고, 노아의 폴더와 DB가 한 디스크에 있다. 우리가 받아 둔 변경 기록이 디스크를 채워 운영 DB를 멈추면 안 된다.
// 슬롯은 조금만 붙들고 있으므로 지킴이는 이것을 모른다. 0.2의 보안 점검에서 찾았다.
func TestOurLogDoesNotFillTheDatabaseDisk(t *testing.T) {
	small := os.Getenv(smallDisk)
	if small == "" {
		pgtest.Bin(t)
		d := t.TempDir()
		x := exec.Command("unshare", "--user", "--map-current-user", "--keep-caps", "--mount", "sh", "-c", `mount -t tmpfs -o size=1800m tmpfs "$1" && shift && exec "$@"`, "sh", d,
			os.Args[0], "-test.run=^TestOurLogDoesNotFillTheDatabaseDisk$", "-test.v", "-test.timeout=10m")
		x.Env = append(os.Environ(), smallDisk+"="+d, "TMPDIR="+d)
		out, err := x.CombinedOutput()
		if strings.Contains(string(out), "unshare:") || strings.Contains(string(out), "mount:") {
			t.Skipf("NOT RUN: 작은 디스크를 만들 수 없다\n%s", out)
		}
		t.Logf("%s", out)
		if err != nil || !strings.Contains(string(out), "--- PASS") {
			t.Fatal("칸 안의 시험이 실패했다", err)
		}
		return
	}
	free := func() int {
		var s syscall.Statfs_t
		must(t, syscall.Statfs(small, &s))
		return int(s.Bavail * 100 / s.Blocks)
	}
	w := newDBOn(t, pgtest.New(t, "max_wal_size='64MB'\nmin_wal_size='32MB'\n"))
	w.backup()
	it, err := w.a.item(w.item)
	must(t, err)
	w.pg.SQL("shop", `create table "일" (a int, b text)`)
	low, cut, braked := 100, false, 0
	for range 90 {
		w.pg.SQL("shop", `insert into "일" select i, repeat(md5(i::text),30) from generate_series(1,20000) i;;truncate "일";;checkpoint`) // DB가 죽으면 여기서 끝난다
		if c, err := guard.Look(ctx, w.dir, w.a.plat, func(s string) { t.Log(s) }); err != nil {
			t.Fatal(err)
		} else if len(c) > 0 {
			cut = true
		}
		if low = min(low, free()); w.a.brake(ctx, it) {
			braked++
		}
	}
	if r, err := w.a.SaveLog(ctx, it); err == nil || !slices.ContainsFunc(r.Problems, func(p core.Problem) bool { return p.Code == core.ProbLogBroken }) { // 5분마다 도는 담기가 받아 둔 것을 저장소로 옮기고 치운다
		t.Fatalf("끊겼는데 말하지 않는다: %+v", r)
	}
	if t.Logf("가장 적을 때 빈자리 %d%%, 지금 %d%%, 우리가 멈춘 횟수 %d, 지킴이가 자른 적 %v", low, free(), braked, cut); braked != 1 || low < 5 || free() < 40 {
		t.Fatal("디스크를 지키지 못했다")
	}
	if n := w.pg.One("postgres", `select count(*)::text from pg_replication_slots`); n != "0" {
		t.Fatalf("슬롯이 %s개 남았다. 이제는 DB에 쌓인다", n)
	}
	if l, _ := pgsrc.Segments(w.a.wal(w.item)); len(l) > 0 {
		t.Fatal("받아 둔 조각이 남았다")
	}
	if r, err := w.a.SaveLog(ctx, it); err == nil || !slices.ContainsFunc(r.Problems, func(p core.Problem) bool { return p.Code == core.ProbLogBroken }) {
		t.Fatalf("끊겼는데 말하지 않는다: %+v", r)
	}
	if c := w.cell(); c.State != core.Fail {
		t.Fatalf("시점 복구가 끊겼는데 빨강이 아니다: %+v", c)
	}
	w.backup() // 자리가 나면 처음부터 다시 이어진다
	w.log()
}

// 프로그램을 지울 때 운영 DB에 우리 자리를 남기지 않는다. 못 지우면 사람이 칠 명령을 말한다.
func TestReleaseBeforeUninstall(t *testing.T) {
	w := newDB(t)
	w.backup()
	w.stop()
	w.pg.SQL("postgres", `select pg_create_physical_replication_slot('nam_ui_slot')`)
	if n := guard.Release(ctx, w.dir, w.a.plat, func(s string) { t.Error(s) }); n != 0 {
		t.Fatalf("%d개를 못 지웠다", n)
	}
	if got := w.pg.One("postgres", `select string_agg(slot_name,',') from pg_replication_slots`); got != "nam_ui_slot" {
		t.Fatalf("남은 슬롯: %q", got)
	}
	w.pg.Stop()
	said := ""
	if n := guard.Release(ctx, w.dir, w.a.plat, func(s string) { said += s }); n != 1 || !strings.Contains(said, "pg_drop_replication_slot('drc_") {
		t.Fatalf("DB가 꺼져 못 지웠는데 말하지 않는다: %d %q", n, said)
	}
}
