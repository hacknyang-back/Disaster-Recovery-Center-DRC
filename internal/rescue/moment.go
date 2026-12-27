package rescue

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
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
	use    map[string][]string  // 그것을 되살릴 때 쓰는 사본들
}

type search struct {
	o     Options
	marks []s3.Mark
	d     s3.Damage
	times []time.Time // 저장소의 모습이 바뀐 때. 새것부터. 맨 앞(빈 시각)은 지금이다
	doubt string      // 건드린 흔적이나 완료 표시를 다 보지 못했으면 그 까닭

	views map[int64]*view
	limit int
	lax   bool         // 원본 기록표가 안 보여도 괜찮다고 본다
	down  error        // 줄이 끊겨 더 볼 수 없다
	fine  map[int]bool // 그 자리에서 조각이 빠짐없이 있는지 본 결과
	x     engine.Session
	all   []engine.Snapshot
	when  time.Time
}

const (
	slack     = 2 * time.Second
	maxViews  = 120 // 고를 때 열어 보는 횟수의 한도
	moreViews = 60  // 되살아나지 않은 항목마다 더 열어 볼 수 있는 횟수
	maxFine   = 60  // 조각이 다 있는지 보는 횟수의 한도
	maxTries  = 12  // 한 항목을 되살려 보는 횟수의 한도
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
	for try := 1; ; try++ {
		x, all, err := p.enter(ctx, at)
		if err == nil {
			p.x, p.all, p.when = x, all, at
			return x, all, nil
		}
		if !errors.Is(err, engine.ErrUnreachable) || try >= 3 || !wait(ctx, try) {
			return nil, nil, err
		}
	}
}

// wait 는 끊긴 줄이 돌아오기를 기다린다. 그만두라고 했으면 거짓이다.
func wait(ctx context.Context, try int) bool {
	select {
	case <-time.After(time.Duration(try) * 5 * time.Second):
		return true
	case <-ctx.Done():
		return false
	}
}

func (p *search) enter(ctx context.Context, at time.Time) (engine.Session, []engine.Snapshot, error) {
	x, err := p.o.Engine.Open(ctx, p.o.Paper.Store.Repo(), p.o.Paper.Secrets(), engine.OpenOpts{ReadOnly: true, At: at})
	if err != nil {
		return nil, nil, err
	}
	all, err := x.List(ctx)
	if err != nil {
		_ = x.Close()
		return nil, nil, err
	}
	return x, all, nil
}

var errEnough = errors.New("열어 볼 만큼 열어 봤습니다")

