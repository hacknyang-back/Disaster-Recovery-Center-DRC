package app

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
)

// 세 번째 "거짓 초록" 점검이 찾아낸 길들이다. 앞의 두 번과 달리, 앞에서 고친 자리의 바로 옆에서 많이 나왔다.

// 폴더 안의 파일 하나를 못 읽으면 엔진이 폴더 이름 뒤에 " (1 errors)"를 붙였고, 우리는 그것을 위험한 이름으로 보고 사본 전체를 되살리지 않았다.
func TestUnreadableInsideFolder(t *testing.T) {
	w := newWorld(t)
	w.backup()
	must(t, os.Chmod(filepath.Join(w.src, "견적/1월.csv"), 0))
	r := w.backup()
	if r.Result != core.ResPartial {
		t.Fatalf("백업: %+v", r)
	}
	if d := w.drill(); d.Result != core.ResPartial {
		t.Fatalf("되살려 보기: %s %+v", d.Result, d.Problems)
	}
	for _, sub := range []string{"", "주문.txt", "견적"} {
		if j := w.wait(w.a.Restore(w.item, "", r.Snapshot, sub, t.TempDir())); j.Error != "" {
			t.Errorf("%q를 되살리지 못한다: %s", sub, j.Error)
		}
	}
	for _, x := range w.rescue() {
		if b, err := os.ReadFile(filepath.Join(x.Path, "주문.txt")); err != nil || len(b) == 0 || x.OK {
			t.Errorf("종이로 되살리기: %v %v %s", x.OK, err, x.Text)
		}
	}
}

// 상태 폴더를 옛것으로 되돌린 뒤 저절로 도는 시험이, 저장소의 더 새 사본 대신 우리가 아는 옛 사본을 골라 초록으로 만들었다.
func TestOldStateThenPlan(t *testing.T) {
	w := newWorld(t)
	w.backup()
	w.drill()
	w.stop()
	old := w.dir + "-옛것"
	copyDir(t, w.dir, old)
	w.open()
	put(t, w.src, map[string]string{"b.txt": strings.Repeat("둘째\n", 3000)})
	at := time.Now()
	w.backup()
	breakNew(t, w.dst, at)
	w.drill()
	w.is(core.Fail, "")
	w.stop()
	must(t, os.RemoveAll(w.dir))
	must(t, os.Rename(old, w.dir))
	w.open()
	w.wait(w.a.ReadPart(w.office()))
	w.now = w.now.Add(2 * time.Hour)
	w.a.plan()
	w.settle()
	w.is(core.Fail, "")
}

