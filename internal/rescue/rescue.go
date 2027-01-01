// Package rescue 는 새 컴퓨터에서 복구 종이의 값만으로 되살린다. 노아의 옛 설정도, 기록도, 켜져 있는 일꾼도 쓰지 않는다.
// 빈 폴더에만 쓴다. 원래 자리로 옮기는 일은 사람이 한다.
package rescue

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/dbrescue"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/drill"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/manifest"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/paper"
)

type Options struct {
	Snapshot string // 지정하면 그 폴더 사본만 열고 다른 시점으로 넘어가지 않는다
	Free     func(string) (int64, error)
	Paper    paper.Paper
	Engine   engine.Engine
	Into     string            // 없는 폴더이거나 빈 폴더
	Item     string            // 비우면 모두
	Before   time.Time         // 이 시각까지의 사본만. 공격을 받았으면 그 전으로
	At       time.Time         // DB를 이 시각까지 되돌린다
	Host     drill.Host        // DB를 켜 볼 칸. 비우면 DB는 받지 않는다
	Bins     map[string]string // DB 종류마다의 프로그램 폴더와, 백업 도구(xtrabackup)의 폴더. 없으면 찾는다
	Say      func(line string) // 지금 하는 일
}

type Result struct {
	Item     string           `json:"item"`
	Name     string           `json:"name"`
	Kind     string           `json:"kind"`
	Path     string           `json:"path"`
	Snapshot string           `json:"snapshot"`
	AsOf     time.Time        `json:"as_of"`
	Fetch    float64          `json:"fetch"`
	Compare  float64          `json:"compare"`
	Files    core.FileCompare `json:"files"`
	Missing  []string         `json:"missing,omitempty"`
	Bytes    int64            `json:"bytes"`
	OK       bool             `json:"ok"`
	Text     string           `json:"text"`
	DB       *core.DBCompare  `json:"db,omitempty"`
	Rows     int64            `json:"rows,omitempty"`
	Replay   float64          `json:"replay,omitempty"` // DB를 켜고 변경 기록을 다시 돌린 시간
	Start    string           `json:"start,omitempty"`  // DB를 켜는 명령
	Notes    []string         `json:"notes,omitempty"`
	Goal     core.Goal        `json:"goal"`            // 백업할 때 정해 둔 목표. 저장소 안의 기록에서 읽는다
	Total    float64          `json:"total,omitempty"` // 이 항목을 시작해서 끝낼 때까지
	Done     time.Time        `json:"done,omitzero"`

	taken time.Time // 이 사본을 뜬 때
	nth   string
	rank  int
	again bool  // 저장소가 다친 것이라, 다른 때의 모습으로 열면 될 수도 있다
	loose bool  // 자료는 다 받았지만 원본 기록표를 못 읽었다
	same  bool  // 원본의 기록과 견줬고 다른 것이 없었다
	lost  error // 기록표를 못 읽은 까닭
	part  tried // DB에서 못 쓰는 것이 전체 사본인가
	err   error
	where time.Time // 어느 때의 모습에서 되살렸나
	seen  time.Time // 이것을 되살린 모습에서 보이던 가장 새 자료의 때
}

// Log 는 결과를 훈련 기록의 한 줄로 바꾼다. 보고서는 이것만 본다.
func (r Result) Log(from core.From, m core.Machine) core.ItemLog {
	l := core.ItemLog{Item: r.Item, Name: r.Name, Goal: r.Goal, OK: r.OK, Text: r.Text, Path: r.Path, Run: r.Start, Notes: r.Notes}
	if r.Snapshot == "" {
		return l
	}
	from.Snapshot, from.AsOf, from.OpenedAt = r.Snapshot, r.AsOf, r.where // 사람이 고른 때가 아니라 정말로 연 때를 적는다
	d := core.Drill{Format: core.FormatDrill, Item: r.Item, Kind: "folder", Scope: "full", From: from, Start: r.Done.Add(-time.Duration(r.Total * float64(time.Second))), End: r.Done, By: "disaster", Goal: r.Goal, Machine: m,
		Isolation: core.Isolation{Network: "open", ProdWrite: "unknown"}, Data: core.DataSize{Files: r.Files.Total, Bytes: r.Bytes, Rows: r.Rows}, Missing: r.Missing,
		Seconds: core.Seconds{Fetch: r.Fetch, Replay: r.Replay, Compare: r.Compare, Total: r.Total}, Result: core.ResPartial}
	if r.DB != nil {
		d.Kind, d.DB, d.Data.Files = "db", r.DB, 0
	} else {
		d.Files = &r.Files
	}
	// 훈련과 같은 잣대로 본다. 표의 구조가 다르거나, 부탁한 지점에 닿지 못했거나, 색인이 깨진 것도 "일부만"이 아니라 다른 것이다
	switch bad := slices.ContainsFunc(core.Truth(d), func(x core.Reason) bool { return x.State == core.Fail }); {
	case r.err != nil && (r.DB == nil || r.DB.Mismatch == 0) && r.Files.Mismatch+r.Files.Missing == 0 && len(r.Missing) == 0:
		d.Result = core.ResFailed // 켜 보지도 못했으면 원본과 다른 것이 아니라 모르는 것이다
	case bad:
		d.Result = core.ResMismatch
	case r.OK:
		d.Result = core.ResOK
	}
	if r.err == nil && r.Fetch > 0 && d.Result != core.ResMismatch { // 받지도 못했으면 쓸 수 있는 것이 아니다. 다르게 나온 것도 그렇다
		l.Ready = r.Done
	}
	l.Drill = &d
	return l
}

