//go:build linux

package app

import (
	"errors"
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/mysum"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/mytest"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/drill"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/rescue"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/s3/s3test"
)

type myWorld struct {
	*world
	my *mytest.Server
}

const mySum = "select concat(count(*),' ',coalesce(sum(`금액`),0),' ',coalesce(sum(crc32(`메모`)),0)) from shop.`주문`"

func newMy(t *testing.T, kind string, args ...string) *myWorld {
	t.Helper()
	if bin == "" {
		t.Skip("NOT RUN: DRC_TEST_KOPIA에 엔진의 경로를 적어야 한다")
	}
	s := mytest.New(t, kind, args...)
	s.SQL("create database shop character set utf8mb4")
	s.In("shop", "create table `손님`(id int primary key, `이름` varchar(40), `잔액` bigint not null) engine=InnoDB",
		"create table `주문`(id bigint auto_increment primary key, `손님` int, `금액` bigint, `메모` varchar(80), foreign key(`손님`) references `손님`(id)) engine=InnoDB",
		"create table `빈 표`(id int primary key) engine=InnoDB",
		"insert into `손님` with recursive n(i) as (select 1 union all select i+1 from n where i<200) select i, concat('손님 🙂 ',i), 1000 from n",
		"insert into `주문`(`손님`,`금액`,`메모`) select id, id*10, concat('첫 주문 🎁 ',id) from `손님`")
	d := t.TempDir()
	w := &world{t: t, dir: filepath.Join(d, "state"), dst: filepath.Join(d, "외장 디스크", "노아"), now: time.Now()}
	must(t, os.MkdirAll(filepath.Dir(w.dst), 0o755))
	w.open()
	_, err := w.a.AddOffice(ctx, w.dst)
	must(t, err)
	id, c, err := w.a.AddDB(ctx, kind, s.Conn(), "backup-pw", "주문 DB")
	if err != nil {
		t.Fatalf("%v %+v", err, c)
	}
	w.item = id
	w.away()
	return &myWorld{w, s}
}

func (w *myWorld) log() core.Run {
	w.t.Helper()
	return (&dbWorld{w.world, nil}).log()
}

// ask 는 되살린 DB를 사람에게 알려 준 명령 그대로 켜서 묻고 끈다. 원본의 관리자 계정으로 들어간다.
func (w *myWorld) ask(start, dir, q string) string {
	w.t.Helper()
	server, _, _ := strings.Cut(start, " &\n")
	tmp, same := w.neighbor()
	defer same()
	x := exec.Command("bash", "-c", "exec "+server)
	x.Env = append(os.Environ(), "TMPDIR="+tmp)
	must(w.t, x.Start())
	defer func() { _ = x.Process.Signal(os.Interrupt); _ = x.Process.Signal(os.Kill); _ = x.Wait() }()
	return w.at(regexp.MustCompile(`--socket='([^']+)'`).FindStringSubmatch(start)[1], q)
}

// neighbor 는 옆에서 도는 다른 MariaDB의 임시 표가 든 임시 폴더다. MariaDB는 켜질 때 임시 폴더의 이런 파일을 지우므로, 되살린 DB를 켠 뒤에도 남아 있는지 본다.
func (w *myWorld) neighbor() (dir string, same func()) {
	dir = w.t.TempDir()
	f := filepath.Join(dir, "#sql-temptable-1-1-1.MAI")
	must(w.t, os.WriteFile(f, nil, 0o600))
	return dir, func() {
		if _, err := os.Stat(f); err != nil {
			w.t.Errorf("되살린 DB가 옆 DB의 임시 표를 지웠다: %v", err)
		}
	}
}

func (w *myWorld) at(sock, q string) string {
	w.t.Helper()
	for end := time.Now().Add(time.Minute); ; time.Sleep(100 * time.Millisecond) {
		c, err := mysum.Dial(ctx, mysum.Addr{Host: sock, User: "root"})
		if err != nil {
			if time.Now().After(end) {
				w.t.Fatal(err)
			}
			continue
		}
		defer c.Close()
		if r, err := c.Rows(ctx, "select user from mysql.user where user like 'drc\\_room%' or user like 'noah%'"); err != nil || len(r) > 0 {
			w.t.Errorf("되살린 DB에 우리 계정이 남아 있다: %v %v", r, err)
		}
		v, err := c.One(ctx, q)
		must(w.t, err)
		return v
	}
}

