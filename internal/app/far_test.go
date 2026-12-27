//go:build linux

package app

import (
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/s3/s3test"
)

const farPrefix = "noah/t1/"

func kp(k s3test.Key) KeyPair { return KeyPair{k.Access, k.Secret} }

func (w *world) far(s *s3test.Server, clean bool) (string, core.CheckValue) {
	w.t.Helper()
	q := FarSpec{Endpoint: s.Endpoint, Bucket: s.Bucket, Prefix: farPrefix, Region: "us-east-1", Insecure: true, Up: kp(s.Up), Read: kp(s.Read), Lock: kp(s.Lock)}
	if clean {
		q.Clean = kp(s.Clean)
	}
	id, v, err := w.a.SetFar(ctx, q)
	must(w.t, err)
	return id, v
}

func (w *world) farCell() (c core.Cell) {
	w.t.Helper()
	for _, x := range w.a.Verdict().Cells {
		if x.Place == core.PlaceFar && x.Item == w.item {
			return x
		}
	}
	w.t.Fatal("다른 장소의 칸이 없다")
	return
}

func (w *world) ok(j *Job) Job {
	w.t.Helper()
	d, err := w.a.Wait(ctx, j.ID)
	must(w.t, err)
	if d.Error != "" {
		w.t.Fatalf("%s: %s %s", d.Kind, d.Error, d.Detail)
	}
	return d
}

