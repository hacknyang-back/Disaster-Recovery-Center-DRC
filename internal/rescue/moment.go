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
//
// 사본 하나를 여러 때에서 열 수 있으면 **그 사본이 올라온 바로 뒤**의 모습을 쓴다. 덮거나 숨기는 일은 그 뒤에 일어나므로 그때가 가장 성하다.

// view 는 저장소를 그때로 열어 본 것이다.
type view struct {
	err    error
	ids    map[string]bool
	newest map[string]time.Time // 항목마다 되살릴 수 있는 가장 새 자료의 때
	use    map[string][]string  // 그것을 되살릴 때 쓰는 사본들. 둘째가 원본 기록표다
	any    map[string]time.Time // 쓸 수 있든 없든, 눈에 띈 가장 새 자료의 때
}

type search struct {
	o     Options
	marks []s3.Mark
	d     s3.Damage
	times []time.Time // 저장소의 모습이 바뀐 때. 새것부터. 맨 앞(빈 시각)은 지금이다
	doubt string      // 건드린 흔적이나 완료 표시를 다 보지 못했으면 그 까닭

	views map[int64]*view
	limit int
	down  error           // 줄이 끊겨 더 볼 수 없다
	fine  map[int]bool    // 그 자리에서 조각이 빠짐없이 있는지 본 결과. 자리의 두 배, 자료만 본 것은 거기에 하나를 더한다
	blind map[string]bool // 보려던 때를 다 못 본 항목. 더 새것이 없었다고 말할 수 없다
	x     engine.Session
	all   []engine.Snapshot
	when  time.Time
}

