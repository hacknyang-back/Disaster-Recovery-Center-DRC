package app

import (
	"context"
	"encoding/json"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/workload"
	"path/filepath"
	"testing"
	"time"
)

func TestWindowsPreviousStoreNotGood(t *testing.T) {
	o := newOffice(t)
	src := t.TempDir()
	put(t, src, map[string]string{"a": "old"})
	r := as[core.Run](t, o.job("/api/setup", map[string]string{"folder": src, "store": filepath.Join(t.TempDir(), "one")}).Result)
	s := o.a.State()
	s.Target.Stores[0].ID = "changed"
	if !o.a.coverageOf(s)[r.Item].Good.IsZero() {
		t.Fatal("이전 디스크 사본이 현재 정상으로 표시됨")
	}
}

func TestWindowsPauseBothQueues(t *testing.T) {
	o := newOffice(t)
	control := func(action string) {
		var out any
		must(t, o.web("POST", "/api/windows/load", map[string]string{"action": action}, &out))
	}
	control("gentle")
	control("pause")
	until := o.a.windowsLoad().Until
	control("pause")
	if until.IsZero() || o.a.windowsLoad().Until != until {
		t.Fatal("pause deadline moved")
	}
	a := o.a
	signal := make(chan bool, 4)
	job := func(kind string, far bool) *Job {
		return a.enqueue(&Job{Kind: kind, far: far, do: func(ctx context.Context, _ *Job) (any, error) { signal <- workload.Get(ctx).Gentle; return nil, nil }})
	}
	remote := job("copy", true)
	if job("copy", true) != remote {
		t.Fatal("중복")
	}
	var st struct{ Jobs []Job }
	must(t, o.web("GET", "/api/state", nil, &st))
	if len(st.Jobs) != 1 || !st.Jobs[0].Start.IsZero() {
		t.Fatal("일시정지 중 시작됨")
	}
	lock := job("lock", true)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if j, e := a.Wait(ctx, lock.ID); e != nil || j.End.IsZero() {
		t.Fatal("잠금 관리까지 멈춤")
	}
	<-signal
	src := t.TempDir()
	put(t, src, map[string]string{"data": "first"})
	var j struct{ Job string }
	must(t, o.web("POST", "/api/setup", map[string]string{"folder": src, "store": filepath.Join(t.TempDir(), "repo")}, &j))
	select {
	case <-signal:
		t.Fatal("전송 시작")
	case <-time.After(150 * time.Millisecond):
	}
	control("resume")
	done, e := a.Wait(ctx, j.Job)
	must(t, e)
	if done.Error != "" || done.End.IsZero() {
		t.Fatal("일반 백업 재개 실패")
	}
	select {
	case low := <-signal:
		if !low {
			t.Fatal("저부하 설정 미반영")
		}
	case <-ctx.Done():
		t.Fatal("전송 재개 실패")
	}
	control("resume")
	o.stop()
	o.open()
	var state map[string]json.RawMessage
	must(t, o.web("GET", "/api/state", nil, &state))
	var load struct{ Gentle bool }
	must(t, json.Unmarshal(state["load"], &load))
	if !load.Gentle {
		t.Fatal("설정 유실")
	}
}

func TestProtectionDoesNotAdvanceOnOldOrPartialCopy(t *testing.T) {
	now := time.Now().UTC()
	at := now.Add(-time.Hour)
	old := now.Add(-time.Hour * 24)
	scope := core.Scope{Path: t.TempDir()}
	a := &App{o: Options{Dir: t.TempDir()}}
	s := State{Now: now, Target: core.Target{Stores: []core.Store{{ID: "o", Place: core.PlaceOffice}, {ID: "f", Place: core.PlaceFar}}, Items: []core.Item{{ID: "i", Kind: "folder", Scope: scope}}}}
	for _, r := range []*core.Run{
		{Job: "backup", Item: "i", Snapshot: "1", Store: "o", Result: core.ResOK, AsOf: old, Scope: &scope},
		{Job: "backup", Item: "i", Snapshot: "2", Store: "o", Result: core.ResOK, AsOf: at, Scope: &scope},
		{Job: "backup", Item: "i", Snapshot: "3", Store: "o", Result: core.ResPartial, AsOf: now, Scope: &scope},
		{Job: "copy", Store: "f", Result: core.ResOK, End: now, Holds: []core.SnapRef{{Item: "i", Snapshot: "1", AsOf: old}, {Item: "i", Snapshot: "3", AsOf: now}}},
		{Job: "copy", Store: "f", Result: core.ResFailed, End: now},
	} {
		a.evs = append(a.evs, core.Evidence{Run: r})
	}
	got := a.coverageOf(s)["i"]
	if !got.Good.Equal(at) || !got.Remote.Equal(old) || got.GoodID != "2" || !got.Lag || got.Last.Result != core.ResPartial {
		t.Fatal("이전 또는 누락 사본으로 보호시각이 앞당겨짐")
	}
	s.Broken = true
	if len(a.coverageOf(s)) != 0 {
		t.Fatal("기록장 손상")
	}
	if !shrunk(2<<20, 128) || shrunk(8192, 8000) {
		t.Fatal("파일 수 그대로인 크기 급감")
	}
}
