//go:build linux

package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/drill"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/paper"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/rescue"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/s3"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/s3/s3test"
)

type victim struct {
	*world
	srv   *s3test.Server
	id    string
	sheet paper.Paper
}

func newVictim(t *testing.T) *victim {
	w := newWorld(t)
	w.real = true
	v := &victim{world: w, srv: s3test.New(t, 30, farPrefix)}
	w.ok(w.a.Backup(w.item))
	v.id, _ = w.far(v.srv, false)
	v.next("처음")
	_, sheet, err := w.a.MakePaper("")
	must(t, err)
	v.sheet = sheet
	return v
}

// next 는 새 파일 하나를 더해 백업하고 다른 장소로 보낸다.
func (v *victim) next(name string) {
	v.t.Helper()
	put(v.t, v.src, map[string]string{name: strings.Repeat(name, 500)})
	v.ok(v.a.Backup(v.item))
	v.ok(v.a.Copy(v.id))
	v.gap()
}

func (v *victim) gap() { time.Sleep(1200 * time.Millisecond) }

func (v *victim) rescue(want ...string) rescue.Result {
	v.t.Helper()
	into := filepath.Join(v.t.TempDir(), "새 폴더")
	l, err := rescue.Run(ctx, rescue.Options{Paper: v.sheet, Engine: v.a.eng, Into: into, Say: func(s string) { v.t.Log(s) }})
	if err != nil || len(l) != 1 {
		v.t.Fatalf("%v %+v", err, l)
	}
	v.t.Logf("%+v", l[0])
	for _, n := range want {
		if _, err := os.Stat(filepath.Join(l[0].Path, n)); err != nil {
			v.t.Errorf("%s가 없다: %v", n, err)
		}
	}
	return l[0]
}

// 모두 두 번 덮고, 절반은 숨기기까지 한다. 첫 번째로 덮기 전을 찾아야 한다.
func TestRescueAfterTwoWaves(t *testing.T) {
	v := newVictim(t)
	v.next("나중")
	v.srv.Wreck(farPrefix)
	v.gap()
	v.srv.Wreck(farPrefix)
	if r := v.rescue("처음", "나중"); !r.OK {
		t.Errorf("%+v", r)
	}
}

// 쓸모없는 이름 하나를 일찍 덮어 두어도 옛날로 되돌아가지 않는다.
func TestRescueIsNotDraggedBack(t *testing.T) {
	v := newVictim(t)
	for _, what := range []string{"1", "22"} { // 우리가 올리는 것처럼 생긴 이름이다
		if c, b := v.srv.Raw(v.srv.Up, "PUT", "/"+v.srv.Bucket+"/"+farPrefix+"p0123456789abcdef0123456789abcdef-s0123456789abcdef", "", nil, what); c != 200 {
			t.Fatal(c, b)
		}
		v.gap()
	}
	v.next("나중")
	if r := v.rescue("처음", "나중"); !r.OK {
		t.Errorf("%+v", r)
	}
	v.srv.Wreck(farPrefix) // 그 뒤에 진짜로 당해도 마찬가지다
	if r := v.rescue("처음", "나중"); !r.OK {
		t.Errorf("%+v", r)
	}
}

// 암호와 올리는 열쇠를 모두 훔친 사람은 덮거나 숨기지 않고 엔진으로 사본을 지운다. 화면이 알아야 하고, 종이로는 되살아나야 한다.
func TestSnapshotsDeletedWithTheEngine(t *testing.T) {
	v := newVictim(t)
	v.ok(v.a.KeepLocks(v.id))
	v.ok(v.a.Drill(v.item, v.id, ""))
	v.next("나중")
	if c := v.farCell(); c.State != core.Proven {
		t.Fatalf("%+v", c)
	}
	run := engineOf(t, v.srv, v.sheet.Password)
	newest := v.a.runs(v.item)
	last := newest[len(newest)-1].Snapshot
	// 옛 사본이 가장 새것이라고 적은 거짓 표시를 진짜 바로 뒤에 올린다
	old := newest[0]
	lie, _ := json.Marshal(s3.Done{Format: "drc.done/1", At: time.Now(), Copies: []core.SnapRef{{Item: v.item, Snapshot: old.Snapshot, AsOf: old.AsOf, Kind: "folder"}}})
	v.putMark(string(lie))
	v.gap()
	run("snapshot", "delete", last, "--delete")
	if out := run("snapshot", "list", "--all", "--no-incomplete"); strings.Contains(out, last) {
		t.Fatalf("공격이 흉내 나지 않았다:\n%s", out)
	}
	if r := v.rescue("처음", "나중"); !r.OK || r.Snapshot != last {
		t.Errorf("가장 새 사본만 지웠을 때: %+v", r)
	}
	j, err := v.a.Wait(ctx, v.a.KeepLocks(v.id).ID)
	must(t, err)
	if c := v.farCell(); c.State == core.Proven {
		t.Errorf("다른 장소에서 사본이 지워졌는데 초록이다: %+v %s", c, j.Error)
	}
	for _, r := range newest {
		if r.Snapshot != last {
			run("snapshot", "delete", r.Snapshot, "--delete")
		}
	}
	if r := v.rescue("처음", "나중"); !r.OK || r.Snapshot != last {
		t.Errorf("모두 지웠을 때: %+v", r)
	}
}