func (p *search) view(ctx context.Context, at time.Time) *view {
	if v, ok := p.views[at.UnixNano()]; ok {
		return v
	}
	if len(p.views) >= max(p.limit, maxViews) {
		return &view{err: errEnough}
	}
	v := &view{ids: map[string]bool{}, newest: map[string]time.Time{}, use: map[string][]string{}}
	p.views[at.UnixNano()] = v
	_, all, err := p.open(ctx, at)
	if err != nil {
		if v.err = err; errors.Is(err, engine.ErrUnreachable) { // 줄이 돌아오면 다시 본다
			delete(p.views, at.UnixNano())
		}
		return v
	}
	truth, limit := drill.Truths(all), time.Now().Add(5*time.Minute)
	full := map[string]engine.Snapshot{} // pass가 고르는 것과 같다
	for _, s := range all {
		id, kind := s.Tags["item"], s.Tags["kind"]
		v.ids[s.ID] = kind == engine.KindLog || truth[s.ID] != "" // 기록표가 안 보이면 없는 것과 같다
		if !core.ValidID(id) || p.o.Item != "" && p.o.Item != id || s.Start.After(limit) || truth[s.ID] == "" || kind != "folder" && kind != "base" {
			continue
		}
		if kind == "base" && !p.o.At.IsZero() && !s.DBAt().Before(p.o.At) { // 부탁한 시각보다 뒤의 전체 사본은 쓸모없다
			continue
		}
		if old, ok := full[id]; !ok || !s.Start.Before(old.Start) {
			full[id] = s
		}
	}
	for id, s := range full {
		t, use := s.Start, []string{s.ID, truth[s.ID]}
		if s.Tags["kind"] == "base" {
			log, err := drill.PickLog(all, s, p.o.At) // 이 전체 사본에 이어지는 변경 기록만 쓸모가 있다. 이어지지 않는 것까지 세면, 전체 사본만 지운 것을 모른다
			if err != nil {
				continue
			}
			use = append(use, log.ID)
			for _, d := range []time.Time{s.DBAt(), log.DBAt()} {
				if d.After(t) {
					t = d
				}
			}
			if !p.o.At.IsZero() && t.After(p.o.At) {
				t = p.o.At
			}
		}
		v.newest[id], v.use[id] = t, use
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
	p = &search{o: o, times: []time.Time{{}}, views: map[int64]*view{}, fine: map[int]bool{}}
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
	// 있던 것이 엔진으로 지워졌으면, 지금 보이는 가장 새 자료가 올라온 바로 뒤의 어느 때에는 더 새것이 보인다. 그때부터 요즘 쪽으로 갈수록 성큼성큼 가며 본다.
	// 변경 기록은 5분마다 가지만 표시는 한 시간에 하나라, DB는 표시가 멀쩡해도 본다. 자리가 아니라 시각으로 가므로 쓰레기를 많이 올려도 끌려다니지 않는다
	var look []int
	logs := map[string]bool{}
	for _, s := range p.all {
		logs[s.Tags["item"]] = logs[s.Tags["item"]] || s.Tags["kind"] == engine.KindLog
	}
	for id, t := range now.newest {
		if !hunt && !logs[id] {
			continue
		}
		for step := time.Duration(0); ; step = max(step*2, 5*time.Minute) {
			look = append(look, p.index(t.Add(step)))
			if t.Add(step).After(p.times[1]) {
				break
			}
		}
	}
	slices.Sort(look)
	look = slices.Compact(look)
	for _, i := range look {
		for id, t := range p.view(ctx, p.times[i]).newest {
			hunt = hunt || t.After(now.newest[id].Add(slack))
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

// whole 은 그 자리에서 되살릴 조각이 빠짐없이 있는지다. 받지 않고 색인과 폴더 목록만 보므로 되살려 보는 것보다 훨씬 싸다.
// 덮인 조각의 내용까지는 모른다.
func (p *search) whole(ctx context.Context, id string, i int) bool {
	if ok, had := p.fine[i]; had {
		return ok
	}
	v := p.view(ctx, p.times[i])
	if v.newest[id].IsZero() || len(p.fine) >= maxFine {
		return false
	}
	need := v.use[id]
	if p.lax { // 둘째가 원본 기록표다
		need = slices.Delete(slices.Clone(need), 1, 2)
	}
	x, _, err := p.open(ctx, p.times[i])
	for try := 1; err == nil; try++ {
		if err = x.Whole(ctx, need); errors.Is(err, engine.ErrUnreachable) && try < 3 && wait(ctx, try) {
			err = nil
			continue
		}
		break
	}
	if errors.Is(err, engine.ErrUnreachable) || ctx.Err() != nil {
		p.down = err
		return false
	}
	p.fine[i] = err == nil
	return err == nil
}

type tried int

const (
	broken tried = iota // 그 모습이 다쳤다
	back                // 되살아났다
	stuck               // 여기의 탈이다(디스크가 찼다, PostgreSQL이 없다). 더 앞으로 가도 소용없다
)

// retry 는 from에서 되살아나지 않은 항목을 되살아나는 때까지 앞으로 가며 다시 해 본다.
func (p *search) retry(ctx context.Context, id string, from int, restore func(i int) tried) {
	n, first, bad, good, end := 0, from, from, -1, len(p.times)-1
	clear(p.fine)
	p.limit, p.down, p.lax = len(p.views)+moreViews, nil, false
	halt := false
	failed := map[string]int{}
	try := func(i int) bool {
		if halt = halt || ctx.Err() != nil || p.down != nil || n >= maxTries; halt {
			return false
		}
		key := strings.Join(p.view(ctx, p.times[i]).use[id], " ")
		if failed[key] >= 2 { // 같은 사본을 두 때에서 받아 봤는데 안 됐다
			return false
		}
		n++
		got := restore(i)
		if halt = got == stuck; got != back {
			failed[key]++
		}
		return got == back
	}
	var l []int
	for _, t := range slices.Concat([]time.Time{p.d.Before}, p.d.Times[:min(len(p.d.Times), 2)]) { // 덮은 흔적이 있으면 그 바로 앞이 가장 그럴듯하다
		if i := p.index(t); !t.IsZero() && i > from {
			l = append(l, i)
		}
	}
	slices.Sort(l)
	for _, i := range slices.Compact(l) {
		if !p.whole(ctx, id, i) {
			continue
		}
		if try(i) {
			good = i
			break
		}
		bad = i
	}
	for from, jump := bad, 1; good < 0 && from < end && !halt; jump *= 4 { // 흔적이 없으면 조각이 다 있는 가장 새 모습을 찾는다
		g, b := -1, from
		for _, i := range strides(from, end)[1:] {
			if p.whole(ctx, id, i) {
				g = i
				break
			}
			b = i
		}
		if g < 0 && !p.lax && p.down == nil { // 견줄 기록표까지 온전한 때가 없다. 자료만이라도 다 있는 때를 찾아 한 번 받아 본다
			p.lax = true
			clear(p.fine)
			from = first
			continue
		}
		if g < 0 {
			return
		}
		for g-b > 1 {
			if mid := (g + b) / 2; p.whole(ctx, id, mid) {
				g = mid
			} else {
				b = mid
			}
		}
		if try(g) {
			good = g
			break // bad는 정말 해 보고 안 된 자리다. 건너뛴 사이는 아래에서 좁힌다
		}
		if p.lax {
			return
		}
		bad, from = g, min(g+jump-1, end) // 조각은 다 있는데 내용이 못 쓴다. 더 성큼 앞으로 간다
	}
	seen := func(i int) time.Time { return p.view(ctx, p.times[i]).newest[id] }
	for good-bad > 1 && !halt { // 되살린 것보다 더 새 자료가 보이는 때가 남아 있으면 그것도 해 본다
		if !seen(bad + 1).After(seen(good).Add(slack)) {
			return
		}
		mid := (good + bad) / 2
		switch {
		case !seen(mid).After(seen(good).Add(slack)):
			good = mid // 자료는 같다. 되살린 것은 그대로 두고 자리만 옮긴다
		case p.whole(ctx, id, mid) && try(mid):
			good = mid
		default:
			bad = mid
		}
	}
}