// 백업하는 동안 바뀐 파일을 그 뒤에 시각이 바뀌지 않게 또 쓰면, 다음 백업이 옛 내용을 담고도 문제없다고 했다.
func TestChangedDuringThenSilently(t *testing.T) {
	w := newWorld(t)
	w.backup()
	p := filepath.Join(w.src, "주문.txt")
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	must(t, err)
	defer f.Close()
	m, err := syscall.Mmap(int(f.Fd()), 0, 4096, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	must(t, err)
	defer syscall.Munmap(m)
	w.now = time.Now()
	done := make(chan bool, 1)
	go func() {
		for range 100000 {
			w.a.mu.Lock()
			hit := len(w.a.jobs) > 0 && strings.HasPrefix(w.a.jobs[0].Step, "저장합니다")
			w.a.mu.Unlock()
			if hit {
				m[0] = 'A'
				done <- true
				return
			}
			time.Sleep(200 * time.Microsecond)
		}
		done <- false
	}()
	if r := w.backup(); !<-done || r.Result != core.ResPartial {
		t.Fatalf("도중에 바뀐 것을 모른다: %+v", r)
	}
	m[0] = 'B'
	w.now = time.Now()
	r := w.backup()
	j := w.wait(w.a.Restore(w.item, "", r.Snapshot, "주문.txt", t.TempDir()))
	b, err := os.ReadFile(filepath.Join(j.Result.(Restored).Path, "주문.txt"))
	if err != nil || b[0] != 'B' {
		t.Fatalf("사본에 옛 내용이 들어 있다: %v %q", err, b[:1])
	}
	if d := w.drillOf(r.Snapshot); d.Result != core.ResOK {
		t.Fatalf("되살려 보기: %s %+v", d.Result, d.Files)
	}
}

// 기록장을 새로 시작한 뒤의 첫 백업이 조용히 바뀐 파일의 옛 내용을 담았다.
func TestQuietChangeAfterReset(t *testing.T) {
	w := newWorld(t)
	w.backup()
	w.stop()
	led := filepath.Join(w.dir, "ledger.jsonl")
	b, err := os.ReadFile(led)
	must(t, err)
	must(t, os.WriteFile(led, bytes.Replace(b, []byte(`"backup"`), []byte(`"backuq"`), 1), 0o600))
	p := filepath.Join(w.src, "주문.txt")
	want := strings.Repeat("취소 한 줄\n", 5000)
	quiet(t, p, want)
	w.open()
	_, err = w.a.ResetRecords()
	must(t, err)
	r := w.backup()
	j := w.wait(w.a.Restore(w.item, "", r.Snapshot, "주문.txt", t.TempDir()))
	if got, _ := os.ReadFile(filepath.Join(j.Result.(Restored).Path, "주문.txt")); string(got) != want {
		t.Fatal("사본에 옛 내용이 들어 있다")
	}
}

// 보관할 곳을 새로 만들었더니 "깨졌으니 새 폴더로 바꾸라"고 나왔다. 비어 있을 뿐이다. 바로 백업해야 한다.
func TestMoveBacksUpAtOnce(t *testing.T) {
	w := newWorld(t)
	w.backup()
	w.drill()
	_, err := w.a.MoveOffice(ctx, filepath.Join(filepath.Dir(w.dst), "새 디스크"))
	must(t, err)
	w.a.plan()
	w.settle()
	if c := w.cell(); c.State == core.Fail || c.Newest == nil {
		t.Fatalf("새 곳에 백업하지 않는다: %+v", c)
	}
	w.now = w.now.Add(2 * time.Minute)
	w.a.plan()
	w.settle()
	w.is(core.Proven, "")
}

// 파일 하나를 못 읽게 된 뒤로는, 그 파일이 든 마지막 사본이 두 달 뒤에 지워졌다.
func TestLastGoodCopyIsKept(t *testing.T) {
	w := newWorld(t)
	good := w.backup()
	w.drill()
	must(t, os.Chmod(filepath.Join(w.src, "계약서.txt"), 0))
	w.backup()
	w.drill()
	bad := w.backup()
	var all []engine.Snapshot
	for i := range 400 {
		id := fmt.Sprintf("bad%d", i)
		if i == 0 {
			id = good.Snapshot
		}
		all = append(all, engine.Snapshot{ID: id, RecordAs: "/" + w.item, Start: time.Date(2026, 3, 10, 0, 0, 0, 0, time.UTC).AddDate(0, 0, i), Tags: map[string]string{"kind": "folder", "item": w.item}})
	}
	k, ok := w.a.keep(bad, all)
	if gone := engine.Expired(all, k); !ok || len(gone) == 0 || slices.Contains(gone, good.Snapshot) {
		t.Fatalf("ok=%v 지울 것 %d개, 모두 같았던 마지막 사본을 지움=%v", ok, len(gone), slices.Contains(gone, good.Snapshot))
	}
}

// 한 항목의 시험이 비교까지 가지 못하고 깨지면 다른 항목의 정리까지 멈췄다.
func TestCorruptItemDoesNotStopOthers(t *testing.T) {
	w := newWorld(t)
	w.backup()
	breakNew(t, w.dst, time.Time{})
	w.drill()
	w.is(core.Fail, "")
	if _, ok := w.a.keep(core.Run{Item: "i_other"}, nil); !ok {
		t.Fatal("다른 항목의 정리가 멈췄다")
	}
}

// 범위를 바꾸기 전의 사본만 있는 디스크로 바꿔 꽂으면 한 시간마다 끝없이 되살려 봤다.
func TestNoEndlessDrills(t *testing.T) {
	w := newWorld(t)
	w.backup()
	other := w.dst + "-다른 디스크"
	copyDir(t, w.dst, other)
	it, _ := w.a.item(w.item)
	it.Scope.Exclude = []string{"로그"}
	must(t, w.a.SetItem(w.item, "", it.Scope, it.Goal, core.Schedule{Full: "manual"}))
	w.backup()
	w.drill()
	must(t, os.Rename(w.dst, w.dst+"-빼 둔 것"))
	must(t, os.Rename(other, w.dst))
	w.wait(w.a.ReadPart(w.office()))
	count := func() (n int) {
		for _, e := range w.a.Evidence() {
			if e.Drill != nil {
				n++
			}
		}
		return
	}
	n := count()
	for range 5 {
		w.now = w.now.Add(61 * time.Minute)
		w.a.plan()
		w.settle()
	}
	if got := count() - n; got > 1 {
		t.Fatalf("다섯 시간에 %d번 되살려 봤다", got)
	}
}

// 못 읽던 파일을 다시 읽게 됐는데 석 달 동안 노란색이었다.
func TestPartialHeals(t *testing.T) {
	w := newWorld(t)
	p := filepath.Join(w.src, "계약서.txt")
	must(t, os.Chmod(p, 0))
	w.backup()
	w.drill()
	w.is(core.Partial, "")
	must(t, os.Chmod(p, 0o644))
	w.now = w.now.Add(24 * time.Hour)
	for range 2 { // 실제로는 15초마다 본다. 한 번은 백업, 그다음은 되살려 보기다
		w.a.plan()
		w.settle()
		w.now = w.now.Add(time.Minute)
	}
	w.is(core.Proven, "")
}

func TestReservedName(t *testing.T) {
	w := newWorld(t)
	if _, err := w.a.AddFolder("/drc", ""); err == nil {
		t.Fatal("되살려 볼 수 없는 폴더를 받아 준다")
	}
}
