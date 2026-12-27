package rescue

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/drill"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/s3"
)

// 어느 때의 모습으로 여나.
//
// "공격 바로 앞"은 이름과 시각만 보고는 정할 수 없다. 올리는 열쇠를 훔친 사람은 쓸모없는 이름을 일찍 덮어 두거나, 거짓 완료 표시를 올릴 수 있고,
// 암호까지 훔친 사람은 덮거나 숨기지 않고도 사본을 지운다. 그래서 셈하지 않고 열어 본다. 저장소의 모습은 색인이 올라올 때만 바뀌므로
// 그때마다의 모습에서 항목마다 가장 새 자료가 보이는 때를 찾고, 되살아나지 않으면 되살아나는 때까지 앞으로 간다.
// 때가 아무리 많아도 갈수록 성큼성큼 가고 그 사이를 반씩 좁히므로, 쓰레기를 많이 올려 끌려다니게 할 수 없다.

// view 는 저장소를 그때로 열어 본 것이다.
type view struct {
	err    error
	ids    map[string]bool
	newest map[string]time.Time // 항목마다 되살릴 수 있는 가장 새 자료의 때
}

type search struct {
	o     Options
	marks []s3.Mark
	d     s3.Damage
	times []time.Time // 저장소의 모습이 바뀐 때. 새것부터. 맨 앞(빈 시각)은 지금이다
	doubt string      // 건드린 흔적이나 완료 표시를 다 보지 못했으면 그 까닭

	views map[int64]*view
	x     engine.Session
	all   []engine.Snapshot
	when  time.Time
}

const (
	slack    = 2 * time.Second
	maxViews = 120 // 열어 보는 횟수의 한도
	maxTries = 12  // 한 항목을 되살려 보는 횟수의 한도
)

func (p *search) close() {
	if p.x != nil {
		_ = p.x.Close()
		p.x = nil
	}
}

// open 은 그때의 모습으로 연다. 방금 연 것이면 그대로 쓴다.
func (p *search) open(ctx context.Context, at time.Time) (engine.Session, []engine.Snapshot, error) {
	if p.x != nil && p.when.Equal(at) {
		return p.x, p.all, nil
	}
	p.close()
	x, err := p.o.Engine.Open(ctx, p.o.Paper.Store.Repo(), p.o.Paper.Secrets(), engine.OpenOpts{ReadOnly: true, At: at})
	if err != nil {
		return nil, nil, err
	}
	all, err := x.List(ctx)
	if err != nil {
		_ = x.Close()
		return nil, nil, err
	}
	p.x, p.all, p.when = x, all, at
	return x, all, nil
}

var errEnough = errors.New("열어 볼 만큼 열어 봤습니다")

func (p *search) view(ctx context.Context, at time.Time) *view {
	if v, ok := p.views[at.UnixNano()]; ok {
		return v
	}
	if len(p.views) >= maxViews {
		return &view{err: errEnough}
	}
	v := &view{ids: map[string]bool{}, newest: map[string]time.Time{}}
	p.views[at.UnixNano()] = v
	_, all, err := p.open(ctx, at)
	if err != nil {
		v.err = err
		return v
	}
	truth, limit := drill.Truths(all), time.Now().Add(5*time.Minute)
	logs := map[string]time.Time{}
	for _, s := range all {
		id, kind, t := s.Tags["item"], s.Tags["kind"], s.Start
		v.ids[s.ID] = kind == engine.KindLog || truth[s.ID] != "" // 기록표가 안 보이면 없는 것과 같다
		if !core.ValidID(id) || p.o.Item != "" && p.o.Item != id || t.After(limit) {
			continue
		}
		switch {
		case kind == engine.KindLog:
			if t = s.DBAt(); t.After(logs[id]) {
				logs[id] = t
			}
		case truth[s.ID] == "" || kind != "folder" && kind != "base":
		case kind == "base" && !p.o.At.IsZero() && !s.DBAt().Before(p.o.At): // 부탁한 시각보다 뒤의 전체 사본은 쓸모없다
		default:
			if d := s.DBAt(); kind == "base" && d.After(t) {
				t = d
			}
			if t.After(v.newest[id]) {
				v.newest[id] = t
			}
		}
	}
	for id, t := range v.newest { // 변경 기록은 이어 돌릴 전체 사본이 있을 때만 쓸모가 있다
		if l, ok := logs[id]; ok {
			if l.After(t) {
				t = l
			}
			if !p.o.At.IsZero() && t.After(p.o.At) {
				t = p.o.At
			}
			v.newest[id] = t
		}
	}
	return v
}