func (w *myWorld) rescue(at time.Time) ([]rescue.Result, error) {
	w.t.Helper()
	_, p, err := w.a.MakePaper("")
	must(w.t, err)
	return rescue.Run(ctx, rescue.Options{Paper: p, Engine: w.a.eng, Into: filepath.Join(w.t.TempDir(), "새"), At: at, Host: drill.Host{Plat: w.a.plat, Programs: bin},
		Bins: map[string]string{w.my.Kind: w.my.Bin, "xtrabackup": w.my.Tool}})
}

// ROADMAP 0.2의 완료 기준을 MariaDB와 MySQL에서: 표를 지우고, 지우기 직전으로 되돌리고, 종이만으로(노아가 있을 때와 없을 때) 되살린다.
func TestMyDropTableAndGoBack(t *testing.T) {
	mytest.Each(t, func(t *testing.T, kind string) {
		w := newMy(t, kind)
		r := w.backup()
		d := w.drill()
		if d.Result != core.ResOK || d.DB == nil || d.DB.Mark != "exact" || d.DB.ContentEqual == 0 {
			t.Fatalf("백업 %+v\n훈련 %+v %+v", r, d, d.DB)
		}
		if c := w.cell(); c.State != core.Proven {
			t.Fatalf("초록이어야 한다: %+v", c)
		}
		w.my.In("shop", "insert into `주문`(`손님`,`금액`,`메모`) select id, 7, concat('지우기 전 ',id) from `손님`")
		want := w.my.One(mySum)
		time.Sleep(2100 * time.Millisecond) // MariaDB는 시각을 초까지만 적는다
		before := time.Now()
		time.Sleep(1100 * time.Millisecond)
		w.my.In("shop", "drop table `주문`")
		w.my.In("shop", "insert into `손님` values(1000,'지운 뒤',1)")
		w.log()

		into := t.TempDir()
		t0 := time.Now()
		j := w.wait(w.a.RestoreAt(w.item, "", "", "", into, before))
		back, _ := j.Result.(Restored)
		if j.Error != "" || !back.OK {
			t.Fatalf("%s %s %+v", j.Error, j.Detail, back)
		}
		t.Logf("지우기 직전으로 되돌리기 %.1f초: %s", time.Since(t0).Seconds(), back.Text)
		if got := w.ask(back.Start, back.Path, mySum); got != want {
			t.Fatalf("지우기 직전과 다르다: %s, 원본 %s", got, want)
		}
		if b, _ := os.ReadFile(filepath.Join(back.Path, "my.cnf")); !strings.Contains(string(b), "skip-networking") {
			t.Error("되살린 DB가 밖에 열릴 수 있다")
		}
		j = w.wait(w.a.RestoreAt(w.item, "", "", "", t.TempDir(), time.Time{}))
		if back, _ = j.Result.(Restored); j.Error != "" || w.ask(back.Start, back.Path, "select concat((select count(*) from information_schema.tables where table_name='주문'),(select count(*) from shop.`손님`))") != "0201" {
			t.Fatalf("끝까지 되살린 것이 다르다: %s %s", j.Error, j.Detail)
		}
		if j = w.wait(w.a.RestoreAt(w.item, "", "", "", t.TempDir(), before.Add(-24*time.Hour))); j.Error == "" {
			t.Error("없는 시각으로 되살렸다고 한다")
		}

		page, p, err := w.a.MakePaper("")
		must(t, err)
		if len(p.Items) != 1 || p.Items[0].Kind != kind || p.Items[0].Version == "" || strings.Contains(page, "PostgreSQL을 켭니다") {
			t.Fatalf("종이의 DB가 다르다: %+v", p.Items)
		}
		w.my.Stop() // 되살린 것이 원본에 기댈 수 없다
		rs, err := w.rescue(before)
		if err != nil || len(rs) != 1 || !rs[0].OK || rs[0].Kind != kind || rs[0].DB == nil || rs[0].Rows == 0 {
			t.Fatalf("%v %+v", err, rs)
		}
		if got := w.ask(rs[0].Start, rs[0].Path, mySum); got != want {
			t.Errorf("종이와 노아로: %s, 지우기 직전 %s", got, want)
		}
		if rs, err = w.rescue(time.Now().Add(time.Hour)); err != nil || len(rs) != 1 || rs[0].OK || !strings.Contains(rs[0].Text, "그보다 앞에서 멈췄습니다") {
			t.Errorf("부탁한 시각에 닿지 못했는데 됐다고 한다: %v %+v", err, rs)
		}

		x, _, err := w.a.open(ctx, "")
		must(t, err)
		defer x.Close()
		all, err := x.List(ctx)
		must(t, err)
		// 노아 없이: 엔진으로 받은 두 폴더에 종이의 명령을 그대로 친다. 지우기 직전까지 한 번, 시각을 비워 끝까지 한 번
		byHand := func(T string, look func(sock string)) {
			home := t.TempDir()
			must(t, os.Mkdir(filepath.Join(home, "noah"), 0o700))
			for k, dir := range map[string]string{"base": "db", "log": "log"} {
				var q engine.Snapshot
				for _, s := range all {
					if s.Tags["kind"] == k {
						q = s
					}
				}
				d, err := engine.NewEmptyDir(filepath.Join(home, "noah", dir))
				must(t, err)
				_, err = x.Restore(ctx, q.ID, "", d, nil)
				must(t, err)
			}
			m := regexp.MustCompile(`(?s)<pre class="sh" id="my">(.*?)</pre>`).FindStringSubmatch(page)
			if m == nil {
				t.Fatal("종이에 켜는 명령이 없다")
			}
			// 누가 사본의 설정에 제 프로그램을 끼워 넣어도, 종이의 명령은 그것을 켜지 않는다
			for _, n := range []string{"conf/noah.cnf", "data/backup-my.cnf"} {
				f, err := os.OpenFile(filepath.Join(home, "noah", "db", n), os.O_APPEND|os.O_WRONLY, 0)
				must(t, err)
				_, err = f.WriteString("\n[mysqld]\nplugin_dir=/proc/self/cwd\nplugin-load-add=evil.so\ninit_file=/tmp/evil\n")
				must(t, errors.Join(err, f.Close()))
			}
			sh := strings.Replace(html.UnescapeString(m[1]), "\nT=''\n", "\nT='"+T+"'\n", 1)
			tmp, same := w.neighbor()
			defer same()
			c := exec.Command("bash", "-c", sh)
			c.Env = []string{"HOME=" + home, "PATH=" + w.my.Bin + ":" + w.my.Tool + ":/usr/bin:/bin", "LANG=C.UTF-8", "TMPDIR=" + tmp}
			out, err := c.CombinedOutput()
			pid, _ := os.ReadFile(filepath.Join(home, "noah", "db", "pid"))
			defer func() {
				if n, err := strconv.Atoi(strings.TrimSpace(string(pid))); err == nil {
					_ = exec.Command("kill", strconv.Itoa(n)).Run()
					time.Sleep(2 * time.Second)
				}
			}()
			if err != nil || !strings.Contains(string(out), "다 됐습니다") {
				b, _ := os.ReadFile(filepath.Join(home, "noah", "db", "db.log"))
				t.Fatalf("종이의 명령: %v\n%s\n%s", err, out, b)
			}
			for _, n := range []string{"my.cnf", "data/backup-my.cnf"} {
				if b, err := os.ReadFile(filepath.Join(home, "noah", "db", n)); err != nil || strings.Contains(string(b), "evil") || !strings.Contains(string(b), "innodb_page_size") {
					t.Errorf("%s: %v\n%s", n, err, b)
				}
			}
			look(filepath.Join(home, "noah", "db", "s"))
		}
		byHand(before.In(core.KST).Format("2006-01-02 15:04:05"), func(sock string) {
			if got := w.at(sock, mySum); got != want {
				t.Errorf("종이의 명령으로: %s, 지우기 직전 %s", got, want)
			}
		})
		byHand("", func(sock string) {
			// 표 하나가 지워졌고, 지운 뒤에 온 손님까지 201명이다
			if got := w.at(sock, "select concat((select count(*) from information_schema.tables where table_name='주문'),(select count(*) from shop.`손님`))"); got != "0201" {
				t.Errorf("종이의 명령으로 끝까지: %s", got)
			}
		})
	})
}