func TestFarPlace(t *testing.T) {
	w := newWorld(t)
	srv := s3test.New(t, 30, farPrefix)
	w.ok(w.a.Backup(w.item))
	id, v := w.far(srv, true)
	if v.Lock != "direct" {
		t.Fatalf("%+v", v)
	}
	w.ok(w.a.Copy(id))
	if c := w.farCell(); c.State != core.Unknown || c.Newest == nil || c.Untested > 1 {
		t.Fatalf("복사만 했는데: %+v", c)
	}
	w.ok(w.a.KeepLocks(id))
	w.ok(w.a.Drill(w.item, id, ""))
	c := w.farCell()
	if c.State != core.Proven {
		t.Fatalf("%+v", c)
	}
	ver := w.a.Verdict()
	if ver.Locks[id].State != "ok" {
		t.Fatalf("%+v", ver.Locks[id])
	}
	var d core.Drill
	for _, e := range w.a.Evidence() {
		if e.Drill != nil {
			d = *e.Drill
		}
	}
	if !d.From.OfficeHidden || d.From.Place != core.PlaceFar || !d.Isolation.Proved {
		t.Fatalf("%+v %+v", d.From, d.Isolation)
	}
	// 열쇠는 비밀 폴더 밖 어디에도 남지 않는다. 정리 열쇠는 비밀 폴더에도 없다
	must(t, filepath.WalkDir(w.dir, func(p string, e os.DirEntry, err error) error {
		if err != nil || !e.Type().IsRegular() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for n, k := range map[string]s3test.Key{"up": srv.Up, "read": srv.Read, "lock": srv.Lock, "clean": srv.Clean} {
			if strings.Contains(string(b), k.Secret) && (n == "clean" || !strings.HasPrefix(p, filepath.Join(w.dir, "secrets"))) {
				t.Errorf("%s 열쇠가 %s에 남았다", n, p)
			}
		}
		return nil
	}))

	// 새로 백업하고 복사하면, 초록은 남되 새 사본은 아직 되살려 보지 않았다고 말한다
	put(t, w.src, map[string]string{"새 파일": "새것"})
	w.ok(w.a.Backup(w.item))
	w.ok(w.a.Copy(id))
	if c := w.farCell(); c.State != core.Proven || c.Untested != 1 {
		t.Fatalf("%+v", c)
	}

	// 올리는 열쇠와 정리 열쇠를 훔쳐 모두 덮고 숨긴다
	time.Sleep(1100 * time.Millisecond)
	page, sheet, err := w.a.MakePaper("")
	must(t, err)
	time.Sleep(1100 * time.Millisecond)
	before := time.Now()
	time.Sleep(1100 * time.Millisecond)
	srv.Wreck(farPrefix)
	if j, _ := w.a.Wait(ctx, w.a.KeepLocks(id).ID); j.Error != "" {
		t.Fatal(j.Error, j.Detail)
	}
	if c := w.farCell(); c.State == core.Proven {
		t.Fatalf("건드려졌는데 초록이다: %+v", c)
	}
	if j, _ := w.a.Wait(ctx, w.a.Drill(w.item, id, "").ID); j.Error == "" {
		t.Fatal("덮인 저장소가 그냥 되살아났다. 공격이 흉내 나지 않았다")
	}
	if c := w.farCell(); c.State != core.Fail {
		t.Fatalf("%+v", c)
	}
	j := w.ok(w.a.DrillAt(w.item, id, "", before))
	if d := j.Result.(core.Drill); d.Result != core.ResOK || d.From.OpenedAt.IsZero() {
		t.Fatalf("공격 전으로 열지 못했다: %+v", d)
	}
	if c := w.farCell(); c.State == core.Proven { // 지금 모습은 여전히 망가져 있다. 지난 모습이 되살아난 것으로 초록을 켜지 않는다
		t.Fatalf("지난 모습으로 연 시험이 지금의 초록이 됐다: %+v", c)
	}

	// 노아 없이 종이의 명령만으로도 같은 일이 된다. 그냥 열면 안 열리고, 종이를 만든 때로 열면 사본이 보인다
	home := t.TempDir()
	must(t, os.Mkdir(filepath.Join(home, "noah"), 0o700))
	must(t, os.Symlink(os.Getenv("DRC_TEST_KOPIA"), filepath.Join(home, "noah", "kopia")))
	m := regexp.MustCompile(`(?s)<pre class="sh" id="open">(.*?)\nsee</pre>.*<pre class="sh" id="back">(see [^<]*)</pre>`).FindStringSubmatch(page)
	if m == nil {
		t.Fatal("종이에 여는 명령이 없다")
	}
	if want := "see " + sheet.Made.In(core.KST).Format(time.RFC3339); html.UnescapeString(m[2]) != want {
		t.Errorf("종이를 만든 때가 아니다: %s, 바랐던 것 %s", m[2], want)
	}
	back := "see " + before.In(core.KST).Format(time.RFC3339) // 시험의 시계는 저장소의 시계와 다르게 간다
	for cmd, works := range map[string]bool{"see": false, back: true} {
		c := exec.Command("bash", "-c", html.UnescapeString(m[1])+"\n"+cmd)
		c.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin", "KOPIA_PASSWORD=" + sheet.Password, "AWS_ACCESS_KEY_ID=" + sheet.AccessKey, "AWS_SECRET_ACCESS_KEY=" + sheet.SecretKey}
		if out, err := c.CombinedOutput(); (err == nil) != works || works != strings.Contains(string(out), "/"+w.item) {
			t.Errorf("%s: %v\n%s", cmd, err, out)
		}
	}
}

// 사무실 저장소가 망가지면 다른 장소로 보내지 않고, 다른 장소의 사본은 그대로다.
func TestBrokenOfficeIsNotCopied(t *testing.T) {
	w := newWorld(t)
	srv := s3test.New(t, 30, farPrefix)
	w.ok(w.a.Backup(w.item))
	id, _ := w.far(srv, false)
	w.ok(w.a.Copy(id))
	w.ok(w.a.Drill(w.item, id, ""))
	l, _ := filepath.Glob(filepath.Join(w.dst, "p", "*", "*.f"))
	for _, p := range l {
		_ = os.Chmod(p, 0o600)
		must(t, os.WriteFile(p, []byte("몸값을 내라"), 0o600))
	}
	if j, _ := w.a.Wait(ctx, w.a.Copy(id).ID); j.Error == "" {
		t.Fatal("망가진 것을 복사했다")
	}
	for _, c := range w.a.Verdict().Cells {
		if c.Place == core.PlaceOffice && c.State != core.Fail {
			t.Errorf("사무실: %+v", c)
		}
		if c.Place == core.PlaceFar && c.State != core.Proven {
			t.Errorf("다른 장소: %+v", c)
		}
	}
	w.ok(w.a.Drill(w.item, id, ""))
}

