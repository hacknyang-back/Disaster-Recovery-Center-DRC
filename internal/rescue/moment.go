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

// moment 는 저장소를 여는 때다. at이 비면 지금이다.
type moment struct {
	at  time.Time
	why string
}

// planned 는 해 볼 때들이다. 앞의 것부터 해 보고, 되살려 견줘서 맞은 것을 쓴다.
//
// 어느 때가 "공격 바로 앞"인지 이름과 시각만 보고는 정할 수 없다. 열쇠를 훔친 사람이 쓸모없는 이름 하나를 일찍 덮어 두면 몇 달 전으로 되돌아가고,
// 암호까지 훔친 사람은 덮거나 숨기지 않고도 사본을 지운다. 그래서 고르기는 어림이고, 답은 되살려 본 것이 정한다.
type planned struct {
	moments []moment
	marks   []s3.Mark // 다른 장소에 놓인 완료 표시
	flood   bool
	blind   string // 건드린 흔적을 보지 못했으면 그 까닭

	o    Options
	x    engine.Session
	all  []engine.Snapshot
	when time.Time
}

func (p *planned) close() {
	if p.x != nil {
		_ = p.x.Close()
		p.x = nil
	}
}

// open 은 그때의 모습으로 연다. 방금 연 것이면 그대로 쓴다.
func (p *planned) open(ctx context.Context, at time.Time) (engine.Session, []engine.Snapshot, error) {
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

// claim 은 그때까지 놓인 완료 표시에 적힌, 항목마다 가장 새 자료의 때다. at이 비면 모두 본다.
// 번호가 아니라 때로 견준다. 옛 사본은 사무실에서 정리하면 사라지는 것이 맞고, "옛 사본이 가장 새것"이라는 거짓 표시에도 속지 않는다.
// 거짓 표시가 할 수 있는 일은 헛의심을 만드는 것뿐이고, 그것도 그 표시가 놓인 뒤의 모습에만이다.
func (p *planned) claim(at time.Time) map[string]time.Time {
	out := map[string]time.Time{}
	for _, m := range p.marks {
		if !at.IsZero() && m.At.After(at) {
			continue
		}
		for id, q := range m.Newest {
			t := q.AsOf
			if p.o.Item != "" && p.o.Item != id {
				continue
			}
			if q.Kind != "folder" && !p.o.At.IsZero() && t.After(p.o.At) { // DB를 지난 시각으로 되돌릴 때는 그 시각까지만 있으면 된다
				t = p.o.At
			}
			if t.After(out[id]) {
				out[id] = t
			}
		}
	}
	return out
}

const slack = 2 * time.Second

// lack 은 그때의 모습에서 있어야 할 것보다 옛것만 보이는 항목의 수다. 열리지 않거나 사본이 하나도 없으면 -1이다.
func (p *planned) lack(ctx context.Context, at time.Time) (n int, err error) {
	_, all, err := p.open(ctx, at)
	if err != nil || len(all) == 0 {
		return -1, err
	}
	truth, seen, limit := drill.Truths(all), map[string]time.Time{}, time.Now().Add(5*time.Minute)
	for _, s := range all {
		kind, t := s.Tags["kind"], s.Start
		if kind != engine.KindLog && truth[s.ID] == "" || t.After(limit) {
			continue
		}
		if d := s.DBAt(); kind == engine.KindLog || d.After(t) {
			t = d
		}
		if t.After(seen[s.Tags["item"]]) {
			seen[s.Tags["item"]] = t
		}
	}
	for id, t := range p.claim(at) {
		if seen[id].Before(t.Add(-slack)) {
			n++
		}
	}
	return
}

func plan(ctx context.Context, o Options) (p *planned, err error) {
	p = &planned{o: o, moments: []moment{{}}}
	repo, key := o.Paper.Store.Repo(), o.Paper.Secrets()
	if !repo.S3() {
		return p, nil
	}
	if !o.Before.IsZero() { // 사람이 정했다
		if !o.Before.After(time.Now()) {
			p.moments = []moment{{o.Before, fmt.Sprintf("저장소를 %s의 모습으로 열었습니다", core.Stamp(o.Before))}}
		}
		return p, nil
	}
	fatal := func(err error) bool {
		return ctx.Err() != nil || errors.Is(err, engine.ErrUnreachable) || errors.Is(err, s3.ErrKey) || errors.Is(err, s3.ErrClock)
	}
	d, err := s3.See(ctx, repo, key)
	if err == nil {
		p.marks, err = s3.Dones(ctx, repo, key)
	}
	if fatal(err) {
		return p, err
	}
	if p.flood = errors.Is(err, s3.ErrFlood); err != nil { // 지난 판을 볼 수 없는 열쇠나 저장소일 수 있다. 지금 모습으로라도 연다
		p.blind = "누가 저장소를 건드렸는지는 보지 못했습니다: " + err.Error()
		o.Say(p.blind)
	}
	now, err := p.lack(ctx, time.Time{})
	if fatal(err) {
		return p, err
	}
	if !d.Any() && now == 0 {
		return p, nil
	}
	back := func(at time.Time) []moment { // 그때로도 안 되면 더 앞으로. 가장 이른 것은 아무것도 건드리지 않은 때다
		var l []moment
		for i, t := range d.Times {
			if (at.IsZero() || t.Before(at)) && (len(l) < 3 || i == len(d.Times)-1) {
				l = append(l, moment{t, hurt(d, t)})
			}
		}
		return l
	}
	if now == 0 { // 건드린 흔적은 있지만 사본은 모두 보인다. 지금 모습부터 해 본다
		p.moments = append([]moment{{at: time.Time{}, why: fmt.Sprintf("누가 저장소를 건드렸습니다(숨긴 것 %d개, 덮은 것 %d개). 사본이 모두 보여 지금의 모습으로 열었습니다", d.Hidden, d.Covered)}}, back(time.Time{})...)
		return p, nil
	}
	o.Say("누가 저장소를 건드렸습니다. 사본이 온전하던 때를 찾습니다")
	times := slices.Clone(d.Times)
	for _, m := range p.marks {
		times = append(times, m.At.Add(time.Second)) // 저장소는 초까지만 적는다
	}
	slices.SortFunc(times, func(a, b time.Time) int { return b.Compare(a) })
	times = slices.CompactFunc(times, time.Time.Equal)
	best, least := -1, now
	try := func(i int) (bool, error) {
		n, err := p.lack(ctx, times[i])
		if fatal(err) {
			return false, err
		}
		if n >= 0 && (least < 0 || n < least || n == least && best >= 0 && i < best) {
			best, least = i, n
		}
		return n == 0, nil
	}
	bad, good := -1, -1 // 갈수록 성큼성큼 앞으로 가서 온전한 때를 찾은 다음, 그 사이를 반씩 좁힌다
	for i, step := 0, 1; len(times) > 0 && good < 0; step *= 2 {
		ok, err := try(i)
		if err != nil {
			return p, err
		}
		if ok {
			good = i
		} else if bad = i; i == len(times)-1 {
			break
		}
		i = min(i+step, len(times)-1)
	}
	for good >= 0 && good-bad > 1 {
		mid := (good + bad) / 2
		ok, err := try(mid)
		if err != nil {
			return p, err
		}
		if ok {
			good = mid
		} else {
			bad = mid
		}
	}
	if good < 0 {
		good = best
	}
	if good < 0 { // 어느 때도 지금보다 낫지 않다
		p.moments = append(p.moments, back(time.Time{})...)
		return p, nil
	}
	at := times[good]
	p.moments = append([]moment{{at, hurt(d, at)}}, back(at)...)
	return p, nil
}

func hurt(d s3.Damage, at time.Time) string {
	what := "누가 다른 장소의 사본을 지웠습니다"
	if d.Any() {
		what = fmt.Sprintf("누가 저장소를 건드렸습니다(숨긴 것 %d개, 덮은 것 %d개)", d.Hidden, d.Covered)
	}
	return fmt.Sprintf("%s. 그 바로 앞인 %s의 모습으로 열었습니다", what, core.Stamp(at))
}
