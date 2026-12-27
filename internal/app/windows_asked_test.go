//go:build linux

package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine/kopia"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform"
)

// Windows판을 만들다가 찾은 것 가운데 리눅스에서도 생기는지 본 것이다(docs/windows/REQUESTS.md의 1, 2, 18, 22, 23).

// 23. 읽을 힘이 있을 때 한 번 담은 파일을 이제 읽지 못한다. 크기, 시각, 권한은 그대로다(묶음에서 빠졌거나 디스크가 그 자리만 못 읽을 때).
// 엔진은 열어 보지도 않고 옛 내용을 이어 담는다. 화면은 "못 읽음"인데 되살리면 옛 파일이 나왔다.
func TestUnreadableIsNotCarriedOver(t *testing.T) {
	w := newWorld(t)
	strong := []string{"-U", "--map-current-user", "--keep-caps"} // 이름 칸 안에서만 힘이 세다. 진짜 관리자가 아니다
	if err := exec.Command("/usr/bin/unshare", append(strong, "/bin/true")...).Run(); err != nil {
		t.Skip("NOT RUN: 이 컴퓨터는 보통 사용자가 이름 칸을 만들지 못하게 한다")
	}
	p := filepath.Join(w.src, "계약서.txt")
	must(t, os.Chmod(p, 0))
	eng := w.a.eng.(kopia.Engine)
	sh := filepath.Join(t.TempDir(), "kopia")
	script := []byte("#!/bin/sh\nexec /usr/bin/unshare " + strings.Join(strong, " ") + " '" + eng.Path + "' \"$@\"\n")
	must(t, os.WriteFile(sh, script, 0o700))
	sum := sha256.Sum256(script)
	can := eng
	can.Path, can.SHA256 = sh, hex.EncodeToString(sum[:])
	s, err := w.a.store("")
	must(t, err)
	sec, err := w.a.secrets(s)
	must(t, err)
	x, err := can.Open(ctx, repoOf(s), sec, engine.OpenOpts{}) // 힘이 있던 때의 사본이다
	must(t, err)
	old, err := x.Backup(ctx, engine.BackupSpec{ReadFrom: w.src, RecordAs: "/" + w.item, Tags: map[string]string{"item": w.item, "kind": "folder"}}, nil)
	_ = x.Close()
	if err != nil || old.Failed != 0 {
		t.Fatalf("힘이 있는데 담지 못했다. 이 시험은 아무것도 말해 주지 않는다: %v %+v", err, old)
	}
	h := &specEng{Engine: eng}
	w.a.eng = h
	for i := range 2 { // 처음 것은 기록장이 모르는 사본이 저장소에 있어 모두 열어 본다. 두 번째는 엔진이 지난 것을 이어 쓴다
		r := w.backup()
		if r.Result != core.ResPartial || len(r.Problems) != 1 || r.Problems[0].Code != core.ProbUnreadable || r.Problems[0].Count != 1 {
			t.Fatalf("%d: %s %+v", i, r.Result, r.Problems)
		}
		if !slices.Contains(h.last.Exclude, "계약서.txt") {
			t.Errorf("%d: 못 읽은 파일을 엔진에게 빼라고 하지 않았다: %v", i, h.last.Exclude)
		}
	}
	// 엔진이 옛 사본을 이어 쓰는 바로 그 부탁을 노아가 준 그대로 한 번 더 한다
	x, err = can.Open(ctx, repoOf(s), sec, engine.OpenOpts{})
	must(t, err)
	_, err = x.Backup(ctx, engine.BackupSpec{ReadFrom: w.src, RecordAs: "/" + w.item, Tags: map[string]string{"item": w.item, "kind": "folder"}}, nil)
	must(t, err)
	_ = x.Close()
	x, err = eng.Open(ctx, repoOf(s), sec, engine.OpenOpts{})
	must(t, err)
	for _, exclude := range [][]string{nil, h.last.Exclude} {
		b := h.last
		b.Exclude, b.Rehash = exclude, false
		q, err := x.Backup(ctx, b, nil)
		if err != nil && !errors.Is(err, engine.ErrPartial) {
			t.Fatal(err)
		}
		to := filepath.Join(t.TempDir(), "out")
		must(t, os.Mkdir(to, 0o700))
		into, err := engine.NewEmptyDir(to)
		must(t, err)
		_, err = x.Restore(ctx, q.ID, "", into, nil)
		must(t, err)
		_, err = os.Lstat(filepath.Join(to, "계약서.txt"))
		if had := err == nil; had != (exclude == nil) {
			t.Errorf("뺄 것 %v: 옛 내용이 들었나 %v", exclude, had)
		}
	}
	_ = x.Close()
	must(t, os.Chmod(p, 0o644)) // 다시 읽히면 다시 담는다
	w.backup()
	if d := w.drill(); d.Result != core.ResOK {
		t.Fatalf("%s %+v", d.Result, d.Files)
	}
}