// unmet 은 완료 표시에 "있다"고 적혔는데 v에 보이지 않고, 그보다 새것도 보이지 않는 자료다. 그 표시들의 때를 준다.
// 옛 사본은 사무실에서 정리하면 사라지는 것이 맞다. 그래서 더 새것이 보이면 세지 않는다.
func (p *search) unmet(v *view) (out []time.Time) {
	for _, m := range p.marks {
		if slices.ContainsFunc(m.Copies, func(q core.SnapRef) bool {
			t := q.AsOf
			if q.Kind != "folder" && !p.o.At.IsZero() && t.After(p.o.At) {
				t = p.o.At
			}
			return (p.o.Item == "" || p.o.Item == q.Item) && !v.ids[q.Snapshot] && v.newest[q.Item].Before(t.Add(-slack))
		}) {
			out = append(out, m.At)
		}
	}
	return
}

func newSearch(ctx context.Context, o Options) (p *search, err error) {
	p = &search{o: o, times: []time.Time{{}}, views: map[int64]*view{}}
	repo, key := o.Paper.Store.Repo(), o.Paper.Secrets()
	if !o.Before.IsZero() && repo.S3() { // 사람이 정했다
		if !o.Before.After(time.Now()) {
			p.times = []time.Time{o.Before}
		}
		return p, nil
	}
	if !repo.S3() {
		return p, nil
	}
	var e1, e2 error
	p.d, e1 = s3.See(ctx, repo, key)
	p.marks, e2 = s3.Dones(ctx, repo, key) // 앞의 것이 안 돼도 본다
	if ctx.Err() != nil {
		return p, ctx.Err()
	}
	for _, e := range []error{e1, e2} {
		if errors.Is(e, s3.ErrKey) || errors.Is(e, s3.ErrClock) {
			return p, e
		}
	}
	if e := errors.Join(e1, e2); e != nil { // 지난 판을 볼 수 없는 열쇠나 저장소일 수 있다. 지금 모습으로라도 연다
		p.doubt = "더 새 자료가 있었는지, 누가 저장소를 건드렸는지는 다 보지 못했습니다: " + e.Error()
		o.Say(p.doubt)
	}
	l := slices.Concat(p.d.Times, p.d.Indexed)
	for _, m := range p.marks {
		l = append(l, m.At)
	}
	slices.SortFunc(l, func(a, b time.Time) int { return b.Compare(a) })
	p.times = append(p.times, slices.CompactFunc(l, time.Time.Equal)...)
	return p, nil
}

// index 는 그때이거나 그보다 앞선 첫 번째 자리다.
func (p *search) index(at time.Time) int {
	for i, t := range p.times[1:] {
		if !t.After(at) {
			return i + 1
		}
	}
	return len(p.times) - 1
}

// strides 는 from에서 to까지 갈수록 성큼성큼 간 자리들이다. 양 끝이 들어간다.
func strides(from, to int) (out []int) {
	for i, step := from, 1; i < to; i, step = i+step, step*2 {
		out = append(out, i)
	}
	return append(out, to)
}

