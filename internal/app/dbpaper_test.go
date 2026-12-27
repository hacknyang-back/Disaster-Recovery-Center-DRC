//go:build linux

package app

import (
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgtest"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/rescue"
)

const sumOf = `select count(*)||' '||sum("금액") from "주문"`

// 새 컴퓨터에서 종이만으로 DB를 정한 시각까지 되돌린다. 노아가 있을 때와 없을 때를 모두 해 본다.
func TestDBFromPaper(t *testing.T) {
	w := newDBOn(t, pgtest.New(t, "max_prepared_transactions=10\n"))
	w.backup()
	w.pg.SQL("shop", `insert into "주문"("손님","금액") select 9, i from generate_series(1,77) i`)
	w.pg.SQL("shop", `begin;;insert into "주문"("손님","금액") values(9,1000);;prepare transaction '둘';;commit prepared '둘'`) // 이 기능을 쓰는 DB는 설정 하나가 없으면 켜지지 않는다
	want := w.pg.One("shop", sumOf)
	time.Sleep(50 * time.Millisecond)
	before := time.Now()
	time.Sleep(50 * time.Millisecond)
	w.pg.SQL("shop", `delete from "주문" where "손님"=9`)
	last := w.pg.One("shop", sumOf)
	w.log()
	page, p, err := w.a.MakePaper("")
	must(t, err)
	if len(p.Items) != 1 || p.Items[0].Kind != "postgres" || p.Items[0].Version == "" || !strings.Contains(page, "--at") {
		t.Fatalf("종이에 DB가 없다: %+v", p.Items)
	}
	// 우리가 켠 원본을 끈다. 되살린 것이 원본에 기댈 수 없다
	w.pg.Stop()

	rs := w.rescueAt(before, w.pg.Bin)
	if len(rs) != 1 || !rs[0].OK || rs[0].Kind != "postgres" || rs[0].DB == nil || rs[0].Rows == 0 || !strings.Contains(rs[0].Start, "pg_ctl") {
		t.Fatalf("%+v", rs)
	}
	if got := w.query(filepath.Join(rs[0].Path, "data"), sumOf); got != want {
		t.Errorf("노아로: %s, 지우기 직전 %s", got, want)
	}
	if rs, err = w.tryRescue(before.Add(-24*time.Hour), w.pg.Bin); err == nil || slices.ContainsFunc(rs, func(r rescue.Result) bool { return r.OK }) {
		t.Errorf("닿을 수 없는 시각인데 됐다고 한다: %+v", rs)
	}

	// 받아 둔 것보다 뒤의 시각을 부탁하면, 되는 데까지 살리되 됐다고 하지 않는다
	if rs = w.rescueAt(time.Now().Add(time.Hour), w.pg.Bin); len(rs) != 1 || rs[0].OK || !strings.Contains(rs[0].Text, "그보다 앞에서 멈췄습니다") {
		t.Errorf("부탁한 시각에 닿지 못했는데 됐다고 한다: %+v", rs)
	}

	// 노아 없이: 엔진으로 받은 두 폴더에 종이의 명령을 그대로 친다
	home := t.TempDir()
	x, _, err := w.a.open(ctx, "")
	must(t, err)
	defer x.Close()
	all, err := x.List(ctx)
	must(t, err)
	must(t, os.Mkdir(filepath.Join(home, "noah"), 0o700))
	for kind, dir := range map[string]string{"base": "db", "log": "log"} {
		var q engine.Snapshot
		for _, s := range all {
			if s.Tags["kind"] == kind {
				q = s
			}
		}
		d, err := engine.NewEmptyDir(filepath.Join(home, "noah", dir))
		must(t, err)
		_, err = x.Restore(ctx, q.ID, "", d, nil)
		must(t, err)
	}
	m := regexp.MustCompile(`(?s)<pre class="sh" id="pg">(.*?)</pre>`).FindStringSubmatch(page)
	if m == nil {
		t.Fatal("종이에 PostgreSQL을 켜는 명령이 없다")
	}
	c := exec.Command("bash", "-c", html.UnescapeString(m[1]))
	c.Env = []string{"HOME=" + home, "PATH=" + w.pg.Bin + ":/usr/bin:/bin", "LANG=C.UTF-8"}
	out, err := c.CombinedOutput()
	data := filepath.Join(home, "noah", "db", "data")
	defer func() {
		_ = exec.Command(filepath.Join(w.pg.Bin, "pg_ctl"), "-D", data, "-m", "fast", "-w", "stop").Run()
	}()
	if err != nil {
		b, _ := os.ReadFile(filepath.Join(home, "noah", "db", "db.log"))
		t.Fatalf("종이의 명령: %v\n%s\n%s", err, out, b)
	}
	must(t, exec.Command(filepath.Join(w.pg.Bin, "pg_ctl"), "-D", data, "-m", "fast", "-w", "stop").Run())
	if b, _ := os.ReadFile(filepath.Join(data, "postgresql.conf")); !strings.Contains(string(b), "\ntimezone = ") {
		t.Errorf("원본의 시간대를 옮기지 않았다:\n%s", b)
	}
	if got := w.query(data, sumOf); got != last {
		t.Errorf("종이의 명령으로: %s, 마지막 %s", got, last)
	}
}
