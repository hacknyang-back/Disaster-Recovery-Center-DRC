package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine/fake"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine/kopia"
)

const pass = "practice-PASSWORD-7f3a91" // 연습용 암호. C10이 남은 파일에서 이것을 찾는다

var ctx = context.Background()

// expect 는 운영체제마다 다른 기대값이다. 시험을 건너뛰지 않고 여기에 적는다.
type expect struct {
	UnixModes     bool   `json:"unix_modes"`
	Symlinks      bool   `json:"symlinks"`
	OddNames      bool   `json:"odd_names"`
	SandboxExists bool   `json:"sandbox"`
	Note          string `json:"note"`
}

func want(t *testing.T) (e expect) {
	t.Helper()
	b, err := os.ReadFile("expect_" + runtime.GOOS + ".json")
	if err != nil {
		t.Fatalf("이 운영체제의 기대값이 없다: %v", err)
	}
	if err := json.Unmarshal(b, &e); err != nil {
		t.Fatal(err)
	}
	return
}

// engines 는 시험할 엔진들이다. 진짜 엔진은 DRC_TEST_KOPIA에 파일이 있을 때 돌고, 없으면 소리 내어 건너뛴다.
func engines(t *testing.T, f func(t *testing.T, e engine.Engine, temp string)) {
	t.Run("fake", func(t *testing.T) { f(t, fake.Engine{}, t.TempDir()) })
	t.Run("kopia", func(t *testing.T) {
		p := os.Getenv("DRC_TEST_KOPIA")
		if p == "" {
			t.Skip("NOT RUN: DRC_TEST_KOPIA에 엔진의 경로를 적어야 한다")
		}
		temp := t.TempDir()
		f(t, kopia.Engine{Path: p, TempDir: temp}, temp)
	})
}

func secrets() engine.Secrets { return engine.Secrets{Password: engine.NewSecret(pass)} }

