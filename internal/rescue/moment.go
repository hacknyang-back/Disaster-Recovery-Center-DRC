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
//
// 되살아나지 않으면 앞의 모습에서 다시 찾는다(walk.go).

// view 는 저장소를 그때로 열어 본 것이다.
type view struct {
	who    map[string]bool // 이 항목들을 다시 찾다가 연 모습. ""가 있으면 모두의 것
	at     time.Time
	err    error
	ways   map[string][]way
	ids    map[string]bool
	newest map[string]time.Time // 항목마다 되살릴 수 있는 가장 새 자료의 때
	use    map[string][]string  // 그것을 되살릴 때 쓰는 사본들. 둘째가 원본 기록표다
	any    map[string]time.Time // 쓸 수 있든 없든, 눈에 띈 가장 새 자료의 때
}

// way 는 항목 하나를 되살리는 길 하나다. DB는 새 변경 기록이 앞의 전체 사본에도 이어지므로 길이 여럿이다.
type way struct {
	t    time.Time
	from time.Time // 전체 사본을 뜬 때
	use  []string
}

// pick 은 못 쓰는 것으로 밝혀진 사본을 빼고, 가장 새 전체 사본의 길을 고른다. pass가 고르는 것과 같다.
func (v *view) pick(id string, skip map[string]bool) {
	delete(v.newest, id)
	delete(v.use, id)
	for _, w := range v.ways[id] {
		if !skip[w.use[0]] {
			v.newest[id], v.use[id] = w.t, w.use
			return
		}
	}
}

type search struct {
	who   string          // 지금 다시 찾는 항목
	skip  map[string]bool // 못 쓰는 것으로 밝혀진 사본
	o     Options
	marks []s3.Mark
	d     s3.Damage
	times []time.Time // 저장소의 모습이 바뀐 때. 새것부터. 맨 앞(빈 시각)은 지금이다
	doubt string      // 건드린 흔적이나 완료 표시를 다 보지 못했으면 그 까닭

	views  map[int64]*view
	limit  int
	down   error           // 줄이 끊겨 더 볼 수 없다
	fine   map[int]bool    // 그 자리에서 조각이 빠짐없이 있는지 본 결과. 자리의 두 배, 자료만 본 것은 거기에 하나를 더한다
	seenAt []int           // 고를 때 들춰 본 자리들
	blind  map[string]bool // 보려던 때를 다 못 본 항목. 더 새것이 없었다고 말할 수 없다
	x      engine.Session
	all    []engine.Snapshot
	when   time.Time
}

const (
	slack     = 2 * time.Second
	maxViews  = 120 // 고를 때 열어 보는 횟수의 한도. 항목마다 40번을 더한다
	mostViews = 600
	moreViews = 150 // 되살아나지 않은 항목마다 더 열어 볼 수 있는 횟수
	maxFine   = 120 // 조각이 다 있는지 보는 횟수의 한도
	maxTries  = 20  // 한 항목을 되살려 보는 횟수의 한도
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
		v.who[p.who] = true
		return v
	}
	if len(p.views) >= max(p.limit, maxViews) || p.down != nil {
		return &view{err: errEnough}
	}
	v := &view{who: map[string]bool{p.who: true}, at: at, ways: map[string][]way{}, ids: map[string]bool{}, newest: map[string]time.Time{}, use: map[string][]string{}, any: map[string]time.Time{}}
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
	full := map[string][]engine.Snapshot{}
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
		full[id] = append(full[id], s)
	}
	for id, l := range full {
		slices.Reverse(l) // 때가 같으면 뒤에 나온 것
		slices.SortStableFunc(l, func(a, b engine.Snapshot) int { return b.Start.Compare(a.Start) })
		for _, s := range l[:min(len(l), 5)] {
			v.ways[id] = append(v.ways[id], p.way(all, s, truth[s.ID]))
		}
		v.pick(id, p.skip)
	}
	return v
}

func (p *search) way(all []engine.Snapshot, s engine.Snapshot, truth string) way {
	t, use := s.Start, []string{s.ID, truth}
	if s.Tags["kind"] == "base" {
		log, _ := drill.PickLog(all, s, p.o.At) // 있는 것만 여기에 온다(sound)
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
	from := s.Start
	if s.Tags["kind"] == "base" {
		from = s.DBAt()
	}
	return way{t, from, use}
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
	p = &search{o: o, times: []time.Time{{}}, skip: map[string]bool{}, views: map[int64]*view{}, fine: map[int]bool{}, blind: map[string]bool{}}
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

// dark 는 열지 못한 모습 v에, when의 모습보다 더 새 자료가 있었을지 모르는가다.
func (p *search) dark(v *view, when time.Time) bool {
	switch older := !v.at.IsZero() && (when.IsZero() || v.at.Before(when)); {
	case v.err == nil || v.at.Equal(when):
		return false
	case older:
		return !errors.Is(v.err, engine.ErrNoRepo) // 저장소를 만들기 앞이면 없는 것이 맞다
	}
	// 그 뒤로 색인이 더 올라왔으면 거기에 무엇이 있었는지 모른다. 덮이기만 한 것이면 올라온 색인이 없다
	return len(p.d.Indexed) > 0 && p.d.Indexed[0].After(when)
}

// choose 는 항목마다 어느 때의 모습을 쓸지 고른다. 멀쩡하면 모두 지금(0)이다.
func (p *search) choose(ctx context.Context) (pick map[string]int, err error) {
	pick = map[string]int{}
	now := p.view(ctx, p.times[0])
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if now.err != nil && (len(p.times) == 1 || errors.Is(now.err, engine.ErrUnreachable) || errors.Is(now.err, engine.ErrDenied) && p.doubt != "") {
		return nil, now.err
	}
	for id := range now.newest {
		pick[id] = 0
	}
	p.limit = min(maxViews+40*len(now.newest), mostViews)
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
		for i, step := p.index(t), 1; i > 0; i, step = i-step, step+max(step/2, 1) { // 지운 것이 올라온 지 얼마 안 된 것이면 시각으로는 지나친다
			look = append(look, i)
		}
	}
	slices.Sort(look)
	look = slices.Compact(look)
	defer func() {
		p.seenAt = look
		for id := range pick {
			for _, i := range look {
				if v := p.view(ctx, p.times[i]); p.dark(v, p.times[pick[id]]) || p.down != nil || errors.Is(v.err, errEnough) {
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
	what := "지금의 모습에는 이 자료가 없거나 온전하지 않습니다. 오래되어 정리됐거나 누가 저장소를 건드렸을 수 있습니다"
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
		if errors.Is(err, engine.ErrFull) || ctx.Err() != nil { // 여기의 탈이다
			p.down = err
			return false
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