// since 는 앞서 해 본 것이 시작한 때부터 걸린 시간으로 고친다.
func (r *Result) since(old Result) {
	r.Total = r.Done.Sub(old.Done).Seconds() + old.Total
}

// newer 는 더 새 자료인가다. DB는 같은 전체 사본에 이어지는 변경 기록이 다를 수 있다.
func (r Result) newer(than Result) bool {
	if !r.seen.Equal(than.seen) {
		return r.seen.After(than.seen)
	}
	return r.taken.After(than.taken)
}

// Run 은 항목을 순위대로 하나씩 되살리고 견준다. 하나가 안 돼도 나머지를 계속한다.
func validate(o Options) error {
	// 복구 정보가 없으면 새 폴더도 만들지 않고, 빈 경로로 저장소를 찾지 않는다.
	p0 := o.Paper
	if p0.Password == "" || p0.Store.Bucket == "" && p0.Store.Path == "" ||
		(p0.Store.Kind == "s3" || p0.Store.Bucket != "") && (p0.Store.Bucket == "" || p0.Store.Endpoint == "" || p0.AccessKey == "" || p0.SecretKey == "") {
		return errors.New("복구 종이의 저장소 주소와 자료 암호를 확인하세요. 다른 장소 사본은 읽기 열쇠도 필요합니다")
	}
	return nil
}

// Catalog는 지금 열리는 폴더 사본 중 기록표가 연결된 후보만 보여준다.
// 목록 조회는 내용 검증도, 과거 저장소의 조사도 아니다.
func Catalog(ctx context.Context, o Options) ([]engine.Snapshot, error) {
	if err := validate(o); err != nil {
		return nil, err
	}
	p := &search{o: o}
	defer p.close()
	_, all, err := p.open(ctx, time.Time{})
	if err != nil {
		return nil, err
	}
	truth := drill.Truths(all)
	var result []engine.Snapshot
	for _, s := range all {
		id := s.Tags["item"]
		if s.Tags["kind"] == "folder" && core.ValidID(id) && (o.Item == "" || id == o.Item) && truth[s.ID] != "" {
			result = append(result, s)
		}
	}
	slices.SortFunc(result, func(a, b engine.Snapshot) int { return b.Start.Compare(a.Start) })
	if len(result) == 0 {
		return nil, errors.New("기록표가 연결된 폴더 사본이 없습니다")
	}
	return result, nil
}

func Run(ctx context.Context, o Options) (out []Result, err error) {
	if err := validate(o); err != nil {
		return nil, err
	}
	if o.Snapshot != "" && (!o.Before.IsZero() || !o.At.IsZero()) {
		return nil, errors.New("사본 번호와 시각 중 하나만 고르세요")
	}
	if o.Say == nil {
		o.Say = func(string) {}
	}
	into, err := engine.NewEmptyDir(o.Into)
	if err != nil {
		return nil, err
	}
	o.Say("종이에 적힌 곳을 엽니다")
	p, err := newSearch(ctx, o)
	if err != nil {
		return nil, err
	}
	if o.Snapshot != "" {
		defer p.close()
		x, all, err := p.open(ctx, time.Time{})
		if err != nil {
			return nil, err
		}
		out, _, err = pass(ctx, x, all, 1, o, into, func(string) bool { return true }, nil)
		return out, err
	}
	return run(ctx, o, p, into)
}

