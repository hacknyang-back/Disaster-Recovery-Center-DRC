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
	want    map[string]core.SnapRef // 항목마다 다른 장소에 있어야 할 가장 새 전체 사본
	logs    map[string]core.SnapRef // 가장 새 변경 기록
	blind   string                  // 건드린 흔적을 보지 못했으면 그 까닭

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

// score 는 그때의 모습에 있어야 할 사본이 몇 개 보이는지다. 열리지 않으면 -1이다.
func (p *planned) score(ctx context.Context, at time.Time) (n int, err error) {
	_, all, err := p.open(ctx, at)
	if err != nil {
		return -1, err
	}
	truth := drill.Truths(all)
	for _, w := range p.want {
		if truth[w.Snapshot] != "" {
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
	var marks []time.Time
	if err == nil {
		marks, p.want, p.logs, err = s3.Dones(ctx, repo, key)
	}
	if fatal(err) {
		return p, err
	}
	if err != nil { // 지난 판을 볼 수 없는 열쇠나 저장소일 수 있다. 지금 모습으로라도 연다
		p.blind = "누가 저장소를 건드렸는지는 보지 못했습니다: " + err.Error()
		o.Say(p.blind)
	}
	for id := range p.want {
		if o.Item != "" && o.Item != id || !o.At.IsZero() { // DB를 지난 시각으로 되돌릴 때는 일부러 옛 사본을 쓴다
			delete(p.want, id)
		}
	}
	if !o.At.IsZero() {
		p.logs = nil
	}
	now, err := p.score(ctx, time.Time{})
	if fatal(err) {
		return p, err
	}
	if !d.Any() && now == len(p.want) {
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
	if now == len(p.want) && len(p.all) > 0 { // 건드린 흔적은 있지만 사본은 모두 보인다. 지금 모습부터 해 본다
		p.moments = append([]moment{{at: time.Time{}, why: fmt.Sprintf("누가 저장소를 건드렸습니다(숨긴 것 %d개, 덮은 것 %d개). 사본이 모두 보여 지금의 모습으로 열었습니다", d.Hidden, d.Covered)}}, back(time.Time{})...)
		return p, nil
	}
	o.Say("누가 저장소를 건드렸습니다. 사본이 온전하던 때를 찾습니다")
	times := slices.Clone(d.Times)
	for _, m := range marks {
		times = append(times, m.Add(time.Second)) // 저장소는 초까지만 적는다
	}
	slices.SortFunc(times, func(a, b time.Time) int { return b.Compare(a) })
	times = slices.CompactFunc(times, time.Time.Equal)
	best, most := -1, now
	try := func(i int) (bool, error) {
		n, err := p.score(ctx, times[i])
		if fatal(err) {
			return false, err
		}
		if n > most || n == most && best >= 0 && i < best {
			best, most = i, n
		}
		return n == len(p.want) && n >= 0 && len(p.all) > 0, nil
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
