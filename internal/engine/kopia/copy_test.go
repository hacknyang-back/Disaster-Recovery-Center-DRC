//go:build linux

package kopia

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/s3"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/s3/s3test"
)

const far = "noah/t1/"

type place struct {
	*testing.T
	e        Engine
	dir, src string
	office   engine.Repo
	sec      engine.Secrets
	srv      *s3test.Server
	lim      engine.Limits
}

func newPlace(t *testing.T) *place {
	t.Helper()
	bin := os.Getenv("DRC_TEST_KOPIA")
	if bin == "" {
		t.Skip("NOT RUN: DRC_TEST_KOPIA에 엔진의 경로를 적어야 한다")
	}
	d := t.TempDir()
	p := &place{T: t, dir: d, src: filepath.Join(d, "src"), srv: s3test.New(t, 30, far), e: Engine{Path: bin, TempDir: filepath.Join(d, "tmp")}, sec: engine.Secrets{Password: engine.NewSecret("시험암호1234")}}
	p.office = engine.Repo{Path: filepath.Join(d, "repo")}
	p.lim.Seen = filepath.Join(d, "seen.json")
	for _, x := range []string{p.src, p.e.TempDir} {
		if err := os.MkdirAll(x, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.e.Create(t.Context(), p.office, p.sec); err != nil {
		t.Fatal(err)
	}
	return p
}

func (p *place) write(name string, n int) {
	p.Helper()
	b := make([]byte, n)
	_, _ = rand.Read(b)
	if err := os.WriteFile(filepath.Join(p.src, name), b, 0o600); err != nil {
		p.Fatal(err)
	}
}

func (p *place) backup(kind string) (s engine.Snapshot, w [2]time.Time) {
	p.Helper()
	x, err := p.e.Open(p.Context(), p.office, p.sec, engine.OpenOpts{})
	if err != nil {
		p.Fatal(err)
	}
	defer x.Close()
	w[0] = time.Now()
	if s, err = x.Backup(p.Context(), engine.BackupSpec{ReadFrom: p.src, RecordAs: "/i1/" + kind, Tags: map[string]string{"item": "i1", "kind": kind}}, nil); err != nil {
		p.Fatal(err)
	}
	w[1] = time.Now()
	return
}

func (p *place) copy(ctx context.Context, pr engine.Progress) (engine.CopyStats, error) {
	p.Helper()
	x, err := p.e.Open(p.Context(), p.office, p.sec, engine.OpenOpts{ReadOnly: true})
	if err != nil {
		p.Fatal(err)
	}
	defer x.Close()
	return x.CopyTo(ctx, p.srv.Repo(far), p.srv.Up.Secrets(""), p.lim, pr)
}

// open 은 읽기 열쇠와 자료 암호만으로 다른 장소를 연다.
func (p *place) open(at time.Time) (engine.Session, []engine.Snapshot, error) {
	p.Helper()
	sec := p.srv.Read.Secrets("시험암호1234")
	x, err := p.e.Open(p.Context(), p.srv.Repo(far), sec, engine.OpenOpts{ReadOnly: true, At: at, CacheDir: filepath.Join(p.TempDir(), "c")})
	if err != nil {
		return nil, nil, err
	}
	p.Cleanup(func() { _ = x.Close() })
	l, err := x.List(p.Context())
	return x, l, err
}

func (p *place) same(x engine.Session, id string) {
	p.Helper()
	d, err := engine.NewEmptyDir(filepath.Join(p.TempDir(), "back"))
	if err != nil {
		p.Fatal(err)
	}
	if _, err := x.Restore(p.Context(), id, "", d, nil); err != nil {
		p.Fatal(err)
	}
	ents, _ := os.ReadDir(p.src)
	for _, e := range ents {
		a, _ := os.ReadFile(filepath.Join(p.src, e.Name()))
		b, err := os.ReadFile(filepath.Join(d.Path(), e.Name()))
		if err != nil || string(a) != string(b) {
			p.Fatalf("%s가 다르다: %v", e.Name(), err)
		}
	}
}

func TestCopyAndRewind(t *testing.T) {
	p := newPlace(t)
	p.write("a", 3<<20)
	s1, _ := p.backup("folder")
	st, err := p.copy(t.Context(), nil)
	if err != nil || st.Blobs == 0 || len(st.Heads) != 2 {
		t.Fatalf("%+v %v", st, err)
	}
	x, l, err := p.open(time.Time{})
	if err != nil || len(l) != 1 || l[0].ID != s1.ID {
		t.Fatalf("%+v %v", l, err)
	}
	p.same(x, s1.ID)
	if st, err = p.copy(t.Context(), nil); err != nil || st.Blobs != 0 {
		t.Fatalf("새 것이 없는데 또 올렸다: %+v %v", st, err)
	}
	time.Sleep(1100 * time.Millisecond)
	before := time.Now().UTC()
	time.Sleep(1100 * time.Millisecond)

	// 올리는 열쇠와 정리 열쇠를 훔친 사람이 모두 덮고 모두 숨긴다
	rd := s3.New(p.srv.Repo(far), p.srv.Read.Secrets(""))
	defer rd.Close()
	var names []string
	if err := rd.List(t.Context(), "", func(o s3.Object) error { names = append(names, o.Name); return nil }); err != nil {
		t.Fatal(err)
	}
	for i, n := range names {
		path := "/" + p.srv.Bucket + "/" + far + n
		if i%2 == 0 {
			p.srv.Raw(p.srv.Up, "PUT", path, "", nil, "쓰레기")
		} else {
			p.srv.Raw(p.srv.Clean, "DELETE", path, "", nil, "")
		}
	}
	if _, l, err := p.open(time.Time{}); err == nil && len(l) > 0 {
		t.Fatalf("건드린 뒤에도 그냥 열린다. 시험이 공격을 흉내 내지 못했다: %+v", l)
	}
	x, l, err = p.open(before)
	if err != nil || len(l) != 1 {
		t.Fatalf("공격 전으로 열지 못했다: %+v %v", l, err)
	}
	p.same(x, s1.ID)
	// 이 상태에서 복사가 돌면, 덮인 것을 알아채고 멈춘다. 다시 덮지 않는다
	if _, err := p.copy(t.Context(), nil); err == nil {
		t.Fatal("덮인 저장소에 그대로 복사했다")
	} else {
		t.Log(err)
	}
}

// 도중에 끊긴 복사는 이어지고, 끊긴 채로도 다른 장소가 거짓말을 하지 않는다.
func TestCopyResumes(t *testing.T) {
	p := newPlace(t)
	p.write("a", 1<<20)
	s1, _ := p.backup("folder")
	if _, err := p.copy(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	for i := range 6 {
		p.write(fmt.Sprint("b", i), 25<<20)
	}
	s2, _ := p.backup("folder")
	ctx, cancel := context.WithCancel(t.Context())
	st, err := p.copy(ctx, func(done, total int64) {
		if done > 0 {
			cancel()
		}
	})
	if !errors.Is(err, context.Canceled) || st.Blobs == 0 {
		t.Fatalf("%+v %v", st, err)
	}
	x, l, err := p.open(time.Time{})
	if err != nil || len(l) != 1 || l[0].ID != s1.ID {
		t.Fatalf("끊긴 뒤의 목록: %+v %v", l, err)
	}
	_ = x
	st2, err := p.copy(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("끊기기 전 %d개, 이어서 %d개", st.Blobs, st2.Blobs)
	x, l, err = p.open(time.Time{})
	if err != nil || len(l) != 2 {
		t.Fatalf("%+v %v", l, err)
	}
	p.same(x, s2.ID)
}

// 사무실 저장소의 조각이 망가지면 그것을 다른 장소로 보내지 않는다.
func TestCopyStopsOnBrokenSource(t *testing.T) {
	p := newPlace(t)
	p.write("a", 1<<20)
	p.backup("folder")
	if _, err := p.copy(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	l, _ := filepath.Glob(filepath.Join(p.office.Path, "p", "*", "*.f"))
	b, err := os.ReadFile(l[0])
	if err != nil {
		t.Fatal(err)
	}
	for i := range b {
		b[i] ^= 0x5a
	}
	_ = os.Chmod(l[0], 0o600)
	if err := os.WriteFile(l[0], b, 0o600); err != nil { // 크기는 그대로다
		t.Fatal(err)
	}
	if _, err := p.copy(t.Context(), nil); !errors.Is(err, engine.ErrSource) {
		t.Fatalf("망가진 조각을 알아채지 못했다: %v", err)
	}
	if err := os.RemoveAll(p.office.Path); err != nil {
		t.Fatal(err)
	}
	x := &session{repo: p.office}
	if _, err := x.CopyTo(t.Context(), p.srv.Repo(far), p.srv.Up.Secrets(""), p.lim, nil); !errors.Is(err, engine.ErrSourceMissing) {
		t.Fatalf("없는 저장소: %v", err)
	}
}

// 큰 복사가 도는 중에 생긴 변경 기록이 먼저 간다.
func TestLogsGoFirst(t *testing.T) {
	p := newPlace(t)
	p.write("a", 1<<20)
	p.backup("folder")
	if _, err := p.copy(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	for i := range 8 {
		p.write(fmt.Sprint("big", i), 25<<20)
	}
	p.backup("folder")
	p.lim.UploadBytesPerSec = 60 << 20
	var times [][2]time.Time
	p.lim.Urgent = func() [][2]time.Time { return times }
	var logID string
	n := 0
	x, err := p.e.Open(t.Context(), p.office, p.sec, engine.OpenOpts{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	seen := int64(-1)
	st, err := x.CopyTo(t.Context(), p.srv.Repo(far), p.srv.Up.Secrets(""), p.lim, func(done, total int64) {
		if n++; n == 1 {
			big := p.src
			p.src = filepath.Join(p.dir, "log")
			_ = os.Mkdir(p.src, 0o700)
			p.write("wal", 100<<10)
			s, w := p.backup("log")
			p.src, logID, times = big, s.ID, append(times, w)
		} else if seen < 0 {
			if _, l, err := p.open(time.Time{}); err == nil {
				for _, s := range l {
					if s.ID == logID {
						seen = done
					}
				}
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("변경 기록이 보인 때: 전체 %d 가운데 %d를 올렸을 때", st.Bytes, seen)
	if seen < 0 || seen > st.Bytes*3/4 {
		t.Fatal("변경 기록이 큰 복사를 기다렸다")
	}
}

// 다른 저장소의 자리에는 섞어 넣지 않는다.
func TestCopyRefusesAnotherRepo(t *testing.T) {
	p := newPlace(t)
	p.write("a", 1000)
	p.backup("folder")
	if _, err := p.copy(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	p.office.Path = filepath.Join(p.dir, "repo2")
	p.lim.Seen = ""
	if err := p.e.Create(t.Context(), p.office, p.sec); err != nil {
		t.Fatal(err)
	}
	p.backup("folder")
	if _, err := p.copy(t.Context(), nil); !errors.Is(err, engine.ErrConflict) || !strings.Contains(err.Error(), "kopia.repository") {
		t.Fatalf("다른 저장소를 섞었다: %v", err)
	}
}

// 엔진은 색인이 쌓이면 시대를 넘기고, 그 표시(xe1, xe2)를 저장소 맨 위에 둔다. 표시가 안 가면 다른 장소에서는 그 뒤의 사본이 통째로 안 보인다.
// 시대는 하루가 지나야 넘어가므로 표시만 흉내 낸다. 엔진은 이름만 본다.
func TestCopyCrossesEpochs(t *testing.T) {
	p := newPlace(t)
	p.write("a", 1000)
	p.backup("folder")
	if _, err := p.copy(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"xe1", "xe2", "xe3"} {
		if err := os.WriteFile(filepath.Join(p.office.Path, n+".f"), []byte("표시"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p.write("b", 1000)
	s, _ := p.backup("folder")
	if _, err := p.copy(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	x, l, err := p.open(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range l {
		if q.ID == s.ID {
			p.same(x, s.ID)
			return
		}
	}
	t.Fatalf("시대가 바뀐 뒤의 사본이 다른 장소에 보이지 않는다: %d개만 보인다", len(l))
}

// 견줄 목록에는 사무실에서 정리한 조각도 남는다. 그래야 다른 장소에 있는 것 가운데 우리가 올리지 않은 것을 안다.
func TestSeenListRemembersWhatWePruned(t *testing.T) {
	p := newPlace(t)
	p.write("a", 1000)
	p.backup("folder")
	if _, err := p.copy(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p.lim.Seen)
	x, err := p.e.Open(t.Context(), p.office, p.sec, engine.OpenOpts{})
	if err != nil {
		t.Fatal(err)
	}
	p.write("a", 2000)
	p.backup("folder")
	l, _ := x.List(t.Context())
	for _, s := range l[:1] {
		if _, err := x.(*session).run(t.Context(), "snapshot", "delete", s.ID, "--delete"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := x.(*session).run(t.Context(), "maintenance", "run", "--full", "--safety=none"); err != nil {
		t.Fatal(err)
	}
	_ = x.Close()
	if _, err := p.copy(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	known, err := engine.Sent(p.lim.Seen)
	if err != nil {
		t.Fatal(err)
	}
	c := s3.New(p.srv.Repo(far), p.srv.Read.Secrets(""))
	defer c.Close()
	if err := c.List(t.Context(), "", func(o s3.Object) error {
		if !known[o.Name] {
			t.Errorf("우리가 올린 %s가 목록에 없다", o.Name)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(b) == 0 {
		t.Fatal("목록이 비었다")
	}
}

// 사람이 저장소 맨 위에 둔 파일 때문에 복사가 멈추지 않는다. 이름이 바뀐 조각은 맨 위에 있어도 멈춘다.
func TestStrayFilesAtTheTop(t *testing.T) {
	p := newPlace(t)
	p.write("a", 1000)
	p.backup("folder")
	for _, n := range []string{"password.txt", "x메모", ".DS_Store"} {
		if err := os.WriteFile(filepath.Join(p.office.Path, n), []byte("사람의 것"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := p.copy(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.office.Path, "xe1.f.locked"), []byte("잠김"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := p.copy(t.Context(), nil); !errors.Is(err, engine.ErrSource) {
		t.Fatalf("이름이 바뀐 조각을 모른다: %v", err)
	}
}