// Moment 는 되살리기 전에 보이는 것이다. 사람이 때를 고르는 데 쓴다.
type Moment struct {
	Best    time.Time   // 가장 급한 항목의 가장 새 자료가 보이는 모습. 비었으면 지금
	Found   []core.Seen // 되살릴 사본이 있는 항목들
	Touched bool        // 누가 저장소를 건드렸다
	Hints   []core.Hint
}

// Look 은 되살리지 않고, 항목마다 가장 새 자료가 보이는 때만 찾는다. 되살리는 길과 같은 규칙으로 고른다.
func Look(ctx context.Context, o Options) (m Moment, err error) {
	if o.Say == nil {
		o.Say = func(string) {}
	}
	p, err := newSearch(ctx, o)
	if err != nil {
		return m, err
	}
	return p.look(ctx)
}

func (p *search) look(ctx context.Context) (m Moment, err error) {
	defer p.close()
	pick, err := p.choose(ctx)
	if err != nil {
		return m, err
	}
	items := p.o.Paper.Items
	rank := func(id string) int {
		if i := slices.IndexFunc(items, func(x paper.Item) bool { return x.ID == id }); i >= 0 {
			return i
		}
		return len(items)
	}
	ids := slices.SortedFunc(maps.Keys(pick), func(a, b string) int {
		return cmp.Or(rank(a)-rank(b), strings.Compare(a, b))
	})
	m.Touched = p.d.Any()
	for n, id := range ids {
		at := p.times[pick[id]].UTC()
		if at.IsZero() {
			at = time.Time{}
		}
		if m.Found = append(m.Found, core.Seen{Item: id, At: at}); n == 0 {
			m.Best = at
		}
		if why := p.why(pick[id]); why != "" && !slices.ContainsFunc(m.Hints, func(h core.Hint) bool { return h.At.Equal(at) }) {
			m.Hints = append(m.Hints, core.Hint{At: at, Why: strings.Replace(why, "열었습니다", "열면 가장 새 자료가 보입니다", 1)})
		}
	}
	if p.doubt != "" {
		m.Hints = append(m.Hints, core.Hint{At: m.Best, Why: p.doubt})
	}
	return m, nil
}