// 재해 훈련을 세 번 이어서 한다. 그때마다 업무가 이어지고, 다른 장소의 사본과 종이의 값만 쓴다.
func TestMyExerciseThreeTimes(t *testing.T) {
	mytest.Each(t, func(t *testing.T, kind string) {
		w := newMy(t, kind)
		srv := s3test.New(t, 30, farPrefix)
		w.backup()
		far, _ := w.far(srv, true)
		w.ok(w.a.Copy(far))
		_, p, err := w.a.MakePaper("")
		must(t, err)
		id, pw := w.words(p)
		must(t, w.a.change(func(q *core.Target) error { q.Items[0].Goal = core.Goal{RPOMin: 60, RTOMin: 30}; return nil }))
		must(t, w.a.plat.DeleteSecret(far+keyRead+".access")) // 저장해 둔 열쇠가 없어도 종이의 값만으로 되어야 한다
		must(t, w.a.plat.DeleteSecret(far+keyRead+".secret"))
		for n := range 3 {
			w.my.In("shop", fmt.Sprintf("insert into `주문`(`손님`,`금액`,`메모`) select id, %d, '훈련 사이의 주문' from `손님`", n))
			w.log()
			w.ok(w.a.Copy(far))
			w.now = time.Now()
			t0 := time.Now()
			_, err = w.a.StartExercise(false, time.Now().Add(-time.Minute))
			must(t, err)
			must(t, w.a.OpenExercise(ctx, id, pw, p.AccessKey, p.SecretKey))
			hash, err := w.a.ChooseExercise(core.Choice{})
			must(t, err)
			must(t, w.a.ApproveExercise(hash))
			got := w.restored()
			if l := got.Items; len(l) != 1 || !l[0].OK || l[0].Drill == nil || l[0].Drill.Result != core.ResOK || l[0].Drill.From.Place != core.PlaceFar || l[0].Drill.DB.Mark != "exact" {
				t.Fatalf("%d번째: %+v", n+1, got.Items)
			}
			must(t, w.a.StepExercise("forget", "done", "0명"))
			must(t, w.a.StepExercise("look", "done", "주문 화면을 봤다"))
			page, csv, err := w.a.Report(got.ID)
			must(t, err)
			if !strings.Contains(page, "모두 되살아났고 모두 같음") || !strings.Contains(csv, "잃은 시간") {
				t.Errorf("%d번째 보고서가 다르다", n+1)
			}
			dr := got.Items[0].Drill
			t.Logf("%d번째 %.1f초, 표 %d개 %d줄 같음 (받기 %.1f, 켜기 %.1f, 돌리기 %.1f, 견주기 %.1f)", n+1, time.Since(t0).Seconds(), dr.DB.ContentEqual, dr.Data.Rows, dr.Seconds.Fetch, dr.Seconds.Start, dr.Seconds.Replay, dr.Seconds.Compare)
		}
		if past := w.a.Exercises(); len(past) != 3 || slices.ContainsFunc(past, func(e PastExercise) bool { return e.Result != core.ResOK || !e.Sealed }) {
			t.Fatalf("%+v", past)
		}

		// 진짜로 다 사라졌다: 운영 DB, 노아의 상태 폴더(열쇠와 기록장), 사무실 저장소. 남은 것은 종이와 다른 장소의 사본뿐이다
		want := w.my.One(mySum)
		w.stop()
		w.my.Kill()
		eng := w.a.eng
		plat := w.a.plat
		for _, d := range []string{w.my.Data(), w.dir, w.dst} {
			must(t, os.RemoveAll(d))
		}
		t0 := time.Now()
		rs, err := rescue.Run(ctx, rescue.Options{Paper: p, Engine: eng, Into: filepath.Join(t.TempDir(), "새"), Host: drill.Host{Plat: plat, Programs: bin}, Bins: map[string]string{kind: w.my.Bin, "xtrabackup": w.my.Tool}})
		if err != nil || len(rs) != 1 || !rs[0].OK {
			t.Fatalf("%v %+v", err, rs)
		}
		if got := w.ask(rs[0].Start, rs[0].Path, mySum); got != want {
			t.Errorf("다 사라진 뒤 되살린 것 %s, 정답 %s", got, want)
		}
		t.Logf("다 사라진 뒤 종이와 다른 장소의 사본만으로 %.1f초", time.Since(t0).Seconds())
	})
}

