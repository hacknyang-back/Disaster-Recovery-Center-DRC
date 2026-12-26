//go:build linux

package app

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgtest"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/guard"
)

const smallDisk = "DRC_TEST_SMALL_DISK"

// 일꾼이 죽은 채로 슬롯 때문에 DB 디스크가 찬다. 지킴이가 우리 슬롯만 지우고, 다시 켜진 일꾼은 끊긴 것을 빨갛게 알린 뒤 전체를 다시 뜬다.
// 작은 디스크가 있어야 하므로, 이 시험만 새 이름 칸에서 다시 켜고 그 안에 700MB짜리 디스크를 만든다.
func TestGuardSavesTheDatabase(t *testing.T) {
	small := os.Getenv(smallDisk)
	if small == "" {
		pgtest.Bin(t)
		d := t.TempDir()
		x := exec.Command("unshare", "--user", "--map-current-user", "--keep-caps", "--mount", "sh", "-c", `mount -t tmpfs -o size=700m tmpfs "$1" && shift && exec "$@"`, "sh", d,
			os.Args[0], "-test.run=^TestGuardSavesTheDatabase$", "-test.v", "-test.timeout=10m")
		x.Env = append(os.Environ(), smallDisk+"="+d)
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
	was, had := os.LookupEnv("TMPDIR")
	must(t, os.Setenv("TMPDIR", small))
	pg := pgtest.New(t, "max_slot_wal_keep_size=-1\nmax_wal_size='64MB'\nmin_wal_size='32MB'\nfull_page_writes=on\n")
	if must(t, os.Unsetenv("TMPDIR")); had {
		must(t, os.Setenv("TMPDIR", was))
	}
	w := newDBOn(t, pg)
	if it, _ := w.a.item(w.item); !strings.HasPrefix(it.DB.DataDir, small) {
		t.Fatalf("DB가 작은 디스크에 없다: %s", it.DB.DataDir)
	}
	w.backup()
	w.pg.SQL("postgres", `select pg_create_physical_replication_slot('nam_ui_slot')`)
	look := func() []string {
		t.Helper()
		cut, err := guard.Look(ctx, w.dir, w.a.plat, func(s string) { t.Log(s) })
		must(t, err)
		return cut
	}
	w.stop() // 일꾼이 죽었다. 슬롯은 남아 있다
	if cut := look(); len(cut) != 0 {
		t.Fatalf("빈자리가 %d%%인데 슬롯을 지웠다", free())
	}
	w.pg.SQL("shop", `create table "일" (a int, b text)`)
	work := func() { // 같은 자리를 쓰고 지운다. 표는 커지지 않고 변경 기록만 쌓인다
		w.pg.SQL("shop", `insert into "일" select i, repeat(md5(i::text),30) from generate_series(1,20000) i;;truncate "일";;checkpoint`)
	}
	before := free()
	for n := 0; free() >= 15; n++ {
		if work(); n > 60 {
			t.Fatalf("변경 기록이 쌓이지 않는다. 빈자리 %d%%", free())
		}
	}
	t.Logf("일꾼 없이 일하는 동안 빈자리가 %d%%에서 %d%%로 줄었다", before, free())
	if cut := look(); !slices.Equal(cut, []string{w.item}) {
		t.Fatalf("위험한데 슬롯을 지우지 않았다: %v", cut)
	}
	w.pg.SQL("postgres", `checkpoint`)
	if f := free(); f < 40 {
		t.Fatalf("슬롯을 지웠는데 자리가 나지 않는다: %d%%", f)
	}
	t.Logf("슬롯을 지운 뒤 빈자리 %d%%", free())
	work()
	if got := w.pg.One("postgres", `select string_agg(slot_name,',') from pg_replication_slots`); got != "nam_ui_slot" {
		t.Fatalf("남의 슬롯까지 건드렸다: %q", got)
	}
	if cut := look(); len(cut) != 0 {
		t.Fatal("지울 것이 없는데 지웠다고 한다")
	}

	w.open()
	it, _ := w.a.item(w.item)
	if r, err := w.a.SaveLog(ctx, it); err == nil || r.Result != core.ResFailed {
		// 받는 쪽이 아직 끊긴 것을 모를 수 있다. 곧 안다
		for range 50 {
			if time.Sleep(200 * time.Millisecond); w.a.broken1(w.item) {
				break
			}
		}
		if r, err = w.a.SaveLog(ctx, it); err == nil {
			t.Fatalf("끊겼는데 이어 붙였다: %+v", r)
		}
	}
	if c := w.cell(); c.State != core.Fail {
		t.Fatalf("시점 복구가 끊겼는데 빨강이 아니다: %+v", c)
	}
	w.now = w.now.Add(2 * time.Hour)
	w.a.plan()
	w.settle()
	for _, e := range w.a.Evidence() {
		if r := e.Run; r != nil {
			t.Logf("%s %s %s %+v", r.Job, r.Start.Format("15:04:05"), r.Result, r.Problems)
		}
	}
	if c := w.cell(); c.State == core.Fail {
		t.Fatalf("전체를 다시 떴는데 풀리지 않는다: %+v", c.Reasons)
	}
}