func run(ctx context.Context, o Options, p *search, into engine.EmptyDir) (out []Result, err error) {
	defer p.close()
	pick, err := p.choose(ctx)
	if err != nil {
		return nil, err
	}
	groups := map[int]bool{0: true} // 고르지 못한 항목도 지금 모습부터 해 본다. 끝까지 저장되지 않은 사본이라도 없는 것보다는 낫다
	for _, i := range pick {
		groups[i] = true
	}
	var known []core.Item
	for _, it := range o.Paper.Items {
		known = append(known, core.Item{ID: it.ID, Name: it.Name, Kind: it.Kind})
	}
	round := 0
	once := func(i int, need func(id string) bool) ([]Result, error) {
		x, all, err := p.open(ctx, p.times[i])
		if err != nil {
			return nil, err
		}
		l, items, err := pass(ctx, x, all, round, o, into, need, p.skip)
		if round++; err != nil && len(l) == 0 {
			return nil, err
		}
		known = append(known, items...)
		for k := range l {
			l[k].where = p.times[i]
			l[k].seen = p.view(ctx, p.times[i]).newest[l[k].Item]
			if why := p.why(i); why != "" {
				l[k].Notes = append(l[k].Notes, why)
			}
		}
		return l, nil
	}
	drop := func(r Result) { // 우리가 이번에 만든 폴더만 지운다. 견줘서 맞은 것은 더 새것도 맞았을 때만 지운다
		if r.Path == "" {
			return
		}
		_ = filepath.WalkDir(r.Path, func(p string, e fs.DirEntry, err error) error { // 되살린 폴더의 권한 때문에 못 지울 수 있다. 링크는 따라가지 않는다
			if e != nil && e.IsDir() {
				_ = os.Chmod(p, 0o700)
			}
			return nil
		})
		if err := os.RemoveAll(r.Path); err != nil {
			o.Say("되살리다 만 폴더를 지우지 못했습니다: " + r.Path)
		}
	}
	look := func(i int, need func(id string) bool) ([]Result, error) { // 줄이 끊긴 것은 저장소가 다친 것이 아니다. 같은 모습으로 다시 한다
		l, err := once(i, need)
		for k := range l {
			for try := 1; errors.Is(l[k].err, engine.ErrUnreachable) && try < 3 && wait(ctx, try); try++ {
				old := l[k]
				if m, _ := once(i, func(id string) bool { return id == old.Item }); len(m) == 1 {
					drop(old)
					l[k] = m[0]
					l[k].since(old)
				}
			}
		}
		return l, err
	}
	var first error
	from, shut := map[string]int{}, map[string]error{}
	for _, i := range slices.Sorted(maps.Keys(groups)) {
		l, err := look(i, func(id string) bool {
			k, ok := pick[id]
			_, done := from[id]
			return !done && (!ok || k == i)
		})
		if ctx.Err() != nil { // 멈춰도, 여기까지의 결과는 끝까지 한 것과 같은 잣대로 말한다
			out = append(out, l...)
			p.finish(out)
			return out, ctx.Err()
		}
		if err != nil {
			for id, k := range pick {
				if k == i {
					shut[id] = err
				}
			}
			if first == nil {
				first = err
			}
		}
		for _, r := range l {
			from[r.Item] = i
		}
		out = append(out, l...)
	}
	slices.SortStableFunc(out, func(a, b Result) int { return a.rank - b.rank })
	for k := range out { // 저장소가 다쳐서 되살아나지 않은 것은 앞의 모습에서 다시 해 본다
		id := out[k].Item
		if !out[k].again || len(p.times) == 1 {
			continue
		}
		o.Say(out[k].Name + ": 되살아나지 않아 저장소의 앞선 모습을 찾습니다")
		// 가장 나은 것 하나를 남긴다. 더 나은 것이 생겼을 때만 앞의 것을 지운다
		rank := func(r Result) int {
			switch {
			case r.Path == "":
				return 0
			case r.err != nil: // 받다 만 것
				return 1
			case r.same:
				return 4
			case r.loose: // 다 받았지만 못 견준 것
				return 3
			}
			return 2 // 견줬더니 다른 것
		}
		began, spent := time.Now(), out[k].Total
		var spare *Result // 다 받은 더 새것은, 견줘서 맞은 옛것을 찾아도 지우지 않고 어디 있는지 말한다
		keep := func(r Result) {
			win, lose := out[k], r
			if a, b := rank(r), rank(win); a > b || a == b && r.newer(win) {
				win, lose = r, win
			}
			if out[k] = win; rank(lose) == 3 && lose.newer(win) && (spare == nil || lose.newer(*spare)) {
				if spare != nil {
					drop(*spare)
				}
				spare = &lose
				return
			}
			drop(lose)
		}
		vague, most := 0, 3 // 까닭을 모르는 실패가 이어진 횟수. 누가 덮은 흔적이 있으면 도둑이 제 열쇠로 잠근 것이기 쉬우니 끝까지 해 본다
		if p.d.Any() {
			most = maxTries + 2 // 한도가 먼저 온다
		}
		murky := func(r Result) bool {
			e := cmp.Or(r.err, r.lost)
			if e == nil || errors.Is(e, engine.ErrCorrupt) || r.part == odd {
				vague = 0
				return false
			}
			vague++
			return vague >= most
		}
		murky(out[k])
		short := p.retry(ctx, id, from[id], out[k].part, func() bool { return rank(out[k]) >= 3 }, func(i int) tried {
			run := func() (r Result, ok bool) {
				l, _ := look(i, func(x string) bool { return x == id })
				if len(l) == 1 {
					return l[0], true
				}
				return
			}
			r, ok := run()
			if ok && errors.Is(r.err, engine.ErrFull) && rank(out[k]) == 1 { // 받다 만 것이 자리를 차지하고 있다
				drop(r)
				drop(out[k])
				out[k].Path = ""
				r, ok = run()
			}
			switch {
			case !ok:
				return broken
			case r.err != nil && !r.again:
				drop(r)
				out[k].Notes = append(out[k].Notes, "다른 때의 모습으로도 해 봤지만 여기에서 막혔습니다: "+r.err.Error())
				return stuck
			}
			keep(r)
			if murky(r) { // 저장소가 아니라 이 컴퓨터의 디스크나 권한 탓이기 쉽다. 큰 자료를 끝없이 받지 않는다
				out[k].Notes = append(out[k].Notes, fmt.Sprintf("깨졌다는 말 없이 %d번 이어서 안 돼 그만 찾았습니다. 이 컴퓨터의 디스크나 권한 탓일 수 있습니다. 멀쩡하던 때를 알면 --before로 적어 보세요: %v", vague, cmp.Or(r.err, r.lost)))
				return stuck
			}
			switch {
			case r.same:
				return back
			case errors.Is(r.lost, engine.ErrFull) || errors.Is(r.lost, engine.ErrUnreachable):
				return stuck
			}
			return r.part
		})
		if spare != nil && !spare.newer(out[k]) {
			drop(*spare)
		} else if spare != nil {
			out[k].Notes = append(out[k].Notes, fmt.Sprintf("더 새 사본(%s)도 되살렸지만 원본 기록표가 없어 맞는지 확인하지 못했습니다: %s", core.Stamp(spare.taken), spare.Path))
		}
		out[k].Total, out[k].Done = spent+time.Since(began).Seconds(), time.Now().UTC() // 안 된 것까지 다 이 항목에 걸린 시간이다
		if ctx.Err() != nil {
			p.finish(out)
			return out, ctx.Err()
		}
		if short != "" {
			out[k].Notes = append(out[k].Notes, short)
		}
	}
	if len(out) == 0 {
		if first == nil {
			first = errors.New("되살릴 사본이 없습니다")
		}
		if p.d.Any() {
			first = fmt.Errorf("%w\n%s. --before로 다른 시각을 적어 보세요", first, p.why(0))
		}
		return nil, first
	}
	p.finish(out)
	for _, m := range p.marks { // 완료 표시에만 남은 항목도 있다
		for _, q := range m.Copies {
			if kind := q.Kind; kind != engine.KindLog && !slices.ContainsFunc(known, func(x core.Item) bool { return x.ID == q.Item }) {
				if kind == "base" {
					kind = "postgres"
				}
				known = append(known, core.Item{ID: q.Item, Kind: kind})
			}
		}
	}
	for _, it := range known { // 받은 것만 보여 주면 모두 살린 줄 안다
		if (o.Item == "" || o.Item == it.ID) && !slices.ContainsFunc(out, func(r Result) bool { return r.Item == it.ID }) {
			text := "사본이 없습니다. 되살리지 못했습니다"
			if e := shut[it.ID]; e != nil {
				text = "되살리지 못했습니다: " + e.Error()
			}
			out = append(out, Result{Item: it.ID, Name: it.Label(), Kind: it.Kind, Text: text})
		}
	}
	return out, nil
}

