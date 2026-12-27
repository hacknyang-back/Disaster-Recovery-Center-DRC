package rescue

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
)

type tried int

const (
	back   tried = iota // 되살아났고 원본과 같다
	stuck               // 여기의 탈이다(디스크가 찼다, PostgreSQL이 없다). 더 해 봐도 소용없다
	broken              // 이 사본은 못 쓴다
	odd                 // 켜지지 않거나 부탁한 데까지 가지 않는다. 변경 기록의 탈일 수도, 이 컴퓨터의 탈일 수도 있다
	base                // 못 쓰는 것이 DB의 전체 사본이다. 거기에 이어지는 변경 기록을 바꿔 봐야 같다
)

// walk 는 되살아나지 않은 항목 하나를, 저장소의 다른 때의 모습에서 다시 찾는 일이다. 규칙은 셋이다.
//
//  1. 때가 아니라 **자료가 얼마나 새것인가**의 차례로 해 본다. 도둑이 새 사본을 지우고 쓰레기를 올렸으면, 바로 앞의 모습에 옛것이 보이고 그 앞에 새것이 보인다.
//  2. 받아 보기 전에 조각이 다 있는지부터 본다(whole). 훨씬 싸다.
//  3. 사본 하나를 여러 모습에서 열 수 있으면, 조각이 다 모인 **가장 이른** 모습에서 연다. 덮는 일은 그 뒤에 일어난다.
type walk struct {
	*search
	ctx  context.Context
	id   string
	in   []int // 들춰 본 자리들. 새것부터
	done map[string]bool
	stop bool
	n    int // 되살려 본 횟수
}

func (w *walk) over() bool { return w.stop || w.ctx.Err() != nil || w.down != nil || w.n >= maxTries }

func (w *walk) at(i int) *view {
	if k, had := slices.BinarySearch(w.in, i); !had {
		w.in = slices.Insert(w.in, k, i)
	}
	return w.view(w.ctx, w.times[i])
}
func (w *walk) key(i int) string     { return strings.Join(w.at(i).use[w.id], " ") }
func (w *walk) seen(i int) time.Time { return w.at(i).newest[w.id] }

// first 는 y 쪽으로 가며 ok인 것 가운데 x에 가장 가까운 자리다. x는 ok가 아니고 y는 ok다.
func first(x, y int, ok func(i int) bool) int {
	for y-x > 1 || x-y > 1 {
		if mid := (x + y) / 2; ok(mid) {
			y = mid
		} else {
			x = mid
		}
	}
	return y
}

// best 는 lo보다 새것이고 hi보다 옛것인 자료 가운데, 조각이 다 있고 아직 안 해 본 가장 새것이 보이는 자리다. 없으면 -1이다.
// lo와 hi가 비었으면 끝이 없는 것이다. from보다 새 모습은 보지 않는다.
func (w *walk) best(lo, hi time.Time, from int) int {
	under := func(i int) bool { t := w.seen(i); return !t.IsZero() && (hi.IsZero() || t.Before(hi.Add(-slack))) }
	inside := func(i int) bool {
		if i < from || !under(i) || !lo.IsZero() && !w.seen(i).After(lo.Add(slack)) {
			return false
		}
		return !w.done[w.key(i)]
	}
	// 들춰 본 두 자리 사이에 가장 새것이 바뀌는 곳을 찾는다. 위로는 hi 바로 아래까지, 지워진 곳에서는 지워지기 바로 앞까지
	l := slices.Clone(w.in)
	for k := 1; k < len(l); k++ {
		x, y := l[k-1], l[k]
		if y-x < 2 || y < from {
			continue
		}
		switch a, b := w.seen(x), w.seen(y); {
		case !under(x) && under(y) && !a.IsZero():
			first(x, y, under)
		case a.Before(b.Add(-slack)) && under(y):
			first(x, y, func(i int) bool { return !w.seen(i).Before(b.Add(-slack)) })
		}
		if w.down != nil || w.ctx.Err() != nil {
			return -1
		}
	}
	l = slices.DeleteFunc(slices.Clone(w.in), func(i int) bool { return !inside(i) })
	slices.SortStableFunc(l, func(a, b int) int { return w.seen(b).Compare(w.seen(a)) })
	// 조각이 빠진 것은 이어져 있기 쉽다. 갈수록 성큼 가며 보고, 온전한 것이 나오면 그 사이를 좁힌다
	k, no, ok := -1, -1, func(k int) bool { return w.whole(w.ctx, w.id, l[k], false) }
	for _, j := range strides(0, len(l)-1) {
		if len(l) > 0 && ok(j) {
			k = first(no, j, ok)
			break
		}
		no = j
	}
	if k < 0 { // 띄엄띄엄 온전할 수도 있다
		if k = slices.IndexFunc(l, func(i int) bool { return w.whole(w.ctx, w.id, i, false) }); k < 0 {
			return -1
		}
	}
	// 온전한 것 바로 위의 자료는 온전하지 않았다. 그 사이의 경계까지 간다
	g := l[k]
	if k, _ := slices.BinarySearch(w.in, g); k > 0 {
		t := w.seen(g)
		g = first(w.in[k-1], g, func(i int) bool { return inside(i) && !w.seen(i).Before(t) && w.whole(w.ctx, w.id, i, false) })
	}
	return g
}