const (
	slack     = 2 * time.Second
	maxViews  = 120 // 고를 때 열어 보는 횟수의 한도. 항목마다 20번을 더한다
	mostViews = 600
	moreViews = 150 // 되살아나지 않은 항목마다 더 열어 볼 수 있는 횟수
	maxFine   = 60  // 조각이 다 있는지 보는 횟수의 한도
	maxTries  = 16  // 한 항목을 되살려 보는 횟수의 한도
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

// pause 는 다시 해 보기 앞에 쉬는 시간이다. 시험에서만 줄인다.
var pause = 5 * time.Second

// wait 는 끊긴 줄이 돌아오기를 기다린다. 그만두라고 했으면 거짓이다.
func wait(ctx context.Context, try int) bool {
	select {
	case <-time.After(time.Duration(try) * pause):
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
	if len(p.views) >= max(p.limit, maxViews) || p.down != nil {
		return &view{err: errEnough}
	}
	v := &view{ids: map[string]bool{}, newest: map[string]time.Time{}, use: map[string][]string{}, any: map[string]time.Time{}}
	p.views[at.UnixNano()] = v
	_, all, err := p.open(ctx, at)
	if err != nil {
		if v.err = err; errors.Is(err, engine.ErrUnreachable) { // 줄이 돌아오면 다시 본다
			delete(p.views, at.UnixNano())
			p.down = err // 세 번 해 봤다
		}
		return v
	}
	truth, limit := drill.Truths(all), time.Now().Add(5*time.Minute)
	full := map[string]engine.Snapshot{} // pass가 고르는 것과 같다
	for _, s := range all {
		id, kind := s.Tags["item"], s.Tags["kind"]
		v.ids[s.ID] = kind == engine.KindLog || truth[s.ID] != "" // 기록표가 안 보이면 없는 것과 같다
		if !core.ValidID(id) || p.o.Item != "" && p.o.Item != id || kind != "folder" && kind != "base" && kind != engine.KindLog {
			continue
		}
		t := s.Start
		if kind != "folder" {
			if kind == engine.KindLog || s.DBAt().After(t) {
				t = s.DBAt()
			}
			if !p.o.At.IsZero() && t.After(p.o.At) {
				t = p.o.At
			}
		}
		if t.After(v.any[id]) {
			v.any[id] = t
		}
		if kind == engine.KindLog || s.Start.After(limit) || !sound(all, truth, s, p.o.At) {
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
			log, err := drill.PickLog(all, s, p.o.At)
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

// sound 는 되살리는 데 필요한 것이 다 있는 사본인가다. 이어지는 변경 기록이 없는 전체 사본은 쓸모가 없다. 그것까지 세면 전체 사본만 지운 것을 모른다.
func sound(all []engine.Snapshot, truth map[string]string, s engine.Snapshot, at time.Time) bool {
	if truth[s.ID] == "" {
		return false
	}
	if s.Tags["kind"] == "base" {
		_, err := drill.PickLog(all, s, at)
		return err == nil
	}
	return true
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
	p = &search{o: o, times: []time.Time{{}}, views: map[int64]*view{}, fine: map[int]bool{}, blind: map[string]bool{}}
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
	p.limit = min(maxViews+20*len(now.newest), mostViews)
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
	defer func() {
		for id := range pick {
			for _, i := range look {
				e := p.view(ctx, p.times[i]).err
				if e != nil && !errors.Is(e, engine.ErrNoRepo) && (i > pick[id] || p.down != nil || errors.Is(e, errEnough)) {
					p.blind[id] = true
				}
			}
		}
	}()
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
// 덮인 조각의 내용까지는 모른다. data면 원본 기록표는 빼고 본다.
func (p *search) whole(ctx context.Context, id string, i int, data bool) bool {
	k := i * 2
	if data {
		k++
	}
	if ok, had := p.fine[k]; had {
		return ok
	}
	need := p.view(ctx, p.times[i]).use[id]
	if len(need) < 2 || len(p.fine) >= maxFine || p.down != nil {
		return false
	}
	if data {
		need = slices.Delete(slices.Clone(need), 1, 2)
	}
	for try := 1; ; try++ {
		x, _, err := p.open(ctx, p.times[i])
		if err == nil {
			err = x.Whole(ctx, need)
		}
		if !errors.Is(err, engine.ErrUnreachable) {
			p.fine[k] = err == nil
			return err == nil
		}
		if try >= 3 || !wait(ctx, try) {
			p.down = err
			return false
		}
	}
}

type tried int

const (
	broken tried = iota // 그 모습이 다쳤다
	back                // 되살아났다
	stuck               // 여기의 탈이다(디스크가 찼다, PostgreSQL이 없다). 더 앞으로 가도 소용없다
)

// retry 는 from에서 되살아나지 않은 항목을 되살아나는 때까지 앞으로 가며 다시 해 본다. 다 해 보지 못했으면 까닭을 준다.
// have는 견주지는 못했어도 다 받은 것을 이미 갖고 있는가다.
func (p *search) retry(ctx context.Context, id string, from int, have func() bool, restore func(i int) tried) (short string) {
	clear(p.fine)
	p.limit, p.down = len(p.views)+moreViews, nil
	key := func(i int) string { return strings.Join(p.view(ctx, p.times[i]).use[id], " ") }
	seen := func(i int) time.Time { return p.view(ctx, p.times[i]).newest[id] }
	stop := false // 여기의 탈이다
	over := func() bool { return stop || ctx.Err() != nil || p.down != nil }

	// end는 이 항목이 보이는 가장 오래된 자리다
	end := -1
	for l, k := strides(from, len(p.times)-1), 0; k < len(l); k++ {
		if key(l[k]) != "" {
			end = l[k]
			if k+1 == len(l) {
				break
			}
			for no := l[k+1]; key(l[k+1]) == "" && no-end > 1; {
				if mid := (no + end) / 2; key(mid) != "" {
					end = mid
				} else {
					no = mid
				}
			}
		}
	}
	// oldest는 i에서 쓰는 사본이 아직 가장 새것이던 때 가운데 가장 앞이다. 막 올라온 때다
	oldest := func(i int) int {
		k, step := key(i), 1
		for i+step <= end && key(i+step) == k {
			i, step = i+step, step*2
		}
		for no := min(i+step, end+1); no-i > 1; {
			if mid := (no + i) / 2; key(mid) == k {
				i = mid
			} else {
				no = mid
			}
		}
		return i
	}
	tries, done, fails, loose := 0, map[string]bool{}, map[string]int{}, -1
	if u := p.view(ctx, p.times[from]).use[id]; len(u) > 0 {
		fails[u[0]] = 1
	}
	try := func(i int) bool {
		k := key(i)
		if over() || k == "" || done[k] {
			return false
		}
		done[k] = true
		main := p.view(ctx, p.times[i]).use[id][0]
		if i == from || fails[main] >= 3 { // DB는 변경 기록만 다른 때가 수없이 많다. 전체 사본이 못 쓰는 것이면 더 받아 볼 까닭이 없다
			return false
		}
		if !p.whole(ctx, id, i, false) {
			if (loose < 0 || i < loose) && p.whole(ctx, id, i, true) {
				loose = i
			}
			return false
		}
		if tries >= maxTries {
			return false
		}
		tries++
		got := restore(i)
		stop = got == stuck
		fails[main]++
		return got == back
	}

	good, bad := -1, from                                                                          // bad는 해 보고 안 된 자리 가운데 good에 가장 가까운 것이다
	for _, t := range slices.Concat([]time.Time{p.d.Before}, p.d.Times[:min(len(p.d.Times), 2)]) { // 덮은 흔적이 있으면 그 바로 앞이 가장 그럴듯하다. 거짓 흔적일 수도 있으니 안 되면 없던 일로 한다
		if i := p.index(t); good < 0 && !t.IsZero() && i > from && i <= end {
			if j := oldest(i); try(j) {
				good = j
			}
		}
	}
	for _, linear := range []bool{false, true} { // 새것부터 하나씩 넷을 해 보고, 그래도 안 되면 갈수록 성큼 앞으로 간다. 끝까지 안 되면 건너뛴 것도 하나씩 해 본다
		for n, i := 0, from; good < 0 && i <= end && !over() && tries < maxTries; n++ {
			j := oldest(i)
			if try(j) {
				good = j
				break
			}
			bad = j
			if i = j + 1; n >= 4 && !linear {
				at := p.times[j]
				if at.IsZero() {
					at = time.Now()
				}
				if i = max(i, min(p.index(at.Add(-6*time.Hour<<min(n-4, 16))), end)); j == end {
					break
				}
			}
			if len(p.views) >= p.limit {
				break
			}
		}
	}
	for good-bad > 1 && !over() && tries < maxTries && seen(bad+1).After(seen(good).Add(slack)) { // 되살린 것보다 더 새 자료가 보이는 때가 남아 있으면 그것도 해 본다
		mid := (good + bad) / 2
		if !seen(mid).After(seen(good).Add(slack)) {
			good = mid // 자료는 같다. 자리만 옮긴다
			continue
		}
		if j := min(oldest(mid), good-1); try(j) {
			good = mid
		} else {
			bad = j
		}
	}
	if good < 0 && loose >= 0 && !have() && !over() { // 견줄 기록표까지 온전한 것이 없다. 자료만이라도 다 있는 것을 받는다
		_ = restore(loose)
	}
	switch {
	case p.down != nil:
		return "저장소에 닿지 않아 앞선 모습을 다 찾아보지 못했습니다. 연결을 확인하고 다시 해 보세요"
	case len(p.views) >= p.limit || tries >= maxTries || len(p.fine) >= maxFine:
		return "앞선 모습이 너무 많아 다 해 보지 못했습니다. 멀쩡하던 때를 알면 --before로 적어 보세요"
	}
	return ""
}