// 백업하는 동안 운영의 쓰기가 얼마나 멈추고, 응답이 얼마나 느려지는지 잰다.
func TestMyWritesKeepFlowing(t *testing.T) {
	mytest.Each(t, func(t *testing.T, kind string) {
		rows, calm := 20000, 5*time.Second
		if os.Getenv("DRC_LONG") != "" {
			rows, calm = 500000, 60*time.Second
		}
		w := newMy(t, kind)
		for n := 200; n < rows; n *= 2 {
			w.my.In("shop", "insert into `주문`(`손님`,`금액`,`메모`) select `손님`, `금액`, `메모` from `주문`")
		}
		type hit struct {
			at   time.Time
			took time.Duration
		}
		var mu sync.Mutex
		var hits []hit
		var wg sync.WaitGroup
		quit := make(chan struct{})
		for i := range 4 { // 사람 넷이 0.02초마다 주문한다. 멈춘 동안 밀린 것도 보이게, 정한 시각부터 잰다
			c := w.my.Admin("shop")
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer c.Close()
				next := time.Now()
				for n := i; ; n += 4 {
					next = next.Add(20 * time.Millisecond)
					select {
					case <-quit:
						return
					case <-time.After(time.Until(next)):
					}
					for _, q := range []string{"begin", "insert into `주문`(`손님`,`금액`,`메모`) values(7,1,'도는 중')", "update `손님` set `잔액`=`잔액`-1 where id=" + strconv.Itoa(n%200+1), "commit"} {
						if err := c.Exec(ctx, q); err != nil {
							t.Error(err)
							return
						}
					}
					mu.Lock()
					hits = append(hits, hit{next, time.Since(next)})
					mu.Unlock()
				}
			}()
		}
		say := func(name string, from, to time.Time) time.Duration {
			mu.Lock()
			defer mu.Unlock()
			var l []time.Duration
			for _, h := range hits {
				if !h.at.Before(from) && h.at.Before(to) {
					l = append(l, h.took)
				}
			}
			if len(l) == 0 {
				t.Fatalf("%s: 쓰기가 하나도 없다", name)
			}
			slices.Sort(l)
			at := func(p float64) time.Duration { return l[int(p*float64(len(l)-1))].Round(100 * time.Microsecond) }
			t.Logf("%s: %.0f초 동안 %d건, 가운데 %v, 95%% %v, 99%% %v, 가장 느린 것 %v", name, to.Sub(from).Seconds(), len(l), at(.5), at(.95), at(.99), at(1))
			return at(1)
		}
		for end := time.Now().Add(5 * time.Minute); ; time.Sleep(time.Second) { // 줄을 한꺼번에 넣은 뒤에는 서버가 한동안 디스크에 밀려 있다. 그것이 백업의 탓으로 보이지 않게 따라잡을 때까지 기다린다
			mu.Lock()
			n := len(hits)
			calmed := n >= 400 && !slices.ContainsFunc(hits[n-400:], func(h hit) bool { return h.took > time.Second })
			mu.Unlock()
			if calmed {
				break
			}
			if time.Now().After(end) {
				t.Fatal("NOT RUN: 백업을 시작하기 전부터 이 컴퓨터가 쓰기를 따라가지 못한다")
			}
		}
		t0 := time.Now()
		time.Sleep(calm)
		t1 := time.Now()
		r := w.backup()
		t2 := time.Now()
		time.Sleep(time.Second)
		close(quit)
		wg.Wait()
		say("백업 전", t0, t1)
		worst := say("백업하는 동안", t1, t2)
		t.Logf("백업 %s, 기준점 %+v", r.Result, r.Marks)
		if worst > 5*time.Second {
			t.Errorf("쓰기가 %v 멈췄다", worst)
		}
	})
}
