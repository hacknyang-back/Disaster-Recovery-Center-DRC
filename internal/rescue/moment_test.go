package rescue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/dbrescue"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/drill"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/manifest"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/paper"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/s3"
)

// 저장소의 지난 일을 손으로 적어 두고, 때마다의 모습을 보여 주는 가짜 엔진이다. 때가 수만 개인 저장소를 진짜로 만들 수는 없다.
type event struct {
	at        time.Time
	add       []engine.Snapshot
	del, harm []string // 목록에서 지운 것, 조각을 못 찾게 한 것
	heal, rot []string // 모자라던 조각이 마저 올라온 것, 조각은 있는데 내용이 덮인 것
}

type past struct {
	*testing.T
	events   []event
	marks    []s3.Mark
	d        s3.Damage
	names    map[string]string // 항목의 이름
	restores []string
	fail     func(p *past, id string) error // 되살릴 때 내는 오류
	wrong    map[string]bool                // 원본 기록과 내용이 다르게 되살아나는 사본
	cut      func(at time.Time) error       // 열 때 내는 오류
	opens    int
	doubt    string
	rotten   error // 못 쓰는 것을 받을 때 나는 오류. 비었으면 깨졌다고 한다
	ctx      context.Context
}

type session struct {
	engine.Session
	p    *past
	all  []engine.Snapshot
	harm map[string]bool
	rot  map[string]bool
}

func (p *past) Info(context.Context) (engine.Info, error)                 { return engine.Info{}, nil }
func (p *past) Create(context.Context, engine.Repo, engine.Secrets) error { return nil }
func (p *past) Open(_ context.Context, _ engine.Repo, _ engine.Secrets, o engine.OpenOpts) (engine.Session, error) {
	if p.opens++; p.cut != nil {
		if err := p.cut(o.At); err != nil {
			return nil, err
		}
	}
	s := &session{p: p, harm: map[string]bool{}, rot: map[string]bool{}}
	for _, e := range p.events {
		if !o.At.IsZero() && e.at.After(o.At) {
			continue
		}
		s.all = append(s.all, e.add...)
		if len(e.del) > 0 {
			s.all = slices.DeleteFunc(s.all, func(q engine.Snapshot) bool { return slices.Contains(e.del, q.ID) })
		}
		for _, id := range e.harm {
			s.harm[id] = true
		}
		for _, id := range e.heal {
			delete(s.harm, id)
		}
		for _, id := range e.rot {
			s.rot[id] = true
		}
	}
	return s, nil
}

func (s *session) Close() error                                    { return nil }
func (s *session) List(context.Context) ([]engine.Snapshot, error) { return slices.Clone(s.all), nil }
func (s *session) Whole(_ context.Context, ids []string) error {
	for _, id := range ids {
		if s.harm[id] {
			return engine.ErrCorrupt
		}
	}
	return nil
}
func (s *session) Restore(ctx context.Context, id, _ string, d engine.EmptyDir, _ engine.Progress) (st engine.RestoreStats, err error) {
	of := strings.TrimSuffix(id, "-truth")
	if of == id {
		s.p.restores = append(s.p.restores, id)
		what := id
		if s.p.wrong[id] {
			what = "다른 내용"
		}
		if err = os.WriteFile(filepath.Join(d.Path(), "자료"), []byte(what), 0o600); err != nil {
			return
		}
	}
	if s.rot[id] && s.p.rotten != nil {
		return st, s.p.rotten
	}
	if s.harm[id] || s.rot[id] {
		return st, engine.ErrCorrupt
	}
	if s.p.fail != nil {
		if err = s.p.fail(s.p, id); err != nil {
			return
		}
	}
	if of == id {
		return
	}
	item, _, _ := strings.Cut(of, "@")
	src := filepath.Join(s.p.TempDir(), "src")
	_ = os.Mkdir(src, 0o700)
	_ = os.WriteFile(filepath.Join(src, "자료"), []byte(of), 0o600)
	t, _, err := manifest.Build(ctx, src, core.ManifestHead{Item: item, AsOf: s.when(of)}, manifest.Options{})
	if err == nil {
		err = t.Settle(ctx, src, nil)
	}
	if err != nil {
		return
	}
	if name := s.p.names[item]; name != "" {
		b, _ := json.Marshal(core.Target{Format: core.FormatTarget, ID: "t_1", Name: "서버", OS: "linux", Items: []core.Item{{ID: item, Name: name, Kind: "folder", Rank: len(s.p.names), Scope: core.Scope{Path: "/srv/a"}, Schedule: core.Schedule{Full: "daily@02:00"}, Tests: core.Tests{OfficeDays: 92, FarDays: 92}}}})
		if _, err = core.ParseTarget(b); err != nil {
			return
		}
		if err = os.WriteFile(filepath.Join(d.Path(), drill.TargetName), b, 0o600); err != nil {
			return
		}
	}
	return st, t.Write(filepath.Join(d.Path(), drill.ManifestName))
}
func (s *session) when(id string) time.Time {
	for _, q := range s.all {
		if q.ID == id {
			return q.Start
		}
	}
	return time.Time{}
}

var began = time.Now().Add(-100 * 24 * time.Hour).Truncate(time.Second)

func day(n float64) time.Time { return began.Add(time.Duration(n * 24 * float64(time.Hour))) }

// backup 은 그때 뜬 사본 하나가 바로 올라가고 표시까지 남은 것이다.
func (p *past) backup(item string, n int) string {
	id := fmt.Sprintf("%s@%d", item, n)
	at := day(float64(n))
	p.events = append(p.events, event{at: at.Add(time.Minute), add: []engine.Snapshot{
		{ID: id, Start: at, Tags: map[string]string{"item": item, "kind": "folder"}}, {ID: id + "-truth", Start: at, Tags: map[string]string{"for": id}}}})
	p.marks = append(p.marks, s3.Mark{At: at.Add(2 * time.Minute), Copies: []core.SnapRef{{Item: item, Snapshot: id, AsOf: at, Kind: "folder"}}})
	return id
}

func (p *past) junk(from time.Time, n int) {
	for i := range n {
		p.events = append(p.events, event{at: from.Add(time.Duration(i) * time.Second)})
	}
}

func (p *past) search() *search {
	slices.SortStableFunc(p.events, func(a, b event) int { return a.at.Compare(b.at) })
	slices.SortStableFunc(p.marks, func(a, b s3.Mark) int { return b.At.Compare(a.At) })
	o := Options{Engine: p, Paper: paper.Paper{Password: "x", Store: paper.Place{Kind: "s3", Bucket: "b"}}, Say: func(string) {}}
	q := &search{o: o, marks: p.marks, d: p.d, times: []time.Time{{}}, skip: map[string]bool{}, views: map[int64]*view{}, fine: map[int]bool{}, blind: map[string]bool{}, doubt: p.doubt}
	var l []time.Time
	for _, e := range p.events {
		l = append(l, e.at)
	}
	for _, m := range p.marks {
		l = append(l, m.At)
	}
	l = append(l, p.d.Times...)
	l = append(l, p.d.Indexed...)
	slices.SortFunc(l, func(a, b time.Time) int { return b.Compare(a) })
	q.times = append(q.times, slices.CompactFunc(l, time.Time.Equal)...)
	if p.ctx == nil {
		p.ctx = p.Context()
	}
	return q
}

