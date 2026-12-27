package drill

import (
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
)

// 우리 시계가 사흘 앞섰던 날 담은 변경 기록이, 그 뒤의 진짜 기록을 가로채거나 지우게 하면 안 된다.
// 줄이 다르면 DB의 고유 번호와 자리가 맞아도 이어지지 않는다.
func TestLogsByPlaceNotByClock(t *testing.T) {
	now := time.Now()
	seg := func(n int) string { return fmt.Sprintf("0000000100000000%08X", n) }
	mk := func(id, kind, line string, from, end int, at time.Time) engine.Snapshot {
		return engine.Snapshot{ID: id, RecordAs: "/i", Start: at, Tags: map[string]string{"item": "i", "system": "s", "line": line, "kind": kind, "from": seg(from),
			"end": fmt.Sprintf("%016X", end), "at": strconv.FormatInt(at.UnixMilli(), 10)}}
	}
	all := []engine.Snapshot{
		mk("base1", "base", "l1", 5, 5, now.Add(-48*time.Hour)), mk("future", "log", "l1", 5, 30, now.Add(72*time.Hour)),
		mk("base2", "base", "l1", 50, 50, now.Add(-time.Hour)), mk("real", "log", "l1", 5, 60, now.Add(-time.Minute)),
		mk("newline", "log", "l2", 5, 90, now),
		{ID: "t1", Start: now, Tags: map[string]string{"for": "base1"}}, {ID: "t2", Start: now, Tags: map[string]string{"for": "base2"}}}
	for _, base := range []engine.Snapshot{all[0], all[2]} {
		if l, err := PickLog(all, base, time.Time{}); err != nil || l.ID != "real" {
			t.Errorf("%s에 이어 돌릴 것으로 %s를 골랐다(%v)", base.ID, l.ID, err)
		}
	}
	if gone := engine.Expired(all, engine.KeepRule{Daily: 30, Weekly: 8, Monthly: 12}); slices.Contains(gone, "real") {
		t.Errorf("사고 직전까지 담긴 기록을 지우려 한다: %v", gone)
	}
	if b, err := PickBase([]engine.Snapshot{all[0], mk("ahead", "base", "l1", 6, 6, now.Add(72*time.Hour))}, time.Time{}); err != nil || b.ID != "base1" {
		t.Errorf("시계가 앞선 전체 사본을 가장 새 것으로 골랐다: %s", b.ID)
	}
}
