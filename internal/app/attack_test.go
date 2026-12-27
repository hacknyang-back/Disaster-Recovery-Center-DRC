//go:build linux

package app

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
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
	d := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		x := exec.Command(os.Getenv("DRC_TEST_KOPIA"), args...)
		x.Env = []string{"HOME=" + d, "PATH=/usr/bin:/bin", "KOPIA_CONFIG_PATH=" + d + "/c", "KOPIA_CHECK_FOR_UPDATES=false", "KOPIA_PASSWORD=" + v.sheet.Password}
		out, err := x.CombinedOutput()
		if err != nil && !strings.Contains(string(out), "failed to delete session marker") { // 임시 표시를 못 지웠을 뿐, 사본은 이미 목록에서 빠졌다
			t.Fatalf("%v: %v\n%s", args[:2], err, out)
		}
		return string(out)
	}
	run("repository", "connect", "s3", "--endpoint="+v.srv.Endpoint, "--disable-tls", "--bucket="+v.srv.Bucket, "--prefix="+farPrefix, "--region=us-east-1", "--access-key="+v.srv.Up.Access, "--secret-access-key="+v.srv.Up.Secret)
	newest := v.a.runs(v.item)
	last := newest[len(newest)-1].Snapshot
	// 옛 사본이 가장 새것이라고 적은 거짓 표시를 진짜 바로 뒤에 올린다
	old := newest[0]
	lie, _ := json.Marshal(s3.Done{Format: "drc.done/1", At: time.Now(), Copies: []core.SnapRef{{Item: v.item, Snapshot: old.Snapshot, AsOf: old.AsOf, Kind: "folder"}}})
	c := s3.New(engine.Repo{Endpoint: v.srv.Endpoint, Bucket: v.srv.Bucket, Prefix: s3.Beside(farPrefix, "done"), Region: "us-east-1", Insecure: true}, v.srv.Up.Secrets(""))
	defer c.Close()
	must(t, c.Put(ctx, "zz-lie.json", bytes.NewReader(lie)))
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