// finish 는 되살린 것끼리 같아도 "됐다"고 하면 안 되는 때를 가린다. 더 새 것이 있었으면 다 살린 것이 아니다.
func (p *search) finish(out []Result) {
	for i := range out {
		r := &out[i]
		doubt := p.doubt
		for _, v := range p.views {
			if v.who[""] || v.who[r.Item] { // 다른 항목을 찾다가 못 연 모습은 이 항목의 일이 아니다
				p.blind[r.Item] = p.blind[r.Item] || p.dark(v, r.where)
			}
		}
		if doubt == "" && p.blind[r.Item] {
			doubt = "더 새 자료가 있었는지는 다 보지 못했습니다: 저장소의 지난 모습 가운데 열지 못한 것이 있습니다"
		}
		if doubt != "" {
			if r.Notes = append(r.Notes, doubt); r.OK {
				r.OK, r.Text = false, r.Text+". 그러나 더 새 자료가 있었는지는 알 수 없습니다"
			}
			continue
		}
		got := r.AsOf
		for _, t := range []time.Time{r.seen, r.taken} {
			if t.After(got) && (r.Kind == "folder" || t.Equal(r.seen)) {
				got = t
			}
		}
		// 이번에 연 모습 어디에든 더 새 자료가 보였으면, 되살린 것이 멀쩡해도 다 살린 것이 아니다
		var t time.Time
		for _, v := range p.views {
			if n := v.any[r.Item]; n.After(r.seen.Add(slack)) && n.After(r.taken) && n.After(t) {
				t = n
			}
		}
		if r.OK && !t.IsZero() {
			r.OK, r.Text = false, r.Text+fmt.Sprintf(". 그러나 %s까지의 더 새 자료가 저장소에 보였는데, 되살리지 못했거나 맞는지 확인하지 못했습니다", core.Stamp(t))
		}
		for _, m := range p.marks {
			for _, q := range m.Copies {
				if q.Item == r.Item && q.Snapshot != r.Snapshot && got.Before(q.AsOf.Add(-slack)) && q.AsOf.After(t) && (q.Kind == "folder" || p.o.At.IsZero()) {
					t = q.AsOf
				}
			}
		}
		if r.OK && !t.IsZero() {
			r.OK, r.Text = false, r.Text+fmt.Sprintf(". 그러나 %s까지의 더 새 자료가 다른 장소에 있었다고 적힌 표시가 있는데 찾지 못했습니다. 누가 올린 거짓 표시일 수도 있습니다", core.Stamp(t))
		}
	}
}