// forget 은 못 쓰는 전체 사본을 빼고 다시 고르게 한다. 빈 이름이면 뺐던 것을 되돌린다.
func (w *walk) forget(main string) {
	if main == "" {
		clear(w.skip)
	} else {
		w.skip[main] = true
	}
	for _, v := range w.views {
		v.pick(w.id, w.skip)
	}
	clear(w.fine)
}

// since 는 i의 모습에서 전체 사본 main이 뜬 때다.
func (w *walk) since(i int, main string) time.Time {
	for _, x := range w.view(w.ctx, w.times[i]).ways[w.id] {
		if x.use[0] == main {
			return x.from
		}
	}
	return w.seen(i)
}

// denser 는 들춰 본 자리들의 가운데를 더 들춰 본다. 더 볼 것이 없으면 거짓이다.
func (w *walk) denser() bool {
	n := len(w.in)
	for k, l := 1, slices.Clone(w.in); k < len(l) && len(w.views) < w.limit && w.down == nil; k++ {
		if l[k]-l[k-1] > 1 {
			w.at((l[k] + l[k-1]) / 2)
		}
	}
	return len(w.in) > n
}

// clean 은 g에서 쓰는 사본의 조각이 다 모인 가장 이른 자리다. 색인은 여러 조각으로 나뉘어 올라가므로, 목록에 처음 보인 때에는 아직 모자랄 수 있다.
func (w *walk) clean(g int) int {
	k, end := w.key(g), g
	for step := 1; g+step < len(w.times); step *= 2 {
		if w.key(g+step) != k {
			end = first(g+step, end, func(i int) bool { return w.key(i) == k })
			break
		}
		end = g + step
	}
	if last := len(w.times) - 1; end < last && w.key(end+1) == k {
		if w.key(last) == k {
			end = last
		} else {
			end = first(last, end, func(i int) bool { return w.key(i) == k })
		}
	}
	ok := func(i int) bool { return w.key(i) == k && w.whole(w.ctx, w.id, i, false) }
	for step, no := 0, end; ; step = max(step*2, 1) {
		i := end - step
		if i <= g {
			return g
		}
		if ok(i) {
			return first(no, i, ok)
		}
		no = i
	}
}