// 조각이 빠졌거나 이름이 바뀐 사무실 저장소를 "다 보냈다"고 하지 않는다.
func TestMissingPiecesAreNotSent(t *testing.T) {
	v := newVictim(t)
	put(t, v.src, map[string]string{"새것": strings.Repeat("새것", 9999)})
	old, _ := filepath.Glob(filepath.Join(v.dst, "p", "*", "*.f"))
	was := map[string]bool{}
	for _, p := range old {
		was[p] = true
	}
	v.ok(v.a.Backup(v.item))
	now, _ := filepath.Glob(filepath.Join(v.dst, "p", "*", "*.f"))
	for _, p := range now {
		if !was[p] {
			must(t, os.Rename(p, p+".locked"))
		}
	}
	if j, _ := v.a.Wait(ctx, v.a.Copy(v.id).ID); j.Error == "" {
		t.Error("이름이 바뀐 조각이 있는데 다 보냈다고 한다")
	}
	for _, p := range now {
		if !was[p] {
			must(t, os.Remove(p+".locked"))
		}
	}
	if j, _ := v.a.Wait(ctx, v.a.Copy(v.id).ID); j.Error == "" {
		t.Error("조각이 없는데 다 보냈다고 한다")
	}
}

// 견줄 목록을 지워도 막는 것이 풀리지 않는다. 사람이 다른 장소를 다시 정하면 이어진다.
func TestForgottenListStopsTheCopy(t *testing.T) {
	v := newVictim(t)
	l, _ := filepath.Glob(filepath.Join(v.dir, "copied-*.json"))
	if len(l) != 1 {
		t.Fatal(l)
	}
	must(t, os.Remove(l[0]))
	if j, _ := v.a.Wait(ctx, v.a.Copy(v.id).ID); j.Error == "" {
		t.Error("견줄 목록이 없는데 그냥 보냈다")
	}
	if id, _ := v.far(v.srv, false); id != v.id {
		t.Error("같은 자리인데 번호가 바뀌었다")
	}
	v.ok(v.a.Copy(v.id))
}

// engineOf 는 도둑의 엔진이다. 종이의 암호와 올리는 열쇠로 다른 장소에 바로 붙는다.
func engineOf(t *testing.T, srv *s3test.Server, password string) func(args ...string) string {
	d := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		x := exec.Command(os.Getenv("DRC_TEST_KOPIA"), args...)
		x.Env = []string{"HOME=" + d, "PATH=/usr/bin:/bin", "KOPIA_CONFIG_PATH=" + d + "/c", "KOPIA_CHECK_FOR_UPDATES=false", "KOPIA_PASSWORD=" + password}
		out, err := x.CombinedOutput()
		if err != nil && !strings.Contains(string(out), "failed to delete session marker") { // 임시 표시를 못 지웠을 뿐, 사본은 이미 목록에서 빠졌다
			t.Fatalf("%v: %v\n%s", args[:2], err, out)
		}
		return string(out)
	}
	run("repository", "connect", "s3", "--endpoint="+srv.Endpoint, "--disable-tls", "--bucket="+srv.Bucket, "--prefix="+farPrefix, "--region=us-east-1", "--access-key="+srv.Up.Access, "--secret-access-key="+srv.Up.Secret)
	return run
}

func (v *victim) putMark(body string) {
	v.t.Helper()
	c := s3.New(v.srv.Repo(s3.Beside(farPrefix, "done")), v.srv.Up.Secrets(""))
	defer c.Close()
	must(v.t, c.Put(ctx, "zz-"+core.NewID("d")+".json", strings.NewReader(body)))
}

