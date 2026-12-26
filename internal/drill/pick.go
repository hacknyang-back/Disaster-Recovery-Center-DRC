package drill

import (
	"errors"
	"slices"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
)

// Truths 는 사본마다의 원본 기록 사본이다.
func Truths(all []engine.Snapshot) map[string]string {
	out := map[string]string{}
	for _, s := range all {
		if f := s.Tags["for"]; f != "" {
			out[f] = s.ID
		}
	}
	return out
}

// PickLog 는 전체 사본에서 이어 돌릴 변경 기록 사본을 고른다. at을 정하면 그 시각을 품는 것 가운데 가장 앞의 것, 없으면 가장 새 것이다.
func PickLog(all []engine.Snapshot, base engine.Snapshot, at time.Time) (log engine.Snapshot, err error) {
	var l []engine.Snapshot
	for _, s := range all {
		if engine.Covers(s, base) {
			l = append(l, s)
		}
	}
	if len(l) == 0 {
		return log, engine.Detail(engine.ErrCorrupt, "이 전체 사본에 이어지는 변경 기록이 저장소에 없습니다")
	}
	slices.SortFunc(l, func(a, b engine.Snapshot) int { return a.Start.Compare(b.Start) })
	if !at.IsZero() {
		if i := slices.IndexFunc(l, func(s engine.Snapshot) bool { return s.Start.After(at) }); i >= 0 {
			return l[i], nil
		}
	}
	return l[len(l)-1], nil
}

// ErrTooEarly 는 부탁한 시각보다 앞에 뜬 전체 사본이 없는 것이다.
var ErrTooEarly = errors.New("그 시각보다 앞에 뜬 전체 사본이 없습니다")

// PickBase 는 그 시각으로 되돌릴 수 있는 가장 새 전체 사본이다. 전체를 뜨는 도중의 시각으로는 되돌릴 수 없으므로, 다 뜬 뒤여야 한다.
func PickBase(whole []engine.Snapshot, at time.Time) (engine.Snapshot, error) {
	for i := len(whole) - 1; i >= 0; i-- {
		if at.IsZero() || whole[i].Start.Before(at) {
			return whole[i], nil
		}
	}
	return engine.Snapshot{}, ErrTooEarly
}