// pass 는 저장소를 연 모습 하나에서 되살린다. n은 몇 번째 모습인가다.
func pass(ctx context.Context, x engine.Session, all []engine.Snapshot, n int, o Options, into engine.EmptyDir, need func(id string) bool, skip map[string]bool) (out []Result, known []core.Item, err error) {
	// 시계가 앞으로 갔을 때 뜬 사본은 언제나 가장 새 것처럼 보인다. 지금보다 뒤의 사본은 다른 것이 없을 때만 쓴다
	limit := time.Now().Add(5 * time.Minute)
	truth := drill.Truths(all)
	last := map[string]engine.Snapshot{}
	better := func(s, than engine.Snapshot) bool {
		if than.ID == "" {
			return true
		}
		if x, y := sound(all, truth, s, o.At), sound(all, truth, than, o.At); x != y {
			return x
		}
		if x, y := truth[s.ID] != "", truth[than.ID] != ""; x != y {
			return x
		}
		if x, y := s.Start.After(limit), than.Start.After(limit); x != y {
			return y
		}
		return !s.Start.Before(than.Start)
	}
	passed := map[string][]string{} // 쓰지 않고 지나친 더 새 사본
	var folders []engine.Snapshot
	for _, s := range all {
		id := s.Tags["item"]
		if o.Snapshot != "" && (s.ID != o.Snapshot || s.Tags["kind"] != "folder" || truth[s.ID] == "") {
			continue
		}
		if !core.ValidID(id) || !need(id) || s.Tags["kind"] != "folder" && s.Tags["kind"] != "base" || s.Tags["kind"] == "base" && !o.At.IsZero() && !s.DBAt().Before(o.At) || o.Item != "" && o.Item != id || !o.Before.IsZero() && s.Start.After(o.Before) {
			continue
		}
		if folders = append(folders, s); !skip[s.ID] && better(s, last[id]) {
			last[id] = s
		}
	}
	for _, s := range folders {
		id := s.Tags["item"]
		if s.Start.After(last[id].Start) {
			why := "끝까지 저장되지 않아"
			switch {
			case skip[s.ID]:
				why = "되살려 보니 못 쓰는 것이라"
			case truth[s.ID] != "" && !sound(all, truth, s, o.At):
				why = "이어지는 변경 기록이 없어"
			case truth[s.ID] != "":
				why = "지금보다 뒤의 시각이 적혀 있어"
			}
			passed[id] = append(passed[id], fmt.Sprintf("더 새 사본(%s)은 %s 쓰지 않았습니다", core.Stamp(s.Start), why))
		}
	}
	if len(last) == 0 && !o.At.IsZero() {
		return nil, nil, errors.New("그 시각보다 앞서 뜬 DB 전체 사본이 없습니다. 더 늦은 시각을 고르거나 --at을 빼 보세요")
	}
	if len(last) == 0 {
		return nil, nil, errors.New("되살릴 사본이 없습니다")
	}
	if o.Free != nil {
		var need int64 = 64 << 20
		for _, s := range last {
			if s.Bytes < 0 || s.Bytes > 1<<63-1-need {
				return nil, nil, errors.New("복원 크기를 계산할 수 없습니다")
			}
			need += s.Bytes
		}
		free, err := o.Free(into.Path())
		if err != nil {
			return nil, nil, err
		}
		o.Say(fmt.Sprintf("자료와 여유분에 필요한 공간 %d바이트 · 남은 공간 %d바이트", need, free))
		if free < need {
			return nil, nil, errors.New("복원 공간이 부족합니다. 여유 있는 곳에 새 폴더를 선택하세요")
		}
	}
	notes := filepath.Join(into.Path(), "노아-기록"+nth(n))
	if err := os.Mkdir(notes, 0o700); err != nil {
		return nil, nil, err
	}
	// 종이를 만든 뒤에 더한 항목도 있을 수 있다. 저장소에 있는 것을 모두 되살린다
	info := map[string]core.Item{}
	var newest core.Target // 가장 나중에 적은 설정. 여기에 있는데 사본이 없는 항목도 말해야 한다
	var newestAt time.Time
	lost := map[string]error{} // 기록표를 꺼내지 못한 항목. 견주지는 못해도 되살리기는 한다
	var ids []string
	for id, s := range last {
		ids = append(ids, id)
		if truth[s.ID] == "" { // 온전한 사본이 하나도 없을 때만 여기에 온다. 없는 것보다는 낫다
			lost[id] = errors.New("백업이 끝까지 되지 않은 사본입니다")
			continue
		}
		d, err := engine.NewEmptyDir(filepath.Join(notes, id))
		if err == nil {
			_, err = x.Restore(ctx, truth[s.ID], "", d, nil)
		}
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		if err != nil {
			if o.Snapshot != "" {
				return nil, nil, errors.New("선택한 사본의 기록표를 읽을 수 없습니다")
			}
			lost[id] = err
			continue
		}
		t, targetErr := readTarget(filepath.Join(d.Path(), drill.TargetName))
		if o.Snapshot != "" && o.Paper.Target != "" && (targetErr != nil || t.ID != o.Paper.Target) {
			return nil, nil, errors.New("복구 종이와 사본의 대상이 일치하는지 확인할 수 없습니다")
		}
		if targetErr == nil {
			for _, it := range t.Items {
				if it.ID == id {
					info[id] = it
				}
			}
			if s.Start.After(newestAt) {
				newest, newestAt = t, s.Start
			}
		}
	}
	slices.SortFunc(ids, func(a, b string) int {
		if d := info[a].Rank - info[b].Rank; d != 0 {
			return d
		}
		return strings.Compare(a, b)
	})
	for _, id := range ids {
		r := Result{Item: id, Name: id, Kind: "folder", Snapshot: last[id].ID, AsOf: last[id].Start, taken: last[id].Start, nth: nth(n), rank: info[id].Rank, part: broken}
		if it, ok := info[id]; ok {
			r.Name, r.Goal = it.Label(), it.Goal
		}
		do := func() error { return one(ctx, x, into.Path(), notes, lost[id], &r, o.Say) }
		if s := last[id]; s.Tags["kind"] == "base" {
			r.Kind = engine.DBKind(s)
			do = func() error { return db(ctx, x, into.Path(), all, s, truth[s.ID], &r, o) }
		}
		t0 := time.Now()
		err := do()
		r.Total, r.Done = time.Since(t0).Seconds(), time.Now().UTC()
		if err != nil {
			if ctx.Err() != nil {
				return out, nil, ctx.Err()
			}
			r.OK, r.Text, r.again = false, "되살리지 못했습니다: "+err.Error(), hurt(err) || r.part == odd
			r.err = err
		}
		if hurt(r.lost) && r.err == nil { // 원본 기록표를 못 읽는 것도 다친 것이다
			r.again = true
		}
		for _, p := range passed[id] {
			r.OK, r.Text = false, r.Text+". "+p
		}
		out = append(out, r)
	}
	return out, newest.Items, nil
}