// 올리는 열쇠만으로 가짜 색인을 더한다. 덮은 것도 숨긴 것도 없다. 무엇을 빼느냐에 따라 목록은 멀쩡한데 되살아나지 않거나, 새 사본의 기록표만 사라진다.
// 지킴이가 알아채야 하고, 종이로는 그 앞의 모습을 찾아 가장 새 사본을 되살려야 한다.
func TestFakeIndexIsSeenAndPassed(t *testing.T) {
	worked := 0
	for k := 1; k <= 2; k++ {
		v := newVictim(t)
		rd, up := s3.New(v.srv.Repo(farPrefix), v.srv.Read.Secrets("")), s3.New(v.srv.Repo(farPrefix), v.srv.Up.Secrets(""))
		defer rd.Close()
		defer up.Close()
		var l []s3.Object
		must(t, rd.List(ctx, "xn0_", func(o s3.Object) error { l = append(l, o); return nil }))
		slices.SortFunc(l, func(a, b s3.Object) int { return int(b.Size - a.Size) })
		l = slices.Delete(l, k-1, k) // 큰 것 하나를 빼고 "이 시대의 색인을 합친 것"이라고 올린다
		for _, o := range l {
			b, err := rd.Get(ctx, o.Name, "", 1<<20)
			must(t, err)
			hash, _, _ := strings.Cut(strings.TrimPrefix(o.Name, "xn0_"), "-s")
			must(t, up.Put(ctx, fmt.Sprintf("xs0_%s-s0123456789abcdef-c%d", hash, len(l)), bytes.NewReader(b)))
		}
		for _, n := range []string{"xe1", "xe2"} {
			must(t, up.Put(ctx, n, strings.NewReader("표시")))
		}
		runs := v.a.runs(v.item)
		r := v.rescue("처음")
		if !r.OK || r.Snapshot != runs[len(runs)-1].Snapshot {
			t.Errorf("%+v", r)
		}
		if strings.Contains(strings.Join(r.Notes, " "), "모습으로 열었습니다") {
			worked++
		}
		_, _ = v.a.Wait(ctx, v.a.KeepLocks(v.id).ID)
		if len(v.a.Verdict().Alarms) == 0 {
			t.Error("우리가 올리지 않은 색인이 있는데 아무 말이 없다")
		}
	}
	if worked == 0 {
		t.Fatal("공격이 흉내 나지 않았다")
	}
}

// 거짓 표시를 아무리 올려도 옛날 것을 되살리게 하지 못한다. 다만 "됐다"고는 하지 않는다.
func TestForgedMarksDoNotChooseThePast(t *testing.T) {
	v := newVictim(t)
	for i := range 30 {
		b, _ := json.Marshal(s3.Done{Format: "drc.done/1", At: time.Now(), Copies: []core.SnapRef{{Item: v.item, Snapshot: fmt.Sprint("없는 것", i), AsOf: time.Now().Add(20 * time.Hour), Kind: "folder"}}})
		v.putMark(string(b))
	}
	v.gap()
	v.next("나중")
	runs := v.a.runs(v.item)
	last := runs[len(runs)-1].Snapshot
	if r := v.rescue("처음", "나중"); r.OK || r.Snapshot != last || !strings.Contains(r.Text, "거짓 표시일 수도") {
		t.Errorf("%+v", r)
	}
	v = newVictim(t)
	v.putMark("읽을 수 없는 표시")
	if r := v.rescue("처음"); r.OK || !strings.Contains(r.Text, "알 수 없습니다") {
		t.Errorf("다 보지 못했는데 됐다고 한다: %+v", r)
	}
}

// 변경 기록은 표시보다 자주 간다. 마지막 표시 뒤에 간 것을 엔진으로 지워도 알아채고 찾아온다.
func TestLogsDeletedAfterTheLastMark(t *testing.T) {
	w := newDB(t)
	w.real = true
	srv := s3test.New(t, 30, farPrefix)
	w.backup()
	id, _ := w.far(srv, false)
	w.ok(w.a.Copy(id))
	for range 2 {
		time.Sleep(3 * time.Second)
		w.pg.SQL("shop", `insert into "주문"("손님","금액") select 9, i from generate_series(1,77) i`)
		w.log()
		w.ok(w.a.Copy(id))
	}
	want := w.pg.One("shop", sumOf)
	_, sheet, err := w.a.MakePaper("")
	must(t, err)
	w.pg.Stop()
	time.Sleep(3 * time.Second)
	run := engineOf(t, srv, sheet.Password)
	x, err := w.a.eng.Open(ctx, sheet.Store.Repo(), sheet.Secrets(), engine.OpenOpts{ReadOnly: true})
	must(t, err)
	all, err := x.List(ctx)
	must(t, err)
	_ = x.Close()
	n := 0
	for _, s := range all {
		if s.Tags["kind"] == engine.KindLog {
			if n++; n > 1 { // 전체 사본과 함께 간 첫 기록만 남긴다
				run("snapshot", "delete", s.ID, "--delete")
			}
		}
	}
	if n < 3 {
		t.Fatalf("변경 기록이 %d개뿐이다", n)
	}
	l, err := rescue.Run(ctx, rescue.Options{Paper: sheet, Engine: w.a.eng, Into: filepath.Join(t.TempDir(), "새"), Host: drill.Host{Plat: w.a.plat, Programs: bin}, Bins: map[string]string{"postgres": w.pg.Bin}})
	if err != nil || len(l) != 1 || !l[0].OK || !strings.Contains(strings.Join(l[0].Notes, " "), "모습으로 열었습니다") {
		t.Fatalf("%v %+v", err, l)
	}
	if got := w.query(filepath.Join(l[0].Path, "data"), sumOf); got != want {
		t.Errorf("%s, 원본 %s", got, want)
	}
}