// choose 는 항목마다 어느 때의 모습을 쓸지 고른다. 멀쩡하면 모두 지금(0)이다.
func (p *search) choose(ctx context.Context) (pick map[string]int, err error) {
	pick = map[string]int{}
	now := p.view(ctx, p.times[0])
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if now.err != nil && (len(p.times) == 1 || errors.Is(now.err, engine.ErrUnreachable) || errors.Is(now.err, engine.ErrDenied)) {
		return nil, now.err
	}
	for id := range now.newest {
		pick[id] = 0
	}
	if len(p.times) == 1 {
		return pick, nil
	}
	bad := p.unmet(now)
	hunt := now.err != nil || len(now.newest) == 0 || len(bad) > 0
	var look []int
	if !hunt && slices.ContainsFunc(p.all, func(s engine.Snapshot) bool { return s.Tags["kind"] == engine.KindLog }) {
		// 변경 기록은 5분마다 가지만 표시는 한 시간에 하나다. 마지막 표시 뒤의 모습도 몇 번 열어, 있던 것이 사라지지 않았는지 본다
		end := len(p.times) - 1
		if len(p.marks) > 0 {
			end = p.index(p.marks[0].At)
		}
		for k := range 6 {
			look = append(look, 1+(end-1)*k/6)
		}
		for _, i := range look {
			for id, t := range p.view(ctx, p.times[i]).newest {
				hunt = hunt || t.After(now.newest[id].Add(slack))
			}
		}
	}
	if !hunt {
		return pick, ctx.Err()
	}
	p.o.Say("지금 모습에서 빠졌거나 열리지 않는 것이 있습니다. 자료가 온전히 보이던 때를 찾습니다")
	look = append(look, strides(0, len(p.times)-1)...)
	for _, k := range strides(0, max(len(bad)-1, 0)) {
		if len(bad) > 0 {
			look = append(look, p.index(bad[k]))
		}
	}
	for _, t := range p.d.Times[:min(len(p.d.Times), 3)] {
		look = append(look, p.index(t))
	}
	slices.Sort(look)
	look = slices.Compact(look)
	best := map[string]time.Time{}
	for _, i := range look { // 새것부터. 같으면 새 모습을 쓴다
		for id, t := range p.view(ctx, p.times[i]).newest {
			if old, ok := best[id]; !ok || t.After(old.Add(slack)) {
				best[id], pick[id] = t, i
			}
		}
	}
	for id, good := range pick { // 고른 때와 그보다 새 모습 사이에 더 나은 때가 있는지 반씩 좁힌다
		bad := -1
		for _, i := range look {
			if i < good {
				bad = i
			}
		}
		for bad >= 0 && good-bad > 1 && ctx.Err() == nil {
			mid := (good + bad) / 2
			if t := p.view(ctx, p.times[mid]).newest[id]; !t.Before(best[id].Add(-slack)) {
				good = mid
				best[id] = t
			} else {
				bad = mid
			}
		}
		pick[id] = good
	}
	return pick, ctx.Err()
}

// why 는 지금이 아닌 모습을 썼을 때 붙이는 말이다.
func (p *search) why(i int) string {
	at := p.times[i]
	if at.IsZero() {
		if p.d.Any() {
			return fmt.Sprintf("누가 저장소를 건드렸습니다(숨긴 것 %d개, 덮은 것 %d개). 사본이 보여 지금의 모습으로 열었습니다", p.d.Hidden, p.d.Covered)
		}
		return ""
	}
	if !p.o.Before.IsZero() {
		return fmt.Sprintf("저장소를 %s의 모습으로 열었습니다", core.Stamp(at))
	}
	what := "지금의 모습에서는 이 자료가 온전하지 않습니다. 누가 저장소를 건드렸을 수 있습니다"
	if p.d.Any() {
		what = fmt.Sprintf("누가 저장소를 건드렸습니다(숨긴 것 %d개, 덮은 것 %d개)", p.d.Hidden, p.d.Covered)
	}
	return fmt.Sprintf("%s. %s의 모습으로 열었습니다", what, core.Stamp(at))
}

// retry 는 from에서 되살아나지 않은 항목을 되살아나는 때까지 앞으로 가며 다시 해 본다. 되살린 것이 있으면 더 새 자료가 보이는 때도 해 본다.
// try는 되살아났으면 참이다.
func (p *search) retry(ctx context.Context, id string, from int, try func(i int) bool) {
	n, bad, good := 0, from, -1
	once := func(i int) bool {
		n++
		return try(i)
	}
	seen := func(i int) time.Time { return p.view(ctx, p.times[i]).newest[id] }
	var l []int
	for _, t := range slices.Concat([]time.Time{p.d.Before}, p.d.Times[:min(len(p.d.Times), 2)]) { // 덮은 흔적이 있으면 그 바로 앞이 가장 그럴듯하다
		if i := p.index(t); !t.IsZero() && i > from && !slices.Contains(l, i) {
			l = append(l, i)
		}
	}
	slices.Sort(l)
	for _, i := range slices.Concat(l, strides(from, len(p.times)-1)[1:]) {
		if ctx.Err() != nil || n >= maxTries {
			return
		}
		if i <= bad || seen(i).IsZero() {
			continue
		}
		if once(i) {
			good = i
			break
		}
		bad = i
	}
	for good-bad > 1 && n < maxTries && ctx.Err() == nil {
		mid := (good + bad) / 2
		if t := seen(mid); !t.After(seen(good).Add(slack)) { // 더 새 자료가 보이지 않으면 다시 받을 까닭이 없다
			if t = seen(bad + 1); !t.After(seen(good).Add(slack)) {
				return
			}
			good = mid // 자료는 같다. 되살린 것은 그대로 두고 자리만 옮긴다
			continue
		}
		if once(mid) {
			good = mid
		} else {
			bad = mid
		}
	}
}
