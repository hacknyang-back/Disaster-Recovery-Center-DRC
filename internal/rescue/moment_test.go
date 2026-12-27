package rescue

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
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
}

type past struct {
	*testing.T
	events   []event
	marks    []s3.Mark
	d        s3.Damage
	names    map[string]string // 항목의 이름
	restores []string
	fail     func(p *past, id string) error // 되살릴 때 내는 오류
	src      string
}

type session struct {
	engine.Session
	p    *past
	all  []engine.Snapshot
	harm map[string]bool
}

func (p *past) Info(context.Context) (engine.Info, error)                 { return engine.Info{}, nil }
func (p *past) Create(context.Context, engine.Repo, engine.Secrets) error { return nil }
func (p *past) Open(_ context.Context, _ engine.Repo, _ engine.Secrets, o engine.OpenOpts) (engine.Session, error) {
	s := &session{p: p, harm: map[string]bool{}}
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
		if err = os.WriteFile(filepath.Join(d.Path(), "자료"), []byte(id), 0o600); err != nil {
			return
		}
	}
	if s.harm[id] {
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

func (p *past) run() []Result {
	p.Helper()
	slices.SortStableFunc(p.events, func(a, b event) int { return a.at.Compare(b.at) })
	slices.SortStableFunc(p.marks, func(a, b s3.Mark) int { return b.At.Compare(a.At) })
	o := Options{Engine: p, Paper: paper.Paper{Password: "x", Store: paper.Place{Kind: "s3", Bucket: "b"}}, Say: func(string) {}}
	q := &search{o: o, marks: p.marks, d: p.d, times: []time.Time{{}}, views: map[int64]*view{}, fine: map[int]bool{}}
	var l []time.Time
	for _, e := range p.events {
		l = append(l, e.at)
	}
	for _, m := range p.marks {
		l = append(l, m.At)
	}
	l = append(l, p.d.Times...)
	slices.SortFunc(l, func(a, b time.Time) int { return b.Compare(a) })
	q.times = append(q.times, slices.CompactFunc(l, time.Time.Equal)...)
	into, err := engine.NewEmptyDir(filepath.Join(p.TempDir(), "새"))
	if err != nil {
		p.Fatal(err)
	}
	t0 := time.Now()
	out, err := run(p.Context(), o, q, into)
	if err != nil {
		p.Fatal(err)
	}
	p.Logf("때 %d개: 모습 %d번, 조각 확인 %d번, 되살리기 %d번, %s", len(q.times), len(q.views), len(q.fine), len(p.restores), time.Since(t0).Round(time.Millisecond))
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
			q := &search{o: Options{Engine: p, Say: func(string) {}}, marks: p.marks, times: []time.Time{{}}, views: map[int64]*view{}, fine: map[int]bool{}}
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
				if strings.HasSuffix(id, "-truth") || id == a+"@1" {
					return nil
				}
				switch n++; n {
				case 1:
					return engine.ErrCorrupt
				case 2:
					return engine.ErrFull
				}
				return second
			}
			r := p.run()
			if len(r) != 1 || r[0].OK || r[0].Snapshot != a+"@1" || r[0].Path == "" {
				t.Fatalf("%+v\n%v", r, p.restores)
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