func (p *past) run() []Result {
	p.Helper()
	q := p.search()
	into, err := engine.NewEmptyDir(filepath.Join(p.TempDir(), "새"))
	if err != nil {
		p.Fatal(err)
	}
	t0 := time.Now()
	out, err := run(p.ctx, q.o, q, into)
	if err != nil && p.ctx.Err() == nil {
		p.Fatal(err)
	}
	if len(p.events) > 20 && !strings.Contains(p.Name(), "Random") {
		p.Logf("때 %d개: 모습 %d번, 조각 확인 %d번, 되살리기 %d번, %s", len(q.times), len(q.views), len(q.fine), len(p.restores), time.Since(t0).Round(time.Millisecond))
	}
	for _, r := range out {
		if r.OK {
			if _, err := os.Stat(filepath.Join(r.Path, "자료")); err != nil {
				p.Errorf("됐다고 한 폴더에 자료가 없다: %v", err)
			}
		}
	}
	return out
}

const a, b = "i_0000000000000000000a", "i_0000000000000000000b"

func TestNewestCopyIsFoundWhateverTheThiefDoes(t *testing.T) {
	for name, x := range map[string]struct {
		do    func(p *past)
		ok    bool
		tries int
	}{
		"아무 일도 없음":    {func(p *past) {}, true, 1},
		"가장 새 사본을 지움": {func(p *past) { p.events = append(p.events, event{at: day(90.5), del: []string{a + "@90"}}) }, true, 1},
		"서른 개를 지우고 거짓 표시": {func(p *past) {
			var l []string
			for n := 61; n <= 90; n++ {
				l = append(l, fmt.Sprintf("%s@%d", a, n))
			}
			p.events = append(p.events, event{at: day(90.5), del: l})
			for i := range 600 {
				p.marks = append(p.marks, s3.Mark{At: day(91).Add(time.Duration(i) * time.Minute), Copies: []core.SnapRef{{Item: a, Snapshot: "거짓", AsOf: day(99), Kind: "folder"}}})
			}
			p.marks = append(p.marks, s3.Mark{At: day(1), Copies: []core.SnapRef{{Item: a, Snapshot: "거짓", AsOf: day(99), Kind: "folder"}}})
		}, false, 1},
		"가짜 색인": {func(p *past) {
			p.events = append(p.events, event{at: day(90.5), harm: []string{a + "@90", a + "@89", a + "@3"}})
		}, true, 2},
		"가짜 색인과 쓰레기 만 개": {func(p *past) {
			p.events = append(p.events, event{at: day(90.5), harm: []string{a + "@90", a + "@89", a + "@3"}})
			p.junk(day(90.6), 10000)
		}, true, 2},
		"기록표만 못 찾게 함": {func(p *past) { p.events = append(p.events, event{at: day(90.5), harm: []string{a + "@90-truth"}}) }, true, 2},
	} {
		t.Run(name, func(t *testing.T) {
			p := &past{T: t}
			for n := 1; n <= 90; n++ {
				p.backup(a, n)
			}
			x.do(p)
			r := p.run()
			if len(r) != 1 || r[0].Snapshot != a+"@90" || r[0].OK != x.ok || len(p.restores) > x.tries {
				t.Errorf("%+v\n%v", r, p.restores)
			}
		})
	}
}

// 이름이 같고 번호의 끝이 같은 항목이 있어도 서로의 폴더를 건드리지 않는다.
func TestRetryDeletesOnlyItsOwnFolder(t *testing.T) {
	const twin = "i_1111111111111111000a"
	p := &past{T: t}
	p.backup(a, 1)
	p.backup(twin, 1)
	p.names = map[string]string{a: "회계", twin: "회계"}
	p.events = append(p.events, event{at: day(2), harm: []string{twin + "@1"}})
	r := p.run()
	if len(r) != 2 || !r[0].OK || !r[1].OK || r[0].Path == r[1].Path || r[0].Name != r[1].Name {
		t.Errorf("%+v", r)
	}
}

// 이 컴퓨터의 탈로 안 된 것을 저장소 탓으로 알고 옛 모습을 되풀이해 받지 않는다.
func TestLocalFaultIsNotTheStoresFault(t *testing.T) {
	p := &past{T: t}
	for n := 1; n <= 50; n++ {
		p.backup(a, n)
	}
	p.fail = func(_ *past, id string) error {
		if strings.HasSuffix(id, "-truth") {
			return nil
		}
		return fmt.Errorf("PostgreSQL이 없습니다")
	}
	if r := p.run(); len(r) != 1 || r[0].OK || len(p.restores) != 1 {
		t.Errorf("%+v\n%v", r, p.restores)
	}
}

// 디스크에 하나 반만 들어가도, 되살리다 만 것을 치우고 앞의 모습으로 살린다.
func TestPartialIsRemovedWhenTheDiskIsFull(t *testing.T) {
	p := &past{T: t}
	p.backup(a, 1)
	p.d.Covered, p.d.Before, p.d.Times = 1, day(1.5), []time.Time{day(1.5)}
	n := 0
	p.fail = func(p *past, id string) error {
		if strings.HasSuffix(id, "-truth") {
			return nil
		}
		switch n++; n {
		case 1:
			return engine.ErrCorrupt
		case 2:
			return engine.ErrFull
		}
		return nil
	}
	if r := p.run(); len(r) != 1 || !r[0].OK || n != 3 {
		t.Errorf("%d %+v", n, r)
	}
}

// 새 사본의 기록표가 처음부터 깨져 있으면, 견준 옛것을 답으로 하되 되살려 둔 새것을 지우지 않는다.
func TestUnverifiedNewerCopyIsKept(t *testing.T) {
	p := &past{T: t}
	p.backup(a, 1)
	id := p.backup(a, 2)
	p.events = append(p.events, event{at: day(2), harm: []string{id + "-truth"}})
	r := p.run()
	if len(r) != 1 || r[0].OK || r[0].Snapshot != a+"@1" || !strings.Contains(strings.Join(r[0].Notes, " "), "더 새 사본") || strings.Contains(r[0].Text, "찾지 못했습니다") {
		t.Fatalf("%+v", r)
	}
	if b, _ := filepath.Glob(filepath.Join(filepath.Dir(r[0].Path), "*", "자료")); len(b) != 2 {
		t.Errorf("새것까지 두 폴더가 남아야 한다: %v", b)
	}
}