// specEng 은 노아가 엔진에게 준 마지막 백업 부탁을 적어 둔다.
type specEng struct {
	engine.Engine
	last engine.BackupSpec
}
type specSes struct {
	engine.Session
	e *specEng
}

func (e *specEng) Open(c context.Context, r engine.Repo, s engine.Secrets, o engine.OpenOpts) (engine.Session, error) {
	x, err := e.Engine.Open(c, r, s, o)
	if err != nil {
		return nil, err
	}
	return specSes{x, e}, nil
}

func (s specSes) Backup(c context.Context, b engine.BackupSpec, p engine.Progress) (engine.Snapshot, error) {
	if b.Tags["kind"] == "folder" {
		s.e.last = b
	}
	return s.Session.Backup(c, b, p)
}

// 못 읽는 것이 너무 많으면 이름을 다 넘기지 못한다. 그때도 백업은 되고, 엔진이 모든 파일을 열어 보게 한다.
func TestTooManyUnreadable(t *testing.T) {
	few, all := leaveOut([]string{"a"})
	if len(few) != 1 || all {
		t.Fatal(few, all)
	}
	many := make([]string, 3000)
	for i := range many {
		many[i] = strings.Repeat("긴", 40)
	}
	if few, all = leaveOut(many); few != nil || !all {
		t.Fatal(len(few), all)
	}
}

// 22. 보관할 곳을 바꾼 바로 뒤의 "지금 백업"은 앞의 자리로 돌던 백업의 답을 받지 않는다.
func TestBackupRightAfterMove(t *testing.T) {
	w := newWorld(t)
	h := &hookEng{Engine: w.a.eng}
	w.a.eng = h
	var id string
	var next *Job
	h.after = func() { // 앞의 자리에 담는 도중이다
		var err error
		id, _, err = w.a.MoveOffice(ctx, filepath.Join(filepath.Dir(w.dst), "새 노아"))
		must(t, err)
		next = w.a.Backup(w.item)
		if again := w.a.Backup(w.item); again != next {
			t.Error("줄에 서 있는 같은 일을 또 넣었다")
		}
	}
	first := w.a.Backup(w.item)
	w.wait(first)
	r, ok := w.wait(next).Result.(core.Run)
	if next == first || !ok || id == "" || r.Store != id || r.Snapshot == "" {
		t.Fatalf("새 자리에 백업된 줄 알지만 앞의 자리였다: 바꾼 곳 %s, 담은 곳 %s", id, r.Store)
	}
}

type heldPlat struct {
	platform.Platform
	at    string
	exact bool
	freed int
}

func (p *heldPlat) Freeze(context.Context, string) (platform.Frozen, error) {
	return platform.Frozen{Path: p.at, Exact: p.exact, Release: func() error { p.freed++; return nil }}, nil
}

// 1. 공통의 백업은 붙잡은 자리에서 읽고, 끝나면 놓는다.
// 18. 리눅스는 붙잡지 않으므로 사본끼리 견줄 일이 없다. 붙잡은 것을 주는 날에는 원본에 다시 묻는 일을 먼저 만들어야 한다. 그때까지는 백업하지 않는다.
func TestBackupReadsWhatIsHeld(t *testing.T) {
	w := newWorld(t)
	if f, err := w.a.plat.Freeze(ctx, w.src); err != nil || f.Exact || f.Path != w.src {
		t.Fatalf("%+v %v", f, err)
	}
	held := filepath.Join(t.TempDir(), "held")
	put(t, held, map[string]string{"붙잡은 것.txt": "하나"})
	p := &heldPlat{Platform: w.a.plat, at: held}
	w.a.plat = p
	if r := w.backup(); r.Result != core.ResOK || r.Files != 1 || p.freed != 1 {
		t.Fatalf("%+v, 놓은 수 %d", r, p.freed)
	}
	p.exact = true
	if r := w.backup(); r.Result != core.ResFailed || r.Snapshot != "" || p.freed != 2 {
		t.Fatalf("붙잡은 사본끼리만 견주고 됐다고 했다: %+v", r)
	}
}

// 2. 부탁을 받는 문마다 앞에 사람을 확인하는 자리가 있다. 화면의 문에서도 열쇠를 본 다음에만 안으로 간다.
func TestDoorStandsInFront(t *testing.T) {
	w := newWorld(t)
	var seen []string
	d := porch{inside: func(api http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			seen = append(seen, r.URL.Path)
			http.Error(rw, "누구인지 모릅니다", http.StatusForbidden)
		})
	}}
	own, pages := w.a.doors(d, &webUI{addr: "127.0.0.1:1"})
	for i, h := range []http.Handler{own, pages} {
		r := httptest.NewRequest("GET", "http://127.0.0.1:1/api/state", nil)
		rw := httptest.NewRecorder()
		h.ServeHTTP(rw, r)
		if rw.Code < 400 {
			t.Errorf("%d번째 문이 그냥 열렸다: %d", i, rw.Code)
		}
	}
	if len(seen) != 1 { // 화면의 문은 열쇠가 없어 그 앞에서 막힌다
		t.Fatal(seen)
	}
}
