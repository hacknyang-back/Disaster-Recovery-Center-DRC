package s3

import (
	"cmp"
	"context"
	"regexp"
	"slices"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
)

// ours 는 우리가 올리는 이름이다. 올리는 열쇠를 훔친 사람은 아무 이름이나 올릴 수 있으므로, 다른 이름은 세지도 지키지도 않는다.
var ours = regexp.MustCompile(`^(?:[pqx][0-9a-zA-Z_-]*|kopia\.(?:repository|blobcfg))$`)

// Damage 는 누가 지금의 모습을 건드렸는지다. 숨긴 것과, 처음과 다른 내용으로 덮은 것만 센다.
// 숨긴 것을 노아가 같은 내용으로 다시 올린 것은 다친 것이 아니다.
type Damage struct {
	Hidden, Covered int
	Before          time.Time   // 가장 많이 건드린 무렵의 바로 앞. 저장소의 시계
	Times           []time.Time // 건드린 무렵마다 그 바로 앞. 새것부터. 쓸모없는 이름 하나를 일찍 덮어 두어 옛날로 되돌리는 장난이 있으므로 하나로 정하지 않는다
	Indexed         []time.Time // 색인이 올라온 때들. 새것부터. 저장소의 모습은 이때만 바뀐다
}

func (d Damage) Any() bool { return d.Hidden+d.Covered > 0 }

const together = time.Hour // 이보다 뜸하면 다른 무렵이다

func See(ctx context.Context, r engine.Repo, read engine.Secrets) (d Damage, err error) {
	c := New(r, read)
	defer c.Close()
	all := map[string][]Object{}
	if _, err = again(ctx, func() (int, error) {
		clear(all)
		return 0, c.Versions(ctx, "", func(o Object) error {
			if ours.MatchString(o.Name) {
				all[o.Name] = append(all[o.Name], o)
			}
			return nil
		})
	}); err != nil {
		return
	}
	for n, l := range all {
		if n[0] == 'x' {
			d.Indexed = append(d.Indexed, oldFirst(l)[0].Mod)
		}
	}
	slices.SortFunc(d.Indexed, func(a, b time.Time) int { return b.Compare(a) })
	d.Indexed = slices.CompactFunc(d.Indexed, time.Time.Equal)
	var hurt []time.Time
	for _, l := range all {
		at, hidden := broken(l)
		if at.IsZero() {
			continue
		}
		if hurt = append(hurt, at); hidden {
			d.Hidden++
		} else {
			d.Covered++
		}
	}
	slices.SortFunc(hurt, time.Time.Compare)
	most := 0
	for i := 0; i < len(hurt); {
		j := i + 1
		for j < len(hurt) && hurt[j].Sub(hurt[j-1]) <= together {
			j++
		}
		at := hurt[i].Add(-time.Millisecond)
		if d.Times = append(d.Times, at); j-i > most {
			most, d.Before = j-i, at
		}
		i = j
	}
	slices.Reverse(d.Times)
	return
}

// broken 은 조각 하나가 지금 다쳐 있으면, 마지막으로 멀쩡하던 때가 끝난 시각을 준다. 두 번 덮거나 덮고 나서 숨겨도 첫 번째 것이다.
// 목록은 새 판부터 준다. 시각이 같으면 뒤에 나온 것이 더 옛것이다.
func broken(l []Object) (at time.Time, hidden bool) {
	l = oldFirst(l)
	i := slices.IndexFunc(l, func(o Object) bool { return !o.Hidden })
	if i < 0 {
		return
	}
	for _, o := range l[i:] {
		switch {
		case !o.Hidden && o.Size == l[i].Size && o.Tag == l[i].Tag:
			at = time.Time{}
		case at.IsZero():
			at = o.Mod
		}
	}
	return at, l[len(l)-1].Hidden
}

func oldFirst(l []Object) []Object {
	l = slices.Clone(l)
	slices.Reverse(l)
	slices.SortStableFunc(l, func(a, b Object) int { return cmp.Or(a.Mod.Compare(b.Mod), b2i(a.Latest)-b2i(b.Latest)) })
	return l
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// foreign 은 남이 손댄 때 가운데 가장 늦은 것이다. 숨김 표시와, 처음과 내용이 다른 판이다. 나중에 되돌려 놓았어도 손댄 것이다.
func foreign(l []Object) (at time.Time) {
	l = oldFirst(l)
	i := slices.IndexFunc(l, func(o Object) bool { return !o.Hidden })
	for _, o := range l {
		if (o.Hidden || o.Size != l[i].Size || o.Tag != l[i].Tag) && o.Mod.After(at) {
			at = o.Mod
		}
	}
	return
}
