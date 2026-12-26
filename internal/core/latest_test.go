package core

import (
	"testing"
	"time"
)

// 같은 사본이 그 뒤에 실패했으면, 앞의 성공을 초록의 근거로 내세우지 않는다.
func TestProofIsNotAFailedCopy(t *testing.T) {
	w := green()
	at := t0
	add := func(snap string, asOf time.Time, res string, f FileCompare) {
		d := *w.find("d_up_s_nas").Drill
		at = at.Add(10 * time.Minute)
		d.ID, d.Start, d.End, d.From.Snapshot, d.From.AsOf, d.Result, d.Files = "x"+snap+res+at.Format("1504"), at, at.Add(time.Minute), snap, asOf, res, &f
		w.drill(d)
	}
	scope := w.t.Items[1].Scope
	bk := func(snap string) time.Time {
		at = at.Add(10 * time.Minute)
		w.run(Run{ID: "r" + snap, Item: "i_up", Job: "backup", Store: "s_nas", Start: at, End: at, AsOf: at, Snapshot: snap, Result: ResOK, Scope: &scope})
		return at
	}
	ok := FileCompare{Total: 100, HashEqual: 100}
	s2 := bk("up2")
	add("up2", s2, ResOK, ok)
	add("up2", s2, ResMismatch, FileCompare{Total: 100, HashEqual: 99, Mismatch: 1})
	w.now = at.Add(2 * time.Minute)
	s3 := bk("up3")
	add("up3", s3, ResPartial, FileCompare{Total: 100, HashEqual: 99, Changing: 1})
	add("up1", t0.Add(-4*time.Minute), ResOK, ok)
	w.now = at.Add(2 * time.Minute)
	if c := w.cell("i_up", "s_nas"); c.Proven != nil && c.Proven.Snapshot == "up2" {
		t.Fatalf("마지막 시험이 실패한 사본을 근거로 내세운다: %+v", c.Proven)
	}
}