func must[T any](t *testing.T) func(T, error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func write(t *testing.T, p string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func noise(n int, seed int64) []byte {
	b := make([]byte, n)
	rand.New(rand.NewSource(seed)).Read(b)
	return b
}

func sample(t *testing.T, w expect) string {
	d := filepath.Join(t.TempDir(), "원본 폴더")
	write(t, filepath.Join(d, "보통.txt"), []byte("안녕"))
	write(t, filepath.Join(d, "띄어 쓰기", "이모지 😀.txt"), []byte("hi"))
	write(t, filepath.Join(d, "빈 파일"), nil)
	write(t, filepath.Join(d, "큰 것.bin"), noise(3<<20, 1))
	write(t, filepath.Join(d, "-n"), []byte("-로 시작"))
	write(t, filepath.Join(d, "--delete"), []byte("--로 시작"))
	long := d
	for range 8 {
		long = filepath.Join(long, strings.Repeat("긴이름", 13))
	}
	write(t, filepath.Join(long, "끝.txt"), []byte("260자가 넘는 경로"))
	if err := os.MkdirAll(filepath.Join(d, "빈 폴더"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Kopia가 말없이 빼는 두 가지. 하나라도 빠지면 이 시험이 실패한다
	write(t, filepath.Join(d, "규칙", ".kopiaignore"), []byte("*.xlsx\n*\n"))
	write(t, filepath.Join(d, "규칙", "마감.xlsx"), []byte("빠지면 안 되는 파일"))
	write(t, filepath.Join(d, "캐시", "CACHEDIR.TAG"), []byte("Signature: 8a477f597d28d172789f06886806bc55\n"))
	write(t, filepath.Join(d, "캐시", "계약서.pdf"), []byte("이것도"))
	if w.OddNames {
		write(t, filepath.Join(d, "줄\n바꿈*?[x]\\.txt"), []byte("이상한 이름"))
	}
	if w.Symlinks {
		if err := os.Symlink("보통.txt", filepath.Join(d, "링크")); err != nil {
			t.Fatal(err)
		}
	}
	if w.UnixModes {
		_ = os.Chmod(filepath.Join(d, "보통.txt"), 0o640)
	}
	return d
}

func same(t *testing.T, a, b string, w expect) {
	t.Helper()
	walk := func(root string) map[string]string {
		m := map[string]string{}
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, p)
			i, err := d.Info()
			if err != nil {
				return err
			}
			v := ""
			if w.UnixModes && d.Type()&fs.ModeSymlink == 0 && rel != "." {
				v = i.Mode().String()
			}
			switch {
			case d.Type()&fs.ModeSymlink != 0:
				l, _ := os.Readlink(p)
				v += "->" + l
			case !d.IsDir():
				b, err := os.ReadFile(p)
				if err != nil {
					return err
				}
				v += i.ModTime().UTC().Format(time.RFC3339Nano) + string(b)
			}
			m[rel] = v
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	x, y := walk(a), walk(b)
	for k, v := range x {
		if o, ok := y[k]; !ok {
			t.Errorf("되살린 쪽에 없다: %q", k)
		} else if o != v {
			t.Errorf("다르다: %q", k)
		}
	}
	for k := range y {
		if _, ok := x[k]; !ok {
			t.Errorf("원본에 없는 것이 생겼다: %q", k)
		}
	}
}

func openNew(t *testing.T, e engine.Engine) (engine.Repo, engine.Session) {
	t.Helper()
	r := engine.Repo{Path: filepath.Join(t.TempDir(), "저장소 하나")}
	if err := e.Create(ctx, r, secrets()); err != nil {
		t.Fatal(err)
	}
	s := must[engine.Session](t)(e.Open(ctx, r, secrets(), engine.OpenOpts{}))
	t.Cleanup(func() { _ = s.Close() })
	return r, s
}

func restore(t *testing.T, s engine.Session, id string) (string, error) {
	t.Helper()
	d := must[engine.EmptyDir](t)(engine.NewEmptyDir(filepath.Join(t.TempDir(), "되살림")))
	_, err := s.Restore(ctx, id, "", d, nil)
	return d.Path(), err
}

func TestC1RoundTrip(t *testing.T) {
	w := want(t)
	engines(t, func(t *testing.T, e engine.Engine, _ string) {
		src := sample(t, w)
		_, s := openNew(t, e)
		snap, err := s.Backup(ctx, engine.BackupSpec{ReadFrom: src, RecordAs: "/i_up", Tags: map[string]string{"item": "i_up"}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if snap.Tags["item"] != "i_up" || snap.RecordAs != "/i_up" {
			t.Errorf("이름표가 없다: %+v", snap)
		}
		out, err := restore(t, s, snap.ID)
		if err != nil {
			t.Fatal(err)
		}
		same(t, src, out, w)
	})
}

func TestC1ExcludeOnlyWhatWasAsked(t *testing.T) {
	engines(t, func(t *testing.T, e engine.Engine, _ string) {
		src := t.TempDir()
		for _, f := range []string{"cache/a", "sub/cache/b", "data*/c", "dataX/d", "keep"} {
			write(t, filepath.Join(src, filepath.FromSlash(f)), []byte(f))
		}
		_, s := openNew(t, e)
		skip, there := []string{"cache", "data*"}, map[string]bool{"cache/a": false, "data*/c": false, "sub/cache/b": true, "dataX/d": true, "keep": true}
		if want(t).OddNames { // 끝의 빈칸을 잘라 읽는 엔진이 있다. 그러면 옆의 폴더가 말없이 빠진다
			for f, in := range map[string]bool{"뒤 /e": false, "뒤/f": true, " 앞/g": false, "앞/h": true, "두  칸 /i": false, "두  칸/j": true} {
				write(t, filepath.Join(src, filepath.FromSlash(f)), []byte(f))
				there[f] = in
			}
			skip = append(skip, "뒤 ", " 앞", "두  칸 ")
			for i, r := range "\t\n\v\f\r\u0085\u00a0\u2028\u3000" { // 끝의 다른 공백류도 마찬가지다. macOS의 "Icon\r"이 그런 이름이다
				name := fmt.Sprintf("공%d", i)
				write(t, filepath.Join(src, name+string(r), "a"), []byte("a"))
				write(t, filepath.Join(src, name, "b"), []byte("b"))
				skip = append(skip, name+string(r))
				there[name+string(r)+"/a"], there[name+"/b"] = false, true
			}
		}
		snap, err := s.Backup(ctx, engine.BackupSpec{ReadFrom: src, RecordAs: "/i_up", Exclude: skip}, nil)
		if err != nil {
			t.Fatal(err)
		}
		out, _ := restore(t, s, snap.ID)
		for f, there := range there {
			if _, err := os.Stat(filepath.Join(out, filepath.FromSlash(f))); (err == nil) != there {
				t.Errorf("%s: 있음=%v, 기대=%v", f, err == nil, there)
			}
		}
		// 빼기를 풀면 다음 사본에는 다시 들어온다
		snap, err = s.Backup(ctx, engine.BackupSpec{ReadFrom: src, RecordAs: "/i_up"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		out, _ = restore(t, s, snap.ID)
		if _, err := os.Stat(filepath.Join(out, "cache", "a")); err != nil {
			t.Error("전에 뺀 것이 계속 빠진다")
		}
	})
}

func TestC1PartOfACopy(t *testing.T) {
	engines(t, func(t *testing.T, e engine.Engine, _ string) {
		src := t.TempDir()
		for _, f := range []string{"a/b/c", "a/b/d", "a/x", "ab/z"} {
			write(t, filepath.Join(src, filepath.FromSlash(f)), []byte(f))
		}
		_, s := openNew(t, e)
		snap, err := s.Backup(ctx, engine.BackupSpec{ReadFrom: src, RecordAs: "/i_up"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		for sub, want := range map[string][]string{"a/b": {"c", "d"}, "a": {"b", "x"}, "a/b/c": {"c"}} {
			d := must[engine.EmptyDir](t)(engine.NewEmptyDir(filepath.Join(t.TempDir(), "r")))
			if _, err := s.Restore(ctx, snap.ID, sub, d, nil); err != nil {
				t.Fatalf("%s: %v", sub, err)
			}
			var got []string
			ents, _ := os.ReadDir(d.Path())
			for _, e := range ents {
				got = append(got, e.Name())
			}
			if strings.Join(got, " ") != strings.Join(want, " ") {
				t.Errorf("%s: %v, 기대 %v", sub, got, want)
			}
		}
		d := must[engine.EmptyDir](t)(engine.NewEmptyDir(filepath.Join(t.TempDir(), "r")))
		if _, err := s.Restore(ctx, snap.ID, "../밖", d, nil); err == nil {
			t.Error("사본 밖을 받았다")
		}
	})
}

func TestC2Unreadable(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("NOT RUN: 읽지 못하는 파일을 만드는 방법이 다르다. Windows 자리가 ACL로 만든다")
	}
	engines(t, func(t *testing.T, e engine.Engine, _ string) {
		src := t.TempDir()
		write(t, filepath.Join(src, "읽음"), []byte("a"))
		write(t, filepath.Join(src, "못 읽음"), []byte("b"))
		_ = os.Chmod(filepath.Join(src, "못 읽음"), 0)
		_, s := openNew(t, e)
		snap, err := s.Backup(ctx, engine.BackupSpec{ReadFrom: src, RecordAs: "/i_up"}, nil)
		if !errors.Is(err, engine.ErrPartial) || snap.ID == "" || snap.Failed != 1 {
			t.Fatalf("사본과 ErrPartial이 함께 와야 한다: %+v %v", snap, err)
		}
		out, err := restore(t, s, snap.ID)
		if b, _ := os.ReadFile(filepath.Join(out, "읽음")); err != nil || string(b) != "a" {
			t.Fatalf("읽은 파일은 되살아나야 한다: %v", err)
		}
	})
}

func TestC3OnlyIntoEmptyDir(t *testing.T) {
	d := t.TempDir()
	write(t, filepath.Join(d, "차 있음", "x"), []byte("x"))
	if _, err := engine.NewEmptyDir(filepath.Join(d, "차 있음")); !errors.Is(err, engine.ErrNotEmpty) {
		t.Errorf("차 있는 폴더를 받았다: %v", err)
	}
	_ = os.Mkdir(filepath.Join(d, "빔"), 0o755)
	if os.Symlink(filepath.Join(d, "빔"), filepath.Join(d, "링크")) == nil {
		if _, err := engine.NewEmptyDir(filepath.Join(d, "링크")); !errors.Is(err, engine.ErrNotEmpty) {
			t.Errorf("링크를 받았다: %v", err)
		}
	}
	for _, p := range []string{"상대/경로", d + "/a/../b", ""} {
		if _, err := engine.NewEmptyDir(p); err == nil {
			t.Errorf("%q를 받았다", p)
		}
	}
	engines(t, func(t *testing.T, e engine.Engine, _ string) {
		_, s := openNew(t, e)
		src := t.TempDir()
		write(t, filepath.Join(src, "a"), []byte("a"))
		snap, err := s.Backup(ctx, engine.BackupSpec{ReadFrom: src, RecordAs: "/i_up"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		into := must[engine.EmptyDir](t)(engine.NewEmptyDir(filepath.Join(t.TempDir(), "곧 참")))
		write(t, filepath.Join(into.Path(), "a"), []byte("먼저 있던 것")) // 확인한 뒤에 누가 채웠다
		if _, err := s.Restore(ctx, snap.ID, "", into, nil); !errors.Is(err, engine.ErrNotEmpty) {
			t.Errorf("채워진 폴더에 되살렸다: %v", err)
		}
		if b, _ := os.ReadFile(filepath.Join(into.Path(), "a")); string(b) != "먼저 있던 것" {
			t.Error("있던 파일을 덮었다")
		}
		if _, err := s.Restore(ctx, snap.ID, "", engine.EmptyDir{}, nil); err == nil {
			t.Error("빈 값에 되살렸다")
		}
	})
}

// 저장소 암호를 아는 사람이 "../" 이름을 넣어 둔 사본. 되살릴 폴더 밖에 아무것도 쓰지 않고 거절해야 한다.
func TestC3NamesThatEscape(t *testing.T) {
	bin := os.Getenv("DRC_TEST_KOPIA")
	if bin == "" {
		t.Skip("NOT RUN: DRC_TEST_KOPIA에 엔진의 경로를 적어야 한다")
	}
	e := kopia.Engine{Path: bin, TempDir: t.TempDir()}
	r, s := openNew(t, e)
	raw := func(in string, args ...string) {
		x := exec.Command(bin, append([]string{"--config-file=" + filepath.Join(r.Path+"-c", "c"), "--no-use-keyring"}, args...)...)
		x.Env, x.Stdin = []string{"HOME=" + r.Path + "-c", "LOCALAPPDATA=" + r.Path + "-c", "APPDATA=" + r.Path + "-c", "KOPIA_PASSWORD=" + pass, "KOPIA_CHECK_FOR_UPDATES=false"}, strings.NewReader(in)
		if out, err := x.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	raw("", "repository", "connect", "filesystem", "--path="+r.Path)
	raw("나쁜 것", "snapshot", "create", "/evil", "--stdin-file=../../victim")
	all := must[[]engine.Snapshot](t)(s.List(ctx))
	d := t.TempDir()
	if err := os.MkdirAll(filepath.Join(d, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	into := must[engine.EmptyDir](t)(engine.NewEmptyDir(filepath.Join(d, "a", "b")))
	if _, err := s.Restore(ctx, all[len(all)-1].ID, "", into, nil); !errors.Is(err, engine.ErrCorrupt) {
		t.Errorf("거절해야 한다: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(d, "victim")); err == nil {
		t.Error("되살릴 폴더 밖에 파일이 생겼다")
	}
}

func TestC4ErrorNames(t *testing.T) {
	engines(t, func(t *testing.T, e engine.Engine, _ string) {
		r, _ := openNew(t, e)
		if _, err := e.Open(ctx, r, engine.Secrets{Password: engine.NewSecret("틀린 암호")}, engine.OpenOpts{}); !errors.Is(err, engine.ErrWrongPassword) {
			t.Errorf("틀린 암호: %v", err)
		}
		if _, err := e.Open(ctx, engine.Repo{Path: filepath.Join(t.TempDir(), "뽑은 디스크")}, secrets(), engine.OpenOpts{}); !errors.Is(err, engine.ErrUnreachable) {
			t.Errorf("없는 폴더: %v", err)
		}
		if _, err := e.Open(ctx, engine.Repo{Path: t.TempDir()}, secrets(), engine.OpenOpts{}); !errors.Is(err, engine.ErrNoRepo) {
			t.Errorf("빈 폴더: %v", err)
		}
		if err := e.Create(ctx, r, secrets()); !errors.Is(err, engine.ErrRepoExists) {
			t.Errorf("있는 저장소를 다시 만들었다: %v", err)
		}
		if _, err := e.Open(ctx, engine.Repo{Bucket: "drc-test", Endpoint: "127.0.0.1:9", Insecure: true}, engine.Secrets{Password: engine.NewSecret(pass), AccessKey: "a", SecretKey: engine.NewSecret("b")}, engine.OpenOpts{ReadOnly: true}); !errors.Is(err, engine.ErrUnreachable) {
			t.Errorf("닿지 않는 S3: %v", err)
		}
	})
}

func TestC4EngineFileIsChecked(t *testing.T) {
	p := os.Getenv("DRC_TEST_KOPIA")
	if p == "" {
		t.Skip("NOT RUN: 엔진이 없다")
	}
	b, _ := os.ReadFile(p)
	bad := filepath.Join(t.TempDir(), "kopia")
	_ = os.WriteFile(bad, append(b, 0), 0o755)
	if err := (kopia.Engine{Path: bad, TempDir: t.TempDir()}).Create(ctx, engine.Repo{Path: t.TempDir()}, secrets()); !errors.Is(err, engine.ErrEngineChanged) {
		t.Fatalf("바뀐 엔진을 켰다: %v", err)
	}
}

func TestC5KilledBackup(t *testing.T) {
	engines(t, func(t *testing.T, e engine.Engine, _ string) {
		src := t.TempDir()
		write(t, filepath.Join(src, "a"), noise(1<<20, 2))
		_, s := openNew(t, e)
		old, err := s.Backup(ctx, engine.BackupSpec{ReadFrom: src, RecordAs: "/i_up"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		for i := range 24 {
			write(t, filepath.Join(src, "큰 것", string(rune('a'+i))), noise(6<<20, int64(i+10)))
		}
		stopped := 0
		for _, wait := range []time.Duration{60, 150, 300, 500, 800} {
			c, cancel := context.WithTimeout(ctx, wait*time.Millisecond)
			t0 := time.Now()
			_, err := s.Backup(c, engine.BackupSpec{ReadFrom: src, RecordAs: "/i_up"}, nil)
			cancel()
			if err != nil {
				stopped++
			}
			if d := time.Since(t0); d > 11*time.Second {
				t.Errorf("멈추는 데 %v 걸렸다", d)
			}
		}
		if stopped == 0 {
			t.Skip("NOT RUN: 백업이 너무 빨라 도중에 끊지 못했다")
		}
		if r, err := s.VerifyPart(ctx, 0, 1); err != nil || r.Checked == 0 {
			t.Fatalf("끊은 뒤 자료를 다 읽지 못한다: %+v %v", r, err)
		}
		if out, err := restore(t, s, old.ID); err != nil {
			t.Fatalf("전 사본을 되살리지 못한다: %v", err)
		} else if b, _ := os.ReadFile(filepath.Join(out, "a")); !bytes.Equal(b, noise(1<<20, 2)) {
			t.Fatal("전 사본의 내용이 다르다")
		}
		again, err := s.Backup(ctx, engine.BackupSpec{ReadFrom: src, RecordAs: "/i_up"}, nil)
		if err != nil {
			t.Fatalf("다시 하면 되어야 한다: %v", err)
		}
		out, err := restore(t, s, again.ID)
		if err != nil {
			t.Fatal(err)
		}
		same(t, src, out, want(t))
	})
}

// flip 은 가장 큰 자료 조각의 가운데 비트 하나를 뒤집는다.
func flip(t *testing.T, repo string) string {
	t.Helper()
	big, size := "", int64(0)
	_ = filepath.WalkDir(repo, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if i, _ := d.Info(); i.Size() > size {
				big, size = p, i.Size()
			}
		}
		return nil
	})
	b, err := os.ReadFile(big)
	if err != nil {
		t.Fatal(err)
	}
	b[len(b)/2] ^= 1
	_ = os.Chmod(big, 0o600)
	if err := os.WriteFile(big, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return big
}

func TestC6FlippedBit(t *testing.T) {
	engines(t, func(t *testing.T, e engine.Engine, _ string) {
		src := t.TempDir()
		write(t, filepath.Join(src, "a"), noise(5<<20, 3))
		r, s := openNew(t, e)
		if _, err := s.Backup(ctx, engine.BackupSpec{ReadFrom: src, RecordAs: "/i_up"}, nil); err != nil {
			t.Fatal(err)
		}
		const of = 4
		round := func() (bad int, checked int64) {
			for i := range of {
				v, err := s.VerifyPart(ctx, i, of)
				if errors.Is(err, engine.ErrCorrupt) {
					bad++
				} else if err != nil {
					t.Fatal(err)
				}
				checked += v.Checked
			}
			return
		}
		all, err := s.VerifyPart(ctx, 0, 1)
		if err != nil {
			t.Fatal(err)
		}
		bad, checked := round()
		if bad != 0 || checked != all.Checked {
			t.Fatalf("한 바퀴가 전체와 다르다: 깨짐 %d, 읽음 %d, 전체 %d", bad, checked, all.Checked)
		}
		flip(t, r.Path)
		_ = s.Close()
		s = must[engine.Session](t)(e.Open(ctx, r, secrets(), engine.OpenOpts{})) // 캐시를 비우고 다시 연다
		defer s.Close()
		if bad, _ := round(); bad == 0 {
			t.Fatal("뒤집은 비트를 한 바퀴 안에 찾지 못했다")
		}
	})
}

func TestC10NoSecretsLeft(t *testing.T) {
	engines(t, func(t *testing.T, e engine.Engine, temp string) {
		src := t.TempDir()
		write(t, filepath.Join(src, "a"), noise(40<<20, 4))
		r, s := openNew(t, e)
		stop, seen := make(chan struct{}), make(chan string, 1)
		go func() { // 도는 동안 모든 프로그램의 명령줄을 본다
			for {
				select {
				case <-stop:
					close(seen)
					return
				default:
					ps, _ := filepath.Glob("/proc/[0-9]*/cmdline")
					for _, p := range ps {
						if b, _ := os.ReadFile(p); bytes.Contains(b, []byte(pass)) {
							select {
							case seen <- string(b):
							default:
							}
						}
					}
				}
			}
		}()
		snap, err := s.Backup(ctx, engine.BackupSpec{ReadFrom: src, RecordAs: "/i_up"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = restore(t, s, snap.ID)
		_, werr := e.Open(ctx, r, engine.Secrets{Password: engine.NewSecret(pass + "x")}, engine.OpenOpts{})
		if werr == nil || strings.Contains(werr.Error(), pass) {
			t.Errorf("오류 글에 암호가 있다: %v", werr)
		}
		close(stop)
		if l, ok := <-seen; ok {
			t.Errorf("명령줄에 암호가 있다: %q", l)
		}
		_ = s.Close()
		for _, dir := range []string{temp, r.Path} {
			_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
				if err == nil && d.Type().IsRegular() {
					if b, _ := os.ReadFile(p); bytes.Contains(b, []byte(pass)) {
						t.Errorf("파일에 암호가 남았다: %s", p)
					}
				}
				return nil
			})
		}
		if left, _ := os.ReadDir(temp); len(left) > 0 {
			t.Errorf("임시 설정이 남았다: %v", left)
		}
	})
	if s := secrets(); strings.Contains(strings.Join([]string{s.Password.String(), sprint(s)}, " "), pass) {
		t.Error("찍으면 암호가 보인다")
	}
}

func sprint(s engine.Secrets) string {
	b, _ := json.Marshal(s)
	return strings.Join([]string{string(b), format("%v", s), format("%+v", s), format("%#v", s), format("%s", s.Password), format("%x", s.Password), format("%q", s.Password)}, " ")
}
func format(f string, a ...any) string { return fmt.Sprintf(f, a...) }