// hurt 는 저장소가 다친 탓인가다. 도둑이 제 열쇠로 잠가 덮거나 꺼내기 어려운 곳으로 옮겨 놓으면, 깨졌다는 말이 아니라 권한이 없다거나 모르는 말이 나온다.
// 여기의 탈(디스크, PostgreSQL)과 끊긴 줄은 아니다.
func hurt(err error) bool {
	return errors.Is(err, engine.ErrCorrupt) || errors.Is(err, engine.ErrUnknown) || errors.Is(err, engine.ErrDenied)
}

func nth(n int) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf(" (%d)", n+1)
}

const maxTarget = 16 << 20

func readTarget(p string) (t core.Target, err error) {
	f, err := os.Open(p)
	if err != nil {
		return t, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxTarget))
	if err != nil {
		return t, err
	}
	return core.ParseTarget(b)
}

func one(ctx context.Context, x engine.Session, into, notes string, lost error, r *Result, say func(string)) error {
	d, err := newDir(into, r)
	if err != nil {
		return err
	}
	var t *manifest.Table
	if lost == nil {
		if t, lost = manifest.Read(filepath.Join(notes, r.Item, drill.ManifestName)); lost == nil && t.Head.Item != r.Item {
			lost = errors.New("다른 항목의 기록표입니다")
		}
		if lost != nil {
			lost = engine.Detail(engine.ErrCorrupt, lost.Error())
		}
	}
	if lost == nil {
		r.AsOf = t.Head.AsOf
	}
	say(fmt.Sprintf("%s: %s 사본을 되살립니다", r.Name, core.Stamp(r.AsOf)))
	t0 := time.Now()
	if _, err = x.Restore(ctx, r.Snapshot, "", d, nil); err != nil {
		return err
	}
	r.Fetch = time.Since(t0).Seconds()
	if r.lost, r.loose = lost, lost != nil; lost != nil { // 재해가 난 날에 기록표가 깨졌다고 자료까지 못 받으면 안 된다
		r.Text = "되살렸지만 원본 기록표를 읽지 못해 내용이 맞는지 확인하지 못했습니다: " + strings.SplitN(lost.Error(), "\n", 2)[0]
		return nil
	}
	say(r.Name + ": 백업할 때의 기록과 하나씩 견줍니다")
	t1 := time.Now()
	if r.Files, r.Missing, r.Bytes, err = t.Compare(ctx, r.Path); err != nil {
		if ctx.Err() == nil {
			r.Text = "되살렸지만 원본 기록과 견주지 못했습니다: " + err.Error()
			return nil
		}
		return err
	}
	r.Compare = time.Since(t1).Seconds()
	r.OK, r.Text = core.FilesText(r.Files, r.Missing, t.Head.Scope)
	r.same = r.OK || r.Files.Mismatch == 0 && r.Files.Missing == 0 && len(r.Missing) == 0
	return nil
}

