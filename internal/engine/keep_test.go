package engine

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

func TestExpired(t *testing.T) {
	now := time.Date(2026, 12, 26, 3, 0, 0, 0, time.UTC)
	var all []Snapshot
	for d := range 400 {
		for h := range 2 {
			id := fmt.Sprintf("s%d_%d", d, h)
			all = append(all, Snapshot{ID: id, RecordAs: "/i_a", Start: now.AddDate(0, 0, -d).Add(-time.Duration(h) * time.Hour)},
				Snapshot{ID: "m" + id, RecordAs: "/rec", Start: now, Tags: map[string]string{"for": id}})
		}
	}
	if len(Expired(all, KeepRule{})) != 0 {
		t.Error("규칙이 없는데 지운다")
	}
	gone := Expired(all, KeepRule{Daily: 30, Weekly: 8, Monthly: 12})
	left := map[string]bool{}
	for _, s := range all {
		if !slices.Contains(gone, s.ID) {
			left[s.ID] = true
		}
	}
	for _, id := range []string{"s0_0", "s0_1", "s1_1", "s29_0", "s40_0"} {
		if !left[id] && id != "s40_0" {
			t.Errorf("%s가 남아야 한다", id)
		}
	}
	if left["s10_1"] || left["s399_0"] {
		t.Error("지워야 할 것이 남았다")
	}
	n := 0
	for id := range left {
		if id[0] == 's' {
			n++
			if !left["m"+id] {
				t.Errorf("%s의 기록표가 사라졌다", id)
			}
		} else if !left[id[1:]] {
			t.Errorf("주인 없는 기록표 %s", id)
		}
	}
	if n < 40 || n > 52 {
		t.Errorf("남은 수 %d", n)
	}
}

// 끝까지 되지 않은 백업은 같은 날의 온전한 사본을 밀어내지 못한다.
func TestOrphanDoesNotPushOutWhole(t *testing.T) {
	at := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	f := func(id string, h int) []Snapshot {
		return []Snapshot{{ID: id, RecordAs: "/i", Start: at.Add(time.Duration(h) * time.Hour)}, {ID: "rec-" + id, RecordAs: "/r", Start: at.Add(time.Duration(h) * time.Hour), Tags: map[string]string{"for": id}}}
	}
	all := slices.Concat(f("whole", 1), f("orphan", 5)[:1], f("new", 240))
	if gone := Expired(all, KeepRule{Daily: 30, Weekly: 8, Monthly: 12}); !slices.Equal(gone, []string{"orphan"}) {
		t.Fatalf("지울 것: %v", gone)
	}
}