// retry 는 from에서 되살아나지 않은 항목을 다시 찾는다. was는 거기서 왜 안 됐나다. 다 해 보지 못했으면 까닭을 준다.
// have는 견주지는 못했어도 다 받은 것을 이미 갖고 있는가다.
func (p *search) retry(ctx context.Context, id string, from int, was tried, have func() bool, restore func(i int) tried) (short string) {
	clear(p.fine)
	p.limit, p.down = len(p.views)+moreViews, nil
	p.who = id
	defer func() { p.who = "" }()
	w := &walk{search: p, ctx: ctx, id: id, done: map[string]bool{}}
	hurt := slices.Clone(p.d.Times) // 누가 덮거나 숨긴 때들. 새것부터
	if !p.d.Before.IsZero() && !slices.ContainsFunc(hurt, p.d.Before.Equal) {
		hurt = append(hurt, p.d.Before)
		slices.SortFunc(hurt, func(a, b time.Time) int { return b.Compare(a) })
	}
	w.in = slices.Concat(p.seenAt, strides(from, len(p.times)-1), []int{from, 0})
	for _, k := range strides(0, max(len(hurt)-1, 0)) {
		if len(hurt) > 0 {
			w.in = append(w.in, p.index(hurt[k]))
		}
	}
	slices.Sort(w.in)
	w.in = slices.Compact(w.in)

	var tops []time.Time // 해 보고 안 된 자료의 때들
	good, odds, fromKey := -1, 0, w.key(from)
	bad := map[string]bool{}                                     // 못 쓴 전체 사본들
	far := []time.Duration{0, 6 * time.Hour, 2 * 24 * time.Hour} // 켜지지 않거나 부탁한 데까지 안 가면 이만큼 앞으로
	try := func(g int) tried {
		i := w.clean(g)
		k := w.key(i)
		if w.done[k] = true; w.over() || k == "" {
			return broken
		}
		got := was
		if k != fromKey || i != from && was != odd { // 자리가 같아도 앞의 전체 사본으로 바꿨으면 안 해 본 것이다. 거기서는 방금 해 봤다. 다 받았는데 안 켜진 것은 다른 모습에서 받아도 같은 것이다
			w.n++
			got = restore(i)
		}
		switch got {
		case stuck:
			w.stop = true
		case back:
			return back
		case odd:
			if odds++; odds > len(far)+2 && good < 0 { // 앞의 전체 사본까지 다 그러면 자료의 탈이 아니기 쉽다. 큰 자료를 더 받지 않는다
				w.stop = true
			}
		}
		if got == base {
			bad[strings.Fields(k)[0]] = true
		}
		tops = append(tops, w.seen(i))
		return got
	}

	var hi time.Time
	since := 0
	jumps, spare, spares := 0, "", 0 // 덮은 흔적을 거슬러 간 횟수, 앞의 전체 사본으로 바꿔 보는 중이면 뺀 사본, 그렇게 해 본 횟수
	all, rounds := false, 0
	var planHi time.Time // 앞의 전체 사본도 안 되면 갈 곳
	planSince := 0
	var lo time.Time             // 앞의 전체 사본으로는 같은 자료가 나올 때만 해 본다
	for n := 0; !w.over(); n++ { // 새 자료부터 간다. 안 되는 까닭이 이어지면 성큼 건너뛰고, 끝에 닿으면 건너뛴 것도 해 본다
		g := w.best(lo, hi, since)
		if g < 0 {
			switch {
			case spare != "": // 앞의 전체 사본이 없거나 조각이 모자란다
				w.forget("")
				spare, lo, hi, since = "", time.Time{}, planHi, planSince
			case !hi.IsZero() && !all && rounds < 6: // 너무 멀리 뛰었다. 가장 옛것과 마지막에 안 된 것의 가운데로 간다
				var low, top time.Time
				shown := func(i int) bool { return !w.seen(i).IsZero() }
				for k := len(w.in) - 1; k > 0; k-- { // 처음 올라온 때까지 간다
					if shown(w.in[k-1]) {
						if !shown(w.in[k]) {
							first(w.in[k], w.in[k-1], shown)
						}
						break
					}
				}
				for _, i := range w.in {
					if t := w.seen(i); !t.IsZero() && (low.IsZero() || t.Before(low)) {
						low = t
					}
				}
				for _, t := range tops {
					if top.IsZero() || t.Before(top) {
						top = t
					}
				}
				if low.IsZero() || top.Sub(low) <= slack {
					all, hi, since = true, time.Time{}, 0
					continue
				}
				hi, since = low.Add(top.Sub(low)>>(rounds+1)+2*slack), 0
				if rounds++; hi.After(top) {
					hi = top
				}
			case !all && (!hi.IsZero() || since > 0):
				all, hi, since = true, time.Time{}, 0
			case !w.denser():
				all = true
				n = -1
			}
			if n < 0 {
				break
			}
			continue
		}
		i := w.clean(g)
		top, main, when := w.seen(i), strings.Fields(w.key(i))[0], p.times[i]
		got := try(g)
		if got == back {
			good = i
			break
		}
		var covers []time.Time // 그때보다 앞에 덮은 흔적들. 새것부터
		for _, t := range hurt {
			if (when.IsZero() || t.Before(when)) && p.index(t) > i {
				covers = append(covers, t)
			}
		}
		if spares++; got == base && spare != "" && spares < 4 { // 뒤의 전체 사본 여럿이 못 쓸 수도 있다. 처음 한 번은 끝까지 가 본다
			w.forget(main)
			continue
		}
		if got == base && spare != "" {
			w.forget("")
			spare, lo, hi, since = "", time.Time{}, planHi, planSince
			continue
		}
		if got == base && len(covers) == 0 { // 누가 덮은 흔적도 없이 못 쓴다. 처음부터 그랬다
			w.forget(main)
			continue
		}
		if all {
			continue
		}
		switch {
		case len(covers) > 0 && (got == base || n == 1): // 덮은 흔적이 있으면 그 바로 앞이 가장 그럴듯하다. 거짓 흔적일 수도 있어 하나는 그냥 가 본다
			hi, since = time.Time{}, p.index(covers[min(1<<jumps-1, len(covers)-1)])
			jumps++
		case got == odd && odds > len(far)+1: // 전체 사본의 경계를 조금 걸칠 수도 있다
			hi, since = top.Add(-far[len(far)-1]), 0
		case got == odd && odds > len(far): // 이 전체 사본에 이어지는 변경 기록이 다 그럴 수 있다. 그 전체 사본보다 앞으로 간다
			hi, since = w.since(i, main), 0
		case got == odd && odds > 0:
			hi, since = top.Add(-far[min(odds, len(far))-1]), 0
		case n < 4:
			hi, since = top, 0
		default:
			gap := 24 * time.Hour
			if len(p.view(ctx, p.times[i]).use[id]) > 2 {
				gap = time.Hour
			}
			hi, since = top.Add(-gap<<min(n-4, 12)), 0
		}
		if got == base { // 새 변경 기록은 앞의 전체 사본에도 이어진다. 그쪽이 성하면 자료는 그대로이니 먼저 해 본다
			w.forget(main)
			spare, planHi, planSince = main, hi, since
			lo, hi, since = top.Add(-3*slack), time.Time{}, 0
		}
	}
	miss := 0
	for step := 0; good >= 0 && !w.over(); step++ { // 건너뛴 것이 있으면, 되살린 것보다 더 새것도 해 본다
		t := w.seen(good)
		var top time.Time
		for _, x := range tops {
			if x.After(t.Add(slack)) && (top.IsZero() || x.Before(top)) {
				top = x
			}
		}
		if top.IsZero() {
			break
		}
		g := -1
		if step == 0 {
			newer := func(i int) bool { return w.seen(i).After(t.Add(slack)) }
			for k, _ := slices.BinarySearch(w.in, good); k > 0; k-- {
				if newer(w.in[k-1]) {
					g = first(w.in[k], w.in[k-1], newer)
					break
				}
			}
			if g >= 0 && w.done[w.key(g)] {
				break
			}
			for k, d := g, 1; g >= 0 && !w.whole(ctx, id, g, false); k, d = k-d, d*2 { // 막 올라온 때에는 조각이 모자랄 수 있다
				if g = k - d; g < 0 || w.key(g) != w.key(k) {
					g = -1
				}
			}
		} else if g = w.best(t, t.Add(top.Sub(t)/2), 0); g < 0 {
			g = w.best(t, top, 0)
		}
		if g < 0 {
			if step == 0 {
				continue
			}
			break
		}
		i := w.clean(g)
		if got := try(g); got == back {
			good, miss = i, 0
		} else if miss++; miss > 3 { // 바로 위도, 그 사이도 안 된다
			break
		}
	}
	if good >= 0 && len(bad) > 0 && !w.over() { // 뒤의 전체 사본 여럿이 못 써도, 더 새 변경 기록이 그 앞의 전체 사본에 이어질 수 있다
		t := w.seen(good)
		for id := range bad {
			w.forget(id)
		}
		for n := 0; n < 4 && !w.over(); n++ {
			g := w.best(t, time.Time{}, 0)
			if g < 0 {
				break
			}
			main := strings.Fields(w.key(w.clean(g)))[0]
			got := try(g)
			if got == back {
				good = g
				break
			}
			if got == base {
				w.forget(main)
			}
		}
	}
	if good < 0 && !have() && !w.stop && w.down == nil && ctx.Err() == nil { // 견줄 기록표까지 온전한 것이 없다. 자료만이라도 다 있는 것을 받는다
		l := slices.DeleteFunc(slices.Clone(w.in), func(i int) bool { return w.key(i) == "" || w.done[w.key(i)] })
		slices.SortStableFunc(l, func(a, b int) int { return w.seen(b).Compare(w.seen(a)) })
		for _, i := range l[:min(len(l), 10)] {
			if !have() && p.whole(ctx, id, i, true) {
				if got := restore(i); got == stuck {
					w.stop = true
				} else if got == back {
					good = i
				}
			}
			if w.stop {
				break
			}
		}
	}
	switch {
	case w.stop && odds > len(far)+2 && good < 0 && ctx.Err() == nil:
		return "여러 때의 사본이 모두 켜지지 않거나 부탁한 데까지 가지 않아 그만 찾았습니다. 이 컴퓨터의 PostgreSQL이나 메모리 탓일 수도 있습니다. 멀쩡하던 때를 알면 --before로 적어 보세요"
	case w.stop || ctx.Err() != nil:
		return ""
	case errors.Is(p.down, engine.ErrUnreachable):
		return "저장소에 닿지 않아 앞선 모습을 다 찾아보지 못했습니다. 연결을 확인하고 다시 해 보세요"
	case p.down != nil:
		return fmt.Sprintf("여기에서 막혀 앞선 모습을 다 찾아보지 못했습니다: %v", p.down)
	case len(p.views) >= p.limit || w.n >= maxTries || len(p.fine) >= maxFine:
		return "앞선 모습이 너무 많아 다 해 보지 못했습니다. 멀쩡하던 때를 알면 --before로 적어 보세요"
	case good < 0:
		return "저장소의 앞선 모습에서도 원본과 같은 것을 찾지 못했습니다. 멀쩡하던 때를 알면 --before로 적어 보세요"
	}
	return ""
}