func TestFarSpecIsChecked(t *testing.T) {
	w := newWorld(t)
	good := FarSpec{Endpoint: "s3.example.com", Bucket: "bucket"}
	if s, err := w.a.farStore(good); err != nil || !strings.HasPrefix(s.Prefix, "noah/t_") && !strings.HasPrefix(s.Prefix, "noah/t") || !strings.HasSuffix(s.Prefix, "/") {
		t.Fatalf("%+v %v", s, err)
	}
	for name, f := range map[string]func(q *FarSpec){
		"http로 바깥":  func(q *FarSpec) { q.Endpoint = "http://s3.example.com" },
		"주소에 명령":    func(q *FarSpec) { q.Endpoint = "a;rm -rf" },
		"주소에 길":     func(q *FarSpec) { q.Endpoint = "a/b" },
		"옵션 같은 통":   func(q *FarSpec) { q.Bucket = "--help" },
		"윗자리":       func(q *FarSpec) { q.Prefix = "../x" },
		"빈 자리 이름":   func(q *FarSpec) { q.Prefix = "a//b" },
		"줄바꿈 든 지역":  func(q *FarSpec) { q.Region = "a\nb" },
		"거꾸로 가는 속도": func(q *FarSpec) { q.UploadKBps = -1 },
	} {
		q := good
		f(&q)
		if s, err := w.a.farStore(q); err == nil {
			t.Errorf("%s: 받았다 %+v", name, s)
		}
	}
}

// 보관하는 곳을 옮기면 다른 장소에는 새 사본이 못 간다. 그것을 말하고, 옛 사본은 그대로 두고, 초록이라고 하지 않는다.
func TestMoveTellsAboutTheFarPlace(t *testing.T) {
	w := newWorld(t)
	srv := s3test.New(t, 30, farPrefix)
	w.ok(w.a.Backup(w.item))
	id, _ := w.far(srv, true)
	w.ok(w.a.Copy(id))
	_, note, err := w.a.MoveOffice(ctx, filepath.Join(filepath.Dir(w.dst), "새 디스크"))
	must(t, err)
	if !strings.Contains(note, "앞이름") {
		t.Errorf("말하지 않았다: %q", note)
	}
	w.ok(w.a.Backup(w.item))
	if j := w.wait(w.a.Copy(id)); !strings.Contains(j.Error+j.Detail, "서로 다릅니다") {
		t.Errorf("섞었거나 까닭을 모른다: %+v", j)
	}
	if c := w.farCell(); c.State == core.Proven {
		t.Errorf("%+v", c)
	}
}

// 복사가 도는 동안 새로 백업하고 보내 달라고 하면, 도는 것으로 대신하지 않는다.
func TestCopyAskedWhileCopying(t *testing.T) {
	w := newWorld(t)
	srv := s3test.New(t, 30, farPrefix)
	w.ok(w.a.Backup(w.item))
	id, _ := w.far(srv, false)
	first := w.a.Copy(id)
	for range 2000 {
		if first.running(w.a) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	second := w.a.Copy(id)
	if second.ID == first.ID || w.a.Copy(id).ID != second.ID {
		t.Error("도는 일로 대신했거나, 기다리는 일을 두 번 넣었다")
	}
	w.ok(first)
	w.ok(second)
}

func (j *Job) running(a *App) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return !j.Start.IsZero()
}