// 변경 기록은 이어지는 전체 사본이 보일 때만 쓸모가 있다. 가장 새 전체 사본만 지워도 알아챈다. 빈 거짓 표시로 가릴 수도 없다.
func TestDBMomentNeedsBaseAndLog(t *testing.T) {
	lsn := func(n int) string { return fmt.Sprintf("%016X", n) }
	build := func(t *testing.T) (*past, *search) {
		p := &past{T: t}
		n := 0
		for w := range 5 { // 이레마다 전체 사본, 한 시간마다 변경 기록
			for h := range 7 * 24 {
				n++
				at := day(float64(w*7) + float64(h)/24)
				tags := func(kind string) map[string]string {
					return map[string]string{"item": b, "kind": kind, "system": "s", "line": "l", "from": fmt.Sprintf("%024X", w*1000), "end": lsn(n), "at": fmt.Sprint(at.UnixMilli())}
				}
				e := event{at: at.Add(time.Minute), add: []engine.Snapshot{{ID: fmt.Sprint("log", n), Start: at, Tags: tags("log")}}}
				if h == 0 {
					id := fmt.Sprint("base", w)
					e.add = append(e.add, engine.Snapshot{ID: id, Start: at, Tags: tags("base")}, engine.Snapshot{ID: id + "-truth", Start: at, Tags: map[string]string{"for": id}})
					p.marks = append(p.marks, s3.Mark{At: at.Add(2 * time.Minute), Copies: []core.SnapRef{{Item: b, Snapshot: id, AsOf: at, Kind: "base"}}})
				} else {
					e.del = []string{fmt.Sprint("log", n-1)}
				}
				p.events = append(p.events, e)
			}
		}
		return p, nil
	}
	last := day(4*7 + 6 + 23.0/24)
	for name, del := range map[string][]string{"전체 사본만": {"base4"}, "변경 기록만": {fmt.Sprint("log", 5*7*24)}} {
		t.Run(name, func(t *testing.T) {
			p, _ := build(t)
			if name == "변경 기록만" { // 지워진 자리에 하루 앞의 것이 다시 보이게 한다
				p.events = append(p.events, event{at: day(36), del: del, add: []engine.Snapshot{p.events[4*7*24+5*24].add[0]}})
			} else {
				p.events = append(p.events, event{at: day(36), del: del})
			}
			p.marks = append(p.marks, s3.Mark{At: day(36.1)}) // 빈 거짓 표시
			p.junk(day(36.2), 5000)
			slices.SortStableFunc(p.events, func(a, b event) int { return a.at.Compare(b.at) })
			q := &search{o: Options{Engine: p, Say: func(string) {}}, marks: p.marks, times: []time.Time{{}}, skip: map[string]bool{}, views: map[int64]*view{}, fine: map[int]bool{}, blind: map[string]bool{}}
			for _, e := range slices.Backward(p.events) {
				q.times = append(q.times, e.at)
			}
			pick, err := q.choose(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if got := q.view(t.Context(), q.times[pick[b]]).newest[b]; !got.Equal(last.Truncate(time.Millisecond).UTC()) && !got.Equal(last) {
				t.Errorf("고른 때 %v에 보이는 자료는 %v까지. 있던 것은 %v까지", q.times[pick[b]], got, last)
			}
			t.Logf("모습 %d번", len(q.views))
		})
	}
}

// 되살려서 맞는지까지 본 것은, 더 새것을 받다가 자리가 모자라도 지우지 않는다.
func TestVerifiedCopyIsNeverDropped(t *testing.T) {
	for name, second := range map[string]error{"또 가득 참": engine.ErrFull, "깨짐": engine.ErrCorrupt} {
		t.Run(name, func(t *testing.T) {
			p := &past{T: t}
			for n := 1; n <= 5; n++ {
				p.backup(a, n)
			}
			p.marks = nil
			p.d.Covered, p.d.Before, p.d.Times = 1, day(1.5), []time.Time{day(1.5)} // 엉뚱한 옛 흔적
			n := 0
			p.fail = func(p *past, id string) error {
				switch id {
				case a + "@5", a + "@4":
					return engine.ErrCorrupt
				case a + "@2":
					if n++; n == 1 {
						return engine.ErrFull
					}
					return second
				}
				return nil
			}
			r := p.run()
			if len(r) != 1 || r[0].OK || r[0].Snapshot != a+"@1" || r[0].Path == "" {
				t.Fatalf("%+v\n%v", r, p.restores)
			}
			if n == 0 {
				t.Error("더 새것을 해 보지 않았다")
			}
			if _, err := os.Stat(filepath.Join(r[0].Path, "자료")); err != nil {
				t.Errorf("견줘서 맞은 자료가 사라졌다: %v", err)
			}
		})
	}
}

// 이번에 더 새 사본을 봤는데 되살리지 못했으면, 표시가 없어도 "모두 같다"로 끝내지 않는다.
func TestOlderCopyIsNotOKWhenNewerWasSeen(t *testing.T) {
	for name, harm := range map[string]string{"자료": "", "기록표": "-truth"} {
		t.Run(name, func(t *testing.T) {
			p := &past{T: t}
			p.backup(a, 1)
			id := p.backup(a, 2)
			p.marks = p.marks[:1]
			p.events[1].harm = []string{id + harm}
			if r := p.run(); len(r) != 1 || r[0].OK || r[0].Snapshot != a+"@1" || !strings.Contains(r[0].Text, "더 새 자료") {
				t.Errorf("%+v", r)
			}
		})
	}
}

// 조각은 다 있는데 내용이 못 쓰는 사본이 몇 개 있어도, 쓸 수 있는 가장 새것을 고른다.
func TestRottenNewestCopies(t *testing.T) {
	for rot := 1; rot <= 4; rot++ {
		p := &past{T: t}
		for n := 1; n <= 90; n++ {
			p.backup(a, n)
		}
		p.fail = func(_ *past, id string) error {
			for n := 91 - rot; n <= 90; n++ {
				if id == fmt.Sprintf("%s@%d", a, n) {
					return engine.ErrCorrupt
				}
			}
			return nil
		}
		if r := p.run(); len(r) != 1 || r[0].OK || r[0].Snapshot != fmt.Sprintf("%s@%d", a, 90-rot) {
			t.Errorf("%d개가 못 쓰게 됐을 때: %+v\n%v", rot, r, p.restores)
		}
	}
}

// 다 받았지만 못 견준 것이, 받다 만 것에 밀려 지워지지 않는다.
func TestCompleteBeatsPartial(t *testing.T) {
	p := &past{T: t}
	p.backup(a, 1)
	id := p.backup(a, 2)
	p.events[0].harm = []string{a + "@1-truth"}
	p.events[1].harm = []string{id}
	r := p.run()
	if len(r) != 1 || r[0].OK || r[0].Snapshot != a+"@1" || r[0].Path == "" || !r[0].loose {
		t.Fatalf("%+v", r)
	}
	if _, err := os.Stat(filepath.Join(r[0].Path, "자료")); err != nil {
		t.Error(err)
	}
}

// 항목이 많아도 한 항목이 살펴볼 횟수를 다 써 버리지 않는다.
func TestManyItemsUnderAttack(t *testing.T) {
	p := &past{T: t}
	var harm []string
	const items = 20
	for k := range items {
		it := fmt.Sprintf("i_%020d", k)
		for n := 1; n <= 90; n++ {
			p.backup(it, n)
		}
		if k%2 == 0 {
			for n := 90 - k; n <= 90; n++ {
				p.events = append(p.events, event{at: day(90.5), del: []string{fmt.Sprintf("%s@%d", it, n)}})
			}
		}
		harm = append(harm, it+"@89", it+"@90")
	}
	p.events = append(p.events, event{at: day(90.6), harm: harm})
	p.junk(day(90.7), 2000)
	r := p.run()
	for _, x := range r {
		if x.Path == "" || x.err != nil {
			t.Errorf("%s: %s %v", x.Item, x.Text, x.Notes)
		}
	}
	if len(r) != items {
		t.Errorf("%d개", len(r))
	}
}

// 올라오다 만 새 사본이나 때가 이상한 새 사본을 봤으면, 옛 사본이 멀쩡해도 "모두 같다"로 끝내지 않는다.
func TestUnusableNewerCopyIsNotForgotten(t *testing.T) {
	for name, q := range map[string]engine.Snapshot{"기록표가 아직 안 올라옴": {ID: "새것", Start: day(2)}, "앞날의 사본": {ID: "새것", Start: time.Now().Add(time.Hour)}} {
		t.Run(name, func(t *testing.T) {
			p := &past{T: t}
			p.backup(a, 1)
			q.Tags = map[string]string{"item": a, "kind": "folder"}
			p.events = append(p.events, event{at: day(1.5), harm: []string{a + "@1"}}, event{at: day(2), add: []engine.Snapshot{q}})
			if r := p.run(); len(r) != 1 || r[0].OK || r[0].Snapshot != a+"@1" || !r[0].same || !strings.Contains(r[0].Text, "더 새 자료") {
				t.Errorf("%+v", r)
			}
		})
	}
}

// 더 새것을 받아 보니 원본과 다르면, 견줘서 맞은 옛것을 남긴다.
func TestVerifiedCopyBeatsDifferentNewer(t *testing.T) {
	p := &past{T: t, wrong: map[string]bool{a + "@4": true, a + "@3": true}}
	for n := 1; n <= 5; n++ {
		p.backup(a, n)
	}
	p.d.Covered, p.d.Before, p.d.Times = 1, day(1.5), []time.Time{day(1.5)}
	p.fail = func(_ *past, id string) error {
		if id == a+"@5" {
			return engine.ErrCorrupt
		}
		return nil
	}
	if r := p.run(); len(r) != 1 || r[0].OK || r[0].Snapshot != a+"@2" || !r[0].same {
		t.Errorf("%+v\n%v", r, p.restores)
	}
}

// 사본이 몇 개든, 뒤의 몇 개가 못 쓰게 됐든, 거짓 흔적이 있든, 쓸 수 있는 가장 새것을 찾는다.
func TestEveryRottenTail(t *testing.T) {
	for _, mark := range []bool{true, false} {
		for _, decoy := range []bool{false, true} {
			for n := 2; n <= 14; n++ {
				for rot := 1; rot < n && rot <= 9; rot++ {
					p := &past{T: t}
					for i := 1; i <= n; i++ {
						p.backup(a, i)
					}
					if !mark {
						p.marks = nil
					}
					bad := map[string]bool{}
					for i := n - rot + 1; i <= n; i++ {
						bad[fmt.Sprintf("%s@%d", a, i)] = true
					}
					if decoy {
						p.d.Covered, p.d.Before, p.d.Times = 1, day(1.5), []time.Time{day(1.5)}
						bad[a+"@1"] = n-rot > 1
					}
					p.fail = func(_ *past, id string) error {
						if bad[id] {
							return engine.ErrCorrupt
						}
						return nil
					}
					if r := p.run(); len(r) != 1 || r[0].OK || r[0].Snapshot != fmt.Sprintf("%s@%d", a, n-rot) {
						t.Errorf("표시 %v 거짓 흔적 %v, %d개 가운데 뒤의 %d개: %s %s\n%v", mark, decoy, n, rot, r[0].Snapshot, r[0].Text, p.restores)
					}
				}
			}
		}
	}
}

// 다 받은 더 새것은 어느 차례에 받았든 지우지 않는다.
func TestCompleteNewerIsKeptInAnyOrder(t *testing.T) {
	p := &past{T: t}
	for n := 1; n <= 3; n++ {
		p.backup(a, n)
	}
	p.d.Covered, p.d.Before, p.d.Times = 1, day(1.5), []time.Time{day(1.5)}
	p.fail = func(_ *past, id string) error {
		if id == a+"@3" || id == a+"@2-truth" {
			return engine.ErrCorrupt
		}
		return nil
	}
	r := p.run()
	if len(r) != 1 || r[0].OK || r[0].Snapshot != a+"@1" || !strings.Contains(strings.Join(r[0].Notes, " "), "더 새 사본") {
		t.Fatalf("%+v", r)
	}
	if b, _ := filepath.Glob(filepath.Join(filepath.Dir(r[0].Path), "*", "자료")); len(b) != 2 {
		t.Errorf("%v", b)
	}
}

// 줄이 끊긴 것을 저장소 탓으로 하지 않고, 끝없이 기다리지도 않는다.
func TestNetworkCutDuringTheWalk(t *testing.T) {
	defer func(d time.Duration) { pause = d }(pause)
	pause = time.Millisecond
	p := &past{T: t}
	for n := 1; n <= 50; n++ {
		p.backup(a, n)
	}
	p.events = append(p.events, event{at: day(50.5), harm: []string{a + "@50"}})
	p.cut = func(at time.Time) error {
		if !at.IsZero() {
			return engine.ErrUnreachable
		}
		return nil
	}
	r := p.run()
	if len(r) != 1 || r[0].OK || !strings.Contains(strings.Join(r[0].Notes, " "), "닿지 않아") || p.opens > 12 {
		t.Errorf("연 횟수 %d\n%+v", p.opens, r)
	}
}

// 도중에 멈춰도, 끝까지 했으면 안 됐을 "같음"을 내지 않는다.
func TestCancelDoesNotSkipTheLastCheck(t *testing.T) {
	p := &past{T: t, doubt: "표시를 다 못 봤습니다"}
	p.backup(a, 1)
	p.backup(b, 1)
	p.events = append(p.events, event{at: day(1.5), harm: []string{b + "@1"}})
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	p.ctx = ctx
	n := 0
	p.fail = func(_ *past, id string) error {
		if n++; id == b+"@1" {
			stop()
		}
		return nil
	}
	r := p.run()
	if len(r) == 0 {
		t.Fatal("결과가 없다")
	}
	for _, x := range r {
		if x.OK {
			t.Errorf("%+v", x)
		}
	}
}

// 하나뿐인 사본의 기록표를 못 읽을 때 같은 것을 두 번 받지 않는다.
func TestOnlyCopyIsFetchedOnce(t *testing.T) {
	p := &past{T: t}
	p.backup(a, 1)
	p.events[0].harm = []string{a + "@1-truth"}
	if r := p.run(); len(r) != 1 || r[0].OK || r[0].Path == "" || len(p.restores) != 1 {
		t.Errorf("%+v\n%v", r, p.restores)
	}
}

// DB는 전체 사본이 멀쩡해도 변경 기록만 지워질 수 있어 앞선 때를 들춰 본다. 그때를 열지 못했으면 다 봤다고 하지 않는다.
func TestUnseenPastIsDoubt(t *testing.T) {
	p := &past{T: t}
	tags := func(kind string, n int, at time.Time) map[string]string {
		return map[string]string{"item": b, "kind": kind, "system": "s", "line": "l", "from": fmt.Sprintf("%024X", 0), "end": fmt.Sprintf("%016X", n), "at": fmt.Sprint(at.UnixMilli())}
	}
	p.events = append(p.events, event{at: day(1), add: []engine.Snapshot{{ID: "base", Start: day(1), Tags: tags("base", 1, day(1))}, {ID: "base-truth", Start: day(1), Tags: map[string]string{"for": "base"}}}})
	for n := 2; n < 50; n++ {
		at := day(1 + float64(n)/288)
		p.events = append(p.events, event{at: at, add: []engine.Snapshot{{ID: fmt.Sprint("log", n), Start: at, Tags: tags("log", n, at)}}})
	}
	q := func() *search {
		s := &search{o: Options{Engine: p, Say: func(string) {}}, times: []time.Time{{}}, skip: map[string]bool{}, views: map[int64]*view{}, fine: map[int]bool{}, blind: map[string]bool{}}
		for _, e := range slices.Backward(p.events) {
			s.times = append(s.times, e.at)
		}
		return s
	}
	s := q()
	if pick, err := s.choose(t.Context()); err != nil || pick[b] != 0 || s.blind[b] {
		t.Errorf("멀쩡한데: %v %v %v", pick, s.blind, err)
	}
	p.cut = func(at time.Time) error {
		if !at.IsZero() {
			return engine.ErrCorrupt
		}
		return nil
	}
	s = q()
	if _, err := s.choose(t.Context()); err != nil || !s.blind[b] {
		t.Errorf("%v %v", s.blind, err)
	}
}

// 처음 보인 때에는 조각이 모자라다가 조금 뒤에 다 올라온 사본도, 다 모인 때에서 되살린다.
func TestCopyThatWasNotCompleteAtFirst(t *testing.T) {
	for _, gap := range []float64{0.0001, 0.8} {
		p := &past{T: t}
		p.backup(a, 1)
		id := p.backup(a, 2)
		p.events[1].harm = []string{id}
		p.events = append(p.events, event{at: day(2 + gap).Add(2 * time.Minute), heal: []string{id}})
		p.junk(day(3), 300)
		p.events = append(p.events, event{at: day(4), harm: []string{id}})
		if r := p.run(); len(r) != 1 || !r[0].OK || r[0].Snapshot != id {
			t.Errorf("%v: %+v", gap, r)
		}
	}
}

// 저장소가 열리지 않게 된 뒤에도 사무실이 계속 올렸으면, 열리는 마지막 모습이 맞더라도 다 살렸다고 하지 않는다.
func TestUploadsAfterTheStoreBroke(t *testing.T) {
	for _, after := range []bool{true, false} {
		p := &past{T: t}
		for n := 1; n <= 40; n++ {
			if p.backup(a, n); n > 20 && !after {
				p.events, p.marks = p.events[:20], p.marks[:20]
			}
		}
		p.marks = p.marks[:20]
		for _, e := range p.events {
			p.d.Indexed = append(p.d.Indexed, e.at)
		}
		slices.Reverse(p.d.Indexed)
		p.events = append(p.events, event{at: day(20.5)})
		p.cut = func(at time.Time) error {
			if at.IsZero() || !at.Before(day(20.5)) {
				return engine.ErrCorrupt
			}
			return nil
		}
		if r := p.run(); len(r) != 1 || r[0].OK == after || r[0].Snapshot != a+"@20" {
			t.Errorf("그 뒤에 올린 것 %v: %+v", after, r)
		}
	}
}

// 암호까지 훔친 사람이 새 사본을 지우고 쓰레기를 올려도, 지우기 앞의 모습에서 가장 새것을 찾는다.
func TestDeletedAndReplacedWithJunk(t *testing.T) {
	p := &past{T: t}
	var gone []string
	for n := 1; n <= 30; n++ {
		if id := p.backup(a, n); n > 2 {
			gone = append(gone, id)
		}
	}
	p.events = append(p.events, event{at: day(30.5), del: gone})
	p.events = append(p.events, event{at: day(31), rot: []string{p.backup(a, 31)}})
	if r := p.run(); len(r) != 1 || r[0].OK || r[0].Snapshot != a+"@30" {
		t.Errorf("%+v\n%v", r, p.restores)
	}
}

// 무작위로 망가뜨리고, 모든 모습을 하나하나 다 열어 본 답과 견준다. 폴더와 DB를 섞는다.
// fakeDB 는 DB를 켜지 않고 되살린 것으로 친다. weak에 든 변경 기록은 켜지지 않는 것이다.
func fakeDB(t *testing.T, weak func(log string) bool) {
	old := restoreDB
	t.Cleanup(func() { restoreDB = old })
	restoreDB = func(ctx context.Context, x engine.Session, s dbrescue.Spec) (r dbrescue.Result, err error) {
		for _, id := range []string{s.Truth, s.Log.ID, s.Base.ID} {
			r.Base = id != s.Log.ID
			d, e := engine.NewEmptyDir(filepath.Join(s.Into.Path(), id))
			if e != nil {
				return r, e
			}
			if _, err = x.Restore(ctx, id, "", d, nil); err != nil {
				return
			}
		}
		if r.Base = false; weak != nil && weak(s.Log.ID) {
			r.Odd = true
			return r, errors.New("켜지지 않는다")
		}
		_ = os.WriteFile(filepath.Join(s.Into.Path(), "자료"), nil, 0o600)
		r.AsOf = s.Log.DBAt()
		r.DB = core.DBCompare{Mark: "exact", MarksTried: 1, MarksGot: 1, Reached: true, Tables: 1, ContentEqual: 1, SchemaEqual: true, IndexCheck: "ok", MarkAt: r.AsOf}
		return
	}
}

func TestRandomDamage(t *testing.T) {
	fakeDB(t, nil)
	n := 200
	if testing.Short() {
		n = 60
	}
	behind := 0
	for seed := range n {
		r := rand.New(rand.NewPCG(uint64(seed), 1))
		p := &past{T: t}
		isDB, days := r.IntN(2) == 1, 5+r.IntN(25)
		item := a
		var ids, bases []string
		back := []int{0, 1, 9}[r.IntN(3)] // 새 변경 기록이 앞의 전체 사본 몇 개에도 이어지는가
		if isDB {
			item = b
			ids, bases = p.hourly(days, back)
		} else {
			for k := 1; k <= days; k++ {
				ids = append(ids, p.backup(a, k))
			}
			bases = ids
		}
		end := float64(days) + 1
		what := r.IntN(8)
		when := day(1 + r.Float64()*(end-1))
		switch what {
		case 1: // 가짜 색인
			p.events = append(p.events, event{at: when, harm: slices.Clone(bases)})
		case 2: // 덮기. 흔적이 남는다
			p.events = append(p.events, event{at: when, rot: slices.Clone(bases)})
			p.rotten = []error{nil, engine.ErrUnknown, engine.ErrDenied}[r.IntN(3)] // 제 열쇠로 잠가 덮으면 깨졌다고 하지 않는다
			p.d.Covered, p.d.Times = 9, []time.Time{when.Add(-time.Millisecond)}
			if r.IntN(2) == 1 { // 일찍 덮어 둔 쓸모없는 이름
				p.d.Times = append(p.d.Times, day(0.5+r.Float64()*0.4))
			}
			for range r.IntN(3) * r.IntN(20) { // 그 뒤로도 이것저것 덮었다
				p.d.Times = append(p.d.Times, when.Add(time.Duration(r.Float64()*float64(day(end).Sub(when)))))
			}
			slices.SortFunc(p.d.Times, func(a, b time.Time) int { return b.Compare(a) })
			p.d.Before = p.d.Times[r.IntN(len(p.d.Times))]
		case 3: // 엔진으로 뒤의 것을 지움
			p.events = append(p.events, event{at: day(end), del: slices.Clone(ids[r.IntN(len(ids)):])})
		case 7: // 맨 뒤 전체 사본 몇 개는 못 쓰고, 뒤의 것은 지웠다
			p.events = append(p.events, event{at: began, rot: slices.Clone(bases[len(bases)-min(len(bases)-1, 1+r.IntN(3)):])}, event{at: day(end), del: slices.Clone(ids[r.IntN(len(ids)):])})
		case 6: // 맨 뒤 전체 사본만 처음부터 못 쓴다
			p.events = append(p.events, event{at: began, rot: slices.Clone(bases[len(bases)-1:])})
		case 4: // 뒤의 몇 개는 처음부터 못 쓴다
			p.events = append(p.events, event{at: began, rot: slices.Clone(ids[len(ids)-min(len(ids)-1, r.IntN(9)):])})
		case 5: // 지우고 덮기
			p.events = append(p.events, event{at: when, del: slices.Clone(ids[r.IntN(len(ids)):])}, event{at: day(end), harm: slices.Clone(bases[len(bases)/2:])})
		}
		p.junk(day(end+0.1), r.IntN(200))
		got := p.run()

		// 답: 모든 모습에서, 되살아나는 것 가운데 가장 새것
		q := &search{o: Options{Engine: p}, skip: map[string]bool{}, views: map[int64]*view{}, limit: 1 << 30}
		var best, shown time.Time
		for _, e := range append([]event{{}}, p.events...) {
			v := q.view(t.Context(), e.at)
			s, _ := p.Open(t.Context(), engine.Repo{}, engine.Secrets{}, engine.OpenOpts{At: e.at})
			for _, way := range v.ways[item] {
				ok := true
				for _, id := range way.use {
					ok = ok && !s.(*session).harm[id] && !s.(*session).rot[id]
				}
				if ok && way.t.After(best) {
					best = way.t
				}
			}
			if v.any[item].After(shown) {
				shown = v.any[item]
			}
		}
		g := got[0]
		if best.IsZero() {
			if g.OK || g.same {
				t.Errorf("씨 %d (DB %v, 망가뜨린 법 %d): 되살릴 수 있는 것이 없는데 됐다고 한다. %s", seed, isDB, what, g.Text)
			}
			continue
		}
		switch {
		case !g.same:
			t.Errorf("씨 %d (DB %v, 망가뜨린 법 %d): 되살릴 수 있는데 못 했다. %s", seed, isDB, what, g.Text)
		case g.OK && g.seen.Before(shown.Add(-slack)):
			t.Errorf("씨 %d (DB %v, 망가뜨린 법 %d): %v까지 있었는데 %v를 다 살렸다고 한다", seed, isDB, what, shown, g.seen)
		case g.seen.Before(best.Add(-slack)):
			behind++
			t.Logf("씨 %d (DB %v, 망가뜨린 법 %d): %v 뒤진 것을 골랐다. 되살리기 %d번", seed, isDB, what, best.Sub(g.seen).Round(time.Minute), len(p.restores))
		case what == 0 && !g.OK:
			t.Errorf("씨 %d: 멀쩡한데 %s", seed, g.Text)
		}
		if _, err := os.Stat(g.Path); g.same && err != nil {
			t.Errorf("씨 %d: 살렸다는 폴더가 없다", seed)
		}
	}
	if behind > n/100 {
		t.Errorf("%d번 가운데 %d번은 가장 새것이 아니었다", n, behind)
	}
}

// 저장소의 첫 장(kopia.repository)이 숨겨진 뒤에도 색인이 계속 올라왔으면, "저장소가 없다"를 "아무것도 없었다"로 읽지 않는다.
func TestHiddenHeadIsNotAnEmptyPast(t *testing.T) {
	p := &past{T: t}
	for n := 1; n <= 10; n++ {
		p.backup(a, n)
	}
	p.marks = p.marks[:5]
	for _, e := range p.events {
		p.d.Indexed = append([]time.Time{e.at}, p.d.Indexed...)
	}
	p.d.Hidden, p.d.Before, p.d.Times = 1, day(5.5), []time.Time{day(5.5)}
	p.events = append(p.events, event{at: day(5.5)})
	p.cut = func(at time.Time) error {
		if at.IsZero() || !at.Before(day(5.5)) || at.Before(day(1)) {
			return engine.ErrNoRepo
		}
		return nil
	}
	if r := p.run(); len(r) != 1 || r[0].OK || r[0].Snapshot != a+"@5" || !r[0].same {
		t.Errorf("%+v", r)
	}
}

// 도둑이 제 열쇠로 잠가 덮으면 "깨졌다"가 아니라 "권한이 없다", "모르는 오류"가 나온다. 그래도 앞의 모습에서 살린다.
func TestCoveredWithTheThiefsKey(t *testing.T) {
	for _, e := range []error{engine.ErrUnknown, engine.ErrDenied} {
		for _, head := range []bool{false, true} {
			p := &past{T: t}
			for n := 1; n <= 10; n++ {
				p.backup(a, n)
			}
			p.d.Covered, p.d.Before, p.d.Times = 9, day(10.5), []time.Time{day(10.5)}
			p.events = append(p.events, event{at: day(10.6)})
			if head {
				p.cut = func(at time.Time) error {
					if at.IsZero() || at.After(day(10.5)) {
						return e
					}
					return nil
				}
			} else {
				p.events[len(p.events)-1].harm = []string{a + "@10", a + "@9"}
				n := 0
				p.fail = func(*past, string) error {
					if n++; n == 1 {
						return e
					}
					return nil
				}
			}
			if r := p.run(); len(r) != 1 || !r[0].OK || r[0].Snapshot != a+"@10" {
				t.Errorf("%v 첫 장 %v: %+v", e, head, r)
			}
		}
	}
}

// 오래전에 덮였고 그 뒤의 사본이 모두 거기에 기대고 있어도, 덮기 앞의 것까지 간다.
func TestLongRottenTail(t *testing.T) {
	for _, e := range []error{engine.ErrCorrupt, engine.ErrUnknown, engine.ErrDenied} {
		longTail(t, e)
	}
}

func longTail(t *testing.T, e error) {
	for _, n := range []int{20, 30, 60, 90} {
		for _, left := range []int{1, 2, 3, 5, n / 3} {
			for _, covers := range []int{0, 1, 3, 10, 40} {
				if covers == 0 && e != engine.ErrCorrupt { // 흔적이 없으면 이 컴퓨터를 의심하고 일찍 멈춘다
					continue
				}
				p := &past{T: t}
				bad := map[string]bool{}
				for k := 1; k <= n; k++ {
					if id := p.backup(a, k); k > left {
						bad[id] = true
					}
				}
				for k := range covers {
					p.d.Times = append(p.d.Times, day(float64(n)-float64(k)*float64(n-left-1)/float64(max(covers-1, 1))-0.5))
				}
				if covers > 0 {
					p.d.Covered, p.d.Before = covers, p.d.Times[0]
				}
				p.fail = func(_ *past, id string) error {
					if bad[id] {
						return e
					}
					return nil
				}
				if r := p.run(); !r[0].same || r[0].OK {
					t.Errorf("%d개 가운데 %d개만 성하고 덮은 흔적 %d개: %s %v\n%v", n, left, covers, r[0].Text, r[0].Notes, p.restores)
				} else if r[0].Snapshot != fmt.Sprintf("%s@%d", a, left) {
					t.Logf("%d개 가운데 %d개만 성하고 덮은 흔적 %d개: %s", n, left, covers, r[0].Snapshot)
				}
			}
		}
	}
}

// 되살리기 전에 권하는 때. 항목마다 다른 때에 건드렸으면 저마다 다르다. 가장 급한 항목의 때를 앞에 세운다.
func TestLookProposesAMomentForEachItem(t *testing.T) {
	p := &past{T: t}
	for n := 1; n <= 10; n++ {
		p.backup(a, n)
		p.backup(b, n)
	}
	if m, err := p.search().look(t.Context()); err != nil || !m.Best.IsZero() || len(m.Found) != 2 || len(m.Hints) != 0 || m.Touched {
		t.Fatalf("멀쩡하면 지금이고 할 말이 없다: %+v %v", m, err)
	}
	p.events = append(p.events, event{at: day(5.5), del: []string{b + "@4", b + "@5"}}, event{at: day(10.5), del: []string{a + "@9", a + "@10"}})
	p.d.Hidden, p.d.Before, p.d.Times = 2, day(10.5).Add(-time.Millisecond), []time.Time{day(10.5).Add(-time.Millisecond)}
	q := p.search()
	q.o.Paper.Items = []paper.Item{{ID: a}, {ID: b}}
	m, err := q.look(t.Context())
	if err != nil || !m.Touched || len(m.Found) != 2 || m.Found[0].Item != a || !m.Found[0].At.Equal(m.Best) || len(m.Hints) == 0 {
		t.Fatalf("%+v %v", m, err)
	}
	if m.Best.IsZero() || !m.Best.Before(day(10.5)) || m.Best.Before(day(10)) || !m.Found[1].At.IsZero() {
		t.Errorf("a는 지우기 바로 앞, b는 지금이어야 한다: %+v", m)
	}
	if len(p.restores) != 0 {
		t.Error("보기만 하는데 되살렸다")
	}
}

// 여러 번 되살려 본 시간은 모두 그 항목에 걸린 시간이다. 마지막에 된 것만 재면 목표를 지킨 것처럼 보인다. 보고서에는 정말로 연 때를 적는다.
func TestTimeOfEveryTryCounts(t *testing.T) {
	p := &past{T: t}
	for n := 1; n <= 4; n++ {
		p.backup(a, n)
	}
	p.fail = func(_ *past, id string) error {
		if time.Sleep(200 * time.Millisecond); id != a+"@2" {
			return engine.ErrCorrupt
		}
		return nil
	}
	r := p.run()
	if len(r) != 1 || r[0].Snapshot != a+"@2" || r[0].Total < 0.6 {
		t.Fatalf("%+v", r)
	}
	if l := r[0].Log(core.From{OpenedAt: day(50)}, core.Machine{}); l.Drill == nil || !l.Drill.From.OpenedAt.Equal(r[0].where) || l.Drill.Seconds.Total < 0.6 {
		t.Errorf("%+v", l.Drill)
	}
}

// hourly 는 이레마다 전체 사본, 시간마다 변경 기록을 뜬 DB다. back이 1이면 새 변경 기록이 바로 앞의 전체 사본에도, 더 크면 그만큼 더 앞에도 이어진다.
func (p *past) hourly(days, back int) (logs, bases []string) {
	k := 0
	for w := 0; w*7 < days; w++ {
		from := w * 1000
		for h := 0; h < 7*24 && w*24*7+h < days*24; h++ {
			k++
			at := day(float64(w*7) + float64(h)/24)
			tags := func(kind string) map[string]string {
				return map[string]string{"item": b, "kind": kind, "system": "s", "line": "l", "from": fmt.Sprintf("%024X", map[string]int{"base": from, "log": max(from-1000*back, 0)}[kind]), "end": fmt.Sprintf("%016X", k), "at": fmt.Sprint(at.UnixMilli())}
			}
			e := event{at: at.Add(time.Minute), add: []engine.Snapshot{{ID: fmt.Sprint("log", k), Start: at, Tags: tags("log")}}}
			logs = append(logs, fmt.Sprint("log", k))
			if h == 0 {
				id := fmt.Sprint("base", w)
				bases = append(bases, id)
				e.add = append(e.add, engine.Snapshot{ID: id, Start: at, Tags: tags("base")}, engine.Snapshot{ID: id + "-truth", Start: at, Tags: map[string]string{"for": id}})
				p.marks = append(p.marks, s3.Mark{At: at.Add(2 * time.Minute), Copies: []core.SnapRef{{Item: b, Snapshot: id, AsOf: at, Kind: "base"}}})
			} else {
				e.del = []string{fmt.Sprint("log", k-1)}
			}
			p.events = append(p.events, e)
		}
	}
	return
}

// 켜지지 않는 변경 기록이 이어져도, 마지막 전체 사본에 이어지는 것이 모두 그래도(여기서는 엿새) 그 앞의 멀쩡한 것까지 간다. 그 앞으로 이틀까지 걸쳐도 간다.
// 그보다 앞까지 다 안 켜지면 몇 번만 해 보고(큰 자료를 여섯 번까지) 다음에 할 일을 말한다.
func TestLogsThatDoNotStart(t *testing.T) {
	for _, bad := range []int{1, 2, 4, 10, 40, 72, 130, 143, 144, 145, 150, 168, 190, 1000} {
		p := &past{T: t}
		logs, _ := p.hourly(20, 1)
		first := max(len(logs)-bad, 0)
		fakeDB(t, func(id string) bool { return slices.Index(logs, id) >= first })
		r := p.run()[0]
		if bad < len(logs) && (!r.same || r.OK || !r.taken.Before(day(20))) {
			t.Errorf("뒤의 %d개가 안 켜짐: %s %v %v", bad, r.Text, r.Notes, p.restores)
		}
		if bad >= len(logs) && (r.same || len(p.restores) > 12 || !strings.Contains(strings.Join(r.Notes, " "), "--before")) {
			t.Errorf("모두 안 켜짐: %s %v %v", r.Text, r.Notes, p.restores)
		}
	}
}

// 뒤의 전체 사본이 여럿 못 쓰거나 그 기록표만 못 읽어도, 앞의 전체 사본에 가장 새 변경 기록을 이어 가장 새 자료까지 간다. 일찍 덮어 둔 쓸모없는 이름이 있어도 그렇다.
func TestManyBadBases(t *testing.T) {
	for _, k := range []int{19, 29, 39, 11, 21, 31} { // 못 쓰는 전체 사본의 수, 변경 기록이 이어지는 앞의 전체 사본의 수
		bad, back := k/10, k%10
		for _, truth := range []bool{false, true} {
			for _, decoy := range []bool{false, true} {
				p := &past{T: t}
				logs, bases := p.hourly(34, back)
				fakeDB(t, nil)
				rot := slices.Clone(bases[len(bases)-bad:])
				if truth {
					for i := range rot {
						rot[i] += "-truth"
					}
				}
				p.events = append(p.events, event{at: began, rot: rot})
				if decoy {
					p.d.Covered, p.d.Before, p.d.Times = 1, day(0.7), []time.Time{day(0.7)}
				}
				if r := p.run()[0]; !r.same || r.AsOf.Before(day(min(33.9, float64(28-7*(bad-1-back))-0.1))) {
					t.Errorf("못 쓰는 전체 사본 %d개(기록표만 %v), 가짜 흔적 %v: 이어짐 "+fmt.Sprint(back)+" %v까지 %s %v (변경 기록 %d개)", bad, truth, decoy, r.AsOf.Sub(began).Hours()/24, r.Text, p.restores, len(logs))
				}
			}
		}
	}
}

// 이 컴퓨터의 디스크 탓을 저장소 탓으로 알고 큰 자료를 끝없이 받지 않는다. 다친 항목 때문에 멀쩡한 항목을 의심하지도 않는다.
func TestUnnamedFaultStopsSoon(t *testing.T) {
	for _, e := range []error{engine.ErrUnknown, engine.ErrDenied} {
		p := &past{T: t}
		for n := 1; n <= 90; n++ {
			p.backup(a, n)
			p.backup(b, n)
		}
		p.fail = func(_ *past, id string) error {
			if strings.HasPrefix(id, a) && !strings.HasSuffix(id, "-truth") {
				return e
			}
			return nil
		}
		r := p.run()
		if len(p.restores) > 5 {
			t.Errorf("%v: %d번 되살렸다", e, len(p.restores))
		}
		for _, x := range r {
			if x.Item == a && (x.OK || !strings.Contains(strings.Join(x.Notes, " "), "이 컴퓨터의 디스크나 권한")) || x.Item == b && !x.OK {
				t.Errorf("%v: %s %s %v", e, x.Item, x.Text, x.Notes)
			}
		}
	}
}

// 줄이 끊겨 같은 사본을 다시 받은 시간도 걸린 시간이다.
func TestTimeOfRetriesCounts(t *testing.T) {
	defer func(d time.Duration) { pause = d }(pause)
	pause = time.Millisecond
	p := &past{T: t}
	p.backup(a, 1)
	n := 0
	p.fail = func(*past, string) error {
		if time.Sleep(200 * time.Millisecond); n < 2 {
			n++
			return engine.ErrUnreachable
		}
		return nil
	}
	if r := p.run(); len(r) != 1 || r[0].Snapshot != a+"@1" || n != 2 || r[0].Total < 0.6 {
		t.Fatalf("%d %+v", n, r)
	}
}

// 진짜 재해의 결과도 훈련과 같은 잣대로 본다. 틀린 DB를 "일부만"이라 하고 목표 안에 되살아났다고 하면 안 된다.
func TestLogIsAsStrictAsADrill(t *testing.T) {
	good := core.DBCompare{Mark: "exact", Tables: 2, ContentEqual: 2, SchemaEqual: true, Reached: true, IndexCheck: "ok", MarksTried: 1, MarksGot: 1}
	log := func(m core.DBCompare) core.ItemLog {
		return Result{Item: "i_1", Name: "DB", Kind: "db", Snapshot: "k1", AsOf: day(1), OK: true, DB: &m, Fetch: 1, Total: 2, Done: day(2)}.Log(core.From{Store: "s"}, core.Machine{})
	}
	if l := log(good); l.Drill.Result != core.ResOK || l.Ready.IsZero() {
		t.Fatalf("%+v %+v", l, l.Drill)
	}
	for name, spoil := range map[string]func(m *core.DBCompare){
		"표의 구조가 다름":    func(m *core.DBCompare) { m.SchemaEqual = false },
		"부탁한 지점에 못 닿음": func(m *core.DBCompare) { m.Reached = false },
		"색인이 깨짐":       func(m *core.DBCompare) { m.IndexCheck = "failed" },
		"내용이 다름":       func(m *core.DBCompare) { m.ContentEqual, m.Mismatch = 1, 1 },
	} {
		m := good
		spoil(&m)
		if l := log(m); l.Drill.Result != core.ResMismatch || !l.Ready.IsZero() {
			t.Errorf("%s: %s %v", name, l.Drill.Result, l.Ready)
		}
	}
}

// 이 컴퓨터에 PostgreSQL이 없어 켜 보지도 못한 것을 "원본과 다름"이라고 하면, 재해 날에 백업이 망가진 줄 안다.
func TestLogOfAnErrorIsNotAMismatch(t *testing.T) {
	r := Result{Item: "i_1", Name: "DB", Kind: "postgres", Snapshot: "k1", AsOf: day(1), DB: &core.DBCompare{}, Fetch: 1, Done: day(2), err: errors.New("PostgreSQL이 없습니다")}
	if l := r.Log(core.From{Store: "s"}, core.Machine{}); l.Drill.Result != core.ResFailed || !l.Ready.IsZero() || l.OK {
		t.Errorf("%+v %s", l, l.Drill.Result)
	}
	r.DB.Mismatch = 1
	if l := r.Log(core.From{Store: "s"}, core.Machine{}); l.Drill.Result != core.ResMismatch {
		t.Error(l.Drill.Result)
	}
}