var restoreDB = dbrescue.Restore // 시험에서만 바꾼다

// db 는 DB 하나를 받아 떼어 놓은 칸에서 켜 보고, 원본의 기록과 견준 다음 꺼 둔다.
func db(ctx context.Context, x engine.Session, into string, all []engine.Snapshot, whole engine.Snapshot, truth string, r *Result, o Options) error {
	if !o.Before.IsZero() { // 그 뒤에 담긴 것은 쓰지 않는다
		all = slices.DeleteFunc(slices.Clone(all), func(s engine.Snapshot) bool { return s.Start.After(o.Before) })
	}
	log, err := drill.PickLog(all, whole, o.At)
	if err != nil {
		return err
	}
	d, err := newDir(into, r)
	if err != nil {
		return err
	}
	if truth == "" {
		return errors.New("백업이 끝까지 되지 않은 사본뿐입니다")
	}
	o.Say(fmt.Sprintf("%s: %s 전체 사본과 %s까지의 변경 기록을 받습니다", r.Name, core.Stamp(whole.DBAt()), core.Stamp(log.DBAt())))
	hidden := []string{}
	if p := o.Paper.Store.Path; p != "" {
		hidden = append(hidden, p)
	}
	q, err := restoreDB(ctx, x, dbrescue.Spec{Host: o.Host, Item: r.Item, Into: d, Truth: truth, Base: whole, Log: log, At: o.At, Bins: o.Bins, Hidden: hidden,
		Say: func(t string) { o.Say(r.Name + ": " + t) }})
	r.Fetch, r.Replay, r.Compare, r.Rows, r.Bytes, r.DB, r.Notes, r.Missing = q.Fetch, q.Start+q.Replay, q.Compare, q.Rows, whole.Bytes, &q.DB, q.Notes, q.Missing
	if err != nil {
		switch {
		case q.Base:
			r.part = base
		case q.Odd:
			r.part = odd
		}
		return err
	}
	r.AsOf, r.Start = q.AsOf, q.HowToStart()
	r.OK, r.Text = q.Said(o.At)
	clean := q.DB.Mismatch == 0 && q.DB.SchemaEqual && q.DB.IndexCheck != "failed" && len(q.Missing) == 0
	r.same = r.OK || clean && q.DB.Tables > q.DB.Skipped
	r.loose = clean && !r.same
	return nil
}

// newDir 은 항목 하나를 풀 새 폴더다. 만든 다음에만 r.Path에 적는다. 거기 적힌 폴더는 나중에 지울 수도 있으므로 남의 것이면 안 된다.
func newDir(into string, r *Result) (d engine.EmptyDir, err error) {
	for _, n := range []string{folderName(r.Name, r.Item), folderName(r.Name, r.Item) + " " + r.Item} { // 이름과 번호의 끝이 같은 항목이 둘일 수 있다
		at := filepath.Join(into, n+r.nth)
		if err = os.Mkdir(at, 0o700); errors.Is(err, os.ErrExist) {
			continue
		}
		if err == nil {
			if d, err = engine.NewEmptyDir(at); err == nil {
				r.Path = at
			}
		}
		return
	}
	return
}

func folderName(name, id string) string {
	s := strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune(`/\:*?"<>|`, r) {
			return '_'
		}
		return r
	}, name)
	if r := []rune(s); len(r) > 60 {
		s = string(r[:60])
	}
	if s = strings.Trim(s, ". "); s == "" || s == id {
		return id
	}
	return s + " " + id[max(0, len(id)-4):]
}
