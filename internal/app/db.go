package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgroom"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgsrc"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/drill"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
)

// markBudget 은 비교할 순간을 찾는 시간. 바쁜 DB에서는 여러 번 해 봐야 한다
var markBudget = 2 * time.Minute

const (
	defaultLogMin = 5         // 변경 기록을 저장소에 담는 간격
	logEvidence   = time.Hour // 잘 담긴 변경 기록은 한 시간에 한 번만 기록장에 적는다. 5분마다 적으면 기록장이 한 해에 10만 줄이 된다
)

// dbState 는 받아 둔 변경 기록이 어느 전체 사본부터 이어지는지다.
type dbState struct {
	System string   `json:"system"`
	Store  string   `json:"store"`
	Bases  []dbBase `json:"bases"`
}

type dbBase struct {
	Snapshot string   `json:"snapshot"`
	From     string   `json:"from"` // 이 전체 사본에 필요한 첫 변경 기록 조각
	Spaces   []string `json:"spaces,omitempty"`
}

// receiver 는 변경 기록을 쉬지 않고 받는 일 하나다.
type receiver struct {
	stop   context.CancelFunc
	done   chan struct{}
	broken bool  // 서버가 기록을 버렸다. 전체를 다시 떠야 이어진다
	err    error // 마지막에 끊긴 까닭
}

func (a *App) wal(item string) string { return a.path("db", item, "wal") }

func (a *App) dbState(item string) (s dbState) {
	if b, err := os.ReadFile(a.path("db", item, "state.json")); err == nil {
		_ = json.Unmarshal(b, &s)
	}
	return
}

func (a *App) saveDBState(item string, s dbState) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return writeFile(a.path("db", item, "state.json"), b)
}

func (a *App) source(it core.Item) (pgsrc.Source, error) {
	if it.Kind != "postgres" || it.DB == nil {
		return pgsrc.Source{}, errors.New("이 DB는 아직 백업할 수 없습니다")
	}
	p, err := a.plat.LoadSecret(pgsrc.SecretName(it.ID))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return pgsrc.Source{}, err
	}
	return pgsrc.Of(*it.DB, string(p), it.ID), nil
}

func sameMachine(host string) bool {
	return filepath.IsAbs(host) || host == "localhost" || host == "127.0.0.1" || host == "::1"
}

// DBCheck 는 연결해 보고 알게 된 것이다. 비밀은 들어 있지 않다.
type DBCheck struct {
	OK        bool            `json:"ok"`
	Version   string          `json:"version,omitempty"`
	Databases []string        `json:"databases,omitempty"`
	Bytes     int64           `json:"bytes,omitempty"`
	BinDir    string          `json:"bin_dir,omitempty"`
	Findings  []pgsrc.Finding `json:"findings"`

	info pgsrc.Info
}

// CheckDB 는 DB에 붙어 백업할 수 있는지 본다. 아무것도 바꾸지 않는다.
func (a *App) CheckDB(ctx context.Context, d core.DBConn, password string) (DBCheck, error) {
	c := DBCheck{Findings: []pgsrc.Finding{}}
	if d.Host == "" || strings.ContainsAny(d.Host+d.User+d.BinDir, "\x00\n\r") || d.User == "" || d.Port < 1 || d.Port > 65535 {
		return c, errors.New("주소, 포트, 계정을 적어 주세요")
	}
	if d.BinDir != "" && !filepath.IsAbs(d.BinDir) {
		return c, errors.New("PostgreSQL 프로그램 폴더는 전체 경로(/로 시작)로 적어 주세요")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	src := pgsrc.Of(d, password, "check")
	in, find, err := src.Check(ctx)
	if err != nil {
		if s := err.Error(); strings.Contains(s, "28P01") || strings.Contains(s, "28000") {
			return c, engine.Detail(errors.New("계정이나 비밀번호가 맞지 않거나, DB가 이 계정의 접속을 받지 않습니다"), s)
		}
		return c, pgsrc.Named(err)
	}
	if d.BinDir == "" { // 서버와 주 버전이 같은 프로그램을 찾아 다시 본다
		if src.BinDir = pgroom.FindBins(ctx, in.Server.Major); src.BinDir != "" {
			if in, find, err = src.Check(ctx); err != nil {
				return c, pgsrc.Named(err)
			}
		}
	}
	c.Version, c.Databases, c.Bytes, c.BinDir, c.info = in.Server.Version, in.Databases, in.Bytes, src.BinDir, in
	c.Findings = append(c.Findings, find...)
	c.OK = !slices.ContainsFunc(find, func(f pgsrc.Finding) bool { return f.Stop })
	return c, nil
}

// AddDB 는 지킬 DB를 더한다. 백업할 수 없는 상태면 더하지 않고 무엇을 고쳐야 하는지 준다.
func (a *App) AddDB(ctx context.Context, d core.DBConn, password, name string) (id string, c DBCheck, err error) {
	if c, err = a.CheckDB(ctx, d, password); err != nil {
		return "", c, err
	}
	if !c.OK {
		return "", c, errors.New("먼저 고칠 것이 있습니다")
	}
	d.BinDir, d.Version = c.BinDir, strconv.Itoa(c.info.Server.Major)
	if sameMachine(d.Host) {
		d.DataDir = c.info.DataDir
	}
	if name = strings.TrimSpace(name); name == "" {
		name = "PostgreSQL"
		if h := d.Host; !sameMachine(h) {
			name += " " + h
		}
	}
	id = core.NewID("i")
	if err := a.plat.SaveSecret(pgsrc.SecretName(id), []byte(password)); err != nil {
		return "", c, err
	}
	err = a.change(func(t *core.Target) error {
		for _, it := range t.Items {
			if it.DB != nil && it.DB.Host == d.Host && it.DB.Port == d.Port {
				return errors.New("이미 지키고 있는 DB입니다")
			}
		}
		t.Items = append(t.Items, core.Item{ID: id, Name: name, Kind: "postgres", Rank: len(t.Items) + 1, DB: &d,
			Schedule: core.Schedule{Full: "daily@03:00", LogEveryMin: defaultLogMin}, Tests: core.Tests{OfficeDays: 30, FarDays: 92}})
		return nil
	})
	if err != nil {
		_ = a.plat.DeleteSecret(pgsrc.SecretName(id))
		return "", c, err
	}
	return id, c, nil
}

// leaveDB 는 더 지키지 않는 DB에서 우리가 만든 슬롯을 지운다. 못 지우면 운영 DB에 변경 기록이 쌓이므로, 사람이 지울 명령을 말한다.
func (a *App) leaveDB(it core.Item) error {
	src, err := a.source(it)
	a.hush(it.ID)
	if err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		err = src.DropSlot(ctx)
	}
	_ = a.plat.DeleteSecret(pgsrc.SecretName(it.ID))
	_ = os.RemoveAll(a.path("db", it.ID))
	if err != nil {
		return fmt.Errorf("더는 지키지 않습니다. 그런데 DB에 노아의 자리(복제 슬롯)를 지우지 못했습니다. 그대로 두면 DB 서버의 디스크가 찰 수 있으니 관리자가 이 명령을 치세요: SELECT pg_drop_replication_slot('%s');", src.Slot)
	}
	return nil
}

// listen 은 변경 기록 받기를 켠다. 이미 받고 있으면 그대로 둔다.
func (a *App) listen(it core.Item, src pgsrc.Source) error {
	dir := a.wal(it.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if r := a.recv[it.ID]; r != nil {
		select {
		case <-r.done:
		default:
			return nil
		}
	}
	if a.life.Err() != nil {
		return a.life.Err()
	}
	ctx, stop := context.WithCancel(a.life)
	r := &receiver{stop: stop, done: make(chan struct{})}
	a.recv[it.ID] = r
	go func() {
		defer close(r.done)
		for ctx.Err() == nil {
			err := src.Receive(ctx, dir)
			if ctx.Err() != nil {
				return
			}
			a.mu.Lock()
			r.err, r.broken = err, errors.Is(err, pgsrc.ErrLogBroken)
			a.mu.Unlock()
			if r.broken { // 우리만 쓰는 값이라 잠그지 않고 읽어도 된다
				return
			}
			select {
			case <-ctx.Done():
			case <-time.After(5 * time.Second):
			}
		}
	}()
	return nil
}

// hush 는 받기를 멈춘다.
func (a *App) hush(item string) {
	a.mu.Lock()
	r := a.recv[item]
	delete(a.recv, item)
	a.mu.Unlock()
	if r != nil {
		r.stop()
		<-r.done
	}
}

func (a *App) broken1(item string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	r := a.recv[item]
	return r != nil && r.broken
}

func (a *App) marks(snap string) string { return a.path("manifests", snap+".marks.json") }

// backupDB 는 DB를 켜 둔 채 통째로 뜨고, 비교할 순간을 찍고, 거기까지의 변경 기록을 함께 담는다.
func (a *App) backupDB(ctx context.Context, j *Job, it core.Item, s core.Store, r *core.Run) ([]engine.Snapshot, error) {
	past := a.runs(it.ID)
	src, err := a.source(it)
	if err != nil {
		return nil, err
	}
	a.step(j, "DB에 연결해 백업할 준비가 됐는지 봅니다")
	in, find, err := src.Check(ctx)
	if err != nil {
		return nil, notReady(pgsrc.Named(err).Error())
	}
	for _, f := range find {
		if f.Stop {
			return nil, notReady(f.Text + "\n" + f.Fix)
		}
	}
	if sameMachine(it.DB.Host) {
		in.Server.Libc = a.plat.Describe().Libc
	}
	work, err := os.MkdirTemp(a.path("work"), "base-")
	if err != nil {
		return nil, err
	}
	defer removeAll(work)
	if free, err := a.plat.FreeBytes(work); err != nil || free < in.Bytes+in.Bytes/10+1<<30 {
		return nil, problem(core.ProbNoSpace)
	}
	sec, err := a.secrets(s)
	if err != nil {
		return nil, err
	}
	x, err := a.eng.Open(ctx, repoOf(s), sec, engine.OpenOpts{})
	if err != nil {
		return nil, err
	}
	defer x.Close()

	a.logs.Lock() // 5분마다 도는 변경 기록 담기와 겹치지 않게 한다
	st := a.dbState(it.ID)
	made, err := src.MakeSlot(ctx)
	if err == nil && (made || st.System != in.Server.System || st.Store != s.ID || len(st.Bases) == 0) { // 앞의 기록과 이어지지 않는다. 새 줄을 시작한다
		a.hush(it.ID)
		st = dbState{System: in.Server.System, Store: s.ID}
		if err = os.RemoveAll(a.wal(it.ID)); err == nil && !made {
			if err = src.DropSlot(ctx); err == nil {
				_, err = src.MakeSlot(ctx)
			}
		}
	}
	if err == nil {
		err = a.listen(it, src)
	}
	if err == nil {
		err = a.saveDBState(it.ID, st)
	}
	a.logs.Unlock()
	if err != nil {
		return nil, err
	}

	a.step(j, "DB를 켜 둔 채 통째로 뜹니다")
	into, err := engine.NewEmptyDir(filepath.Join(work, "base"))
	if err != nil {
		return nil, err
	}
	stop := watchSize(ctx, into.Path(), a.progress(j, in.Bytes))
	began := a.now()
	notes, err := src.Base(ctx, in, into, len(past) == 0) // 처음은 사람이 기다리고 있으므로 바로 시작한다. 그 뒤로는 운영에 부담이 없게 천천히 시작한다
	stop()
	if err != nil {
		return nil, err
	}
	from, err := pgsrc.StartWAL(into.Path())
	if err != nil {
		return nil, err
	}
	a.step(j, "저장합니다")
	snap, err := x.Backup(ctx, engine.BackupSpec{ReadFrom: into.Path(), RecordAs: "/" + it.ID,
		Tags: map[string]string{"item": it.ID, "kind": "base", "from": from, "system": in.Server.System}}, a.progress(j, in.Bytes))
	if err != nil {
		return nil, err
	}
	if snap.Failed > 0 {
		return nil, engine.Detail(engine.ErrPartial, "뜬 파일 가운데 엔진이 읽지 못한 것이 있습니다")
	}
	_ = removeAll(work)

	a.step(j, "비교할 순간을 찍고 표를 셉니다. 운영의 읽기와 쓰기는 멈추지 않습니다")
	m := core.Marks{Format: core.FormatMarks, Item: it.ID, Base: snap.ID, AsOf: began.UTC(), Scope: it.Scope, Server: in.Server, Notes: notes}
	if m.Marks, m.NoMark, m.Try, err = src.Mark(ctx, a.wal(it.ID), it.Scope.Volatile, markBudget, func(t string) { a.step(j, "비교할 순간을 찍고 표를 셉니다: "+t) }); err != nil {
		return nil, err
	}
	r.Marks = &m.Try
	b, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	if err := writeFile(a.marks(snap.ID), b); err != nil {
		return nil, err
	}

	a.step(j, "변경 기록을 함께 담습니다")
	a.logs.Lock()
	defer a.logs.Unlock()
	h, _, err := a.putLog(ctx, x, it, src)
	if err != nil {
		return nil, err
	}
	if h.From[8:] > from[8:] { // 전체를 뜨는 동안 끊겼다
		return nil, pgsrc.ErrLogBroken
	}
	if err := a.saveRecords(ctx, x, it.ID, snap.ID, a.marks(snap.ID), drill.MarksName); err != nil {
		return nil, err
	}
	st.Bases = append(st.Bases, dbBase{snap.ID, from, in.Server.Spaces})
	if n := len(st.Bases); n > 2 { // 전체 사본 둘치만 이 컴퓨터에 둔다. 더 옛것에 필요한 조각은 저장소에 있다
		st.Bases = st.Bases[n-2:]
	}
	if err := a.saveDBState(it.ID, st); err != nil {
		return nil, err
	}
	if err := pgsrc.Trim(a.wal(it.ID), st.Bases[0].From); err != nil {
		j.Detail = "받아 둔 옛 변경 기록을 치우지 못했습니다"
	}

	r.Snapshot, r.AsOf, r.Bytes = snap.ID, h.At, snap.Bytes
	for _, d := range m.Largest() {
		r.Files += int64(len(d.Tables))
	}
	if n := len(m.NoMark); n > 0 {
		r.Problems = append(r.Problems, core.Problem{Code: core.ProbNoMark, Count: n, Sample: m.NoMark[:min(n, 5)]})
	}
	if l := m.Missing(); len(l) > 0 {
		r.Problems = append(r.Problems, core.Problem{Code: core.ProbMustMissing, Count: len(l), Sample: l[:min(len(l), 5)]})
	}
	r.SuddenChange = sudden(past, *r)
	if r.Result = core.ResOK; len(r.Problems) > 0 {
		r.Result = core.ResPartial
	}
	return a.tidyUp(ctx, j, x, r), nil
}

func notReady(detail string) error { return fmt.Errorf("%w\n%s", problem(core.ProbDBNotReady), detail) }

// putLog 는 지금까지의 변경 기록에 이름표를 남기고, 받아 둔 조각을 모두 한 사본으로 담는다. a.logs를 잡고 부른다.
func (a *App) putLog(ctx context.Context, x engine.Session, it core.Item, src pgsrc.Source) (h core.LogHead, snap string, err error) {
	if h, err = src.Stamp(ctx, core.NewID("drc_l"), time.Minute); err != nil {
		return
	}
	d, err := os.MkdirTemp(a.path("work"), "log-")
	if err != nil {
		return
	}
	defer os.RemoveAll(d)
	if h.From, err = pgsrc.Collect(a.wal(it.ID), filepath.Join(d, drill.WALDir)); err != nil {
		return
	}
	h.Item = it.ID
	b, err := json.Marshal(h)
	if err != nil {
		return
	}
	if err = os.WriteFile(filepath.Join(d, drill.LogName), b, 0o600); err != nil {
		return
	}
	s, err := x.Backup(ctx, engine.BackupSpec{ReadFrom: d, RecordAs: "/" + it.ID + "/log",
		Tags: map[string]string{"item": it.ID, "kind": engine.KindLog, "from": h.From, "system": h.System}}, nil)
	if err == nil && s.Failed > 0 {
		err = engine.ErrPartial
	}
	return h, s.ID, err
}

// SaveLog 는 변경 기록을 저장소에 담고 결과를 적는다. 5분마다 돈다. 전체 백업이나 시험과 나란히 돈다.
func (a *App) SaveLog(ctx context.Context, it core.Item) (r core.Run, err error) {
	a.logs.Lock()
	defer a.logs.Unlock()
	s, err := a.store("")
	if err != nil {
		return
	}
	st := a.dbState(it.ID)
	if st.Store != s.ID || len(st.Bases) == 0 {
		return r, errors.New("아직 전체를 뜨지 않았습니다")
	}
	src, err := a.source(it)
	if err != nil {
		return
	}
	r = core.Run{Target: a.Target().ID, Item: it.ID, Job: engine.KindLog, Store: s.ID, Start: a.now()}
	h, snap, err := func() (h core.LogHead, snap string, err error) {
		if a.broken1(it.ID) {
			return h, "", problem(core.ProbLogBroken)
		}
		if err = a.listen(it, src); err != nil {
			return
		}
		sec, err := a.secrets(s)
		if err != nil {
			return
		}
		x, err := a.eng.Open(ctx, repoOf(s), sec, engine.OpenOpts{})
		if err != nil {
			return
		}
		defer x.Close()
		if h, snap, err = a.putLog(ctx, x, it, src); a.broken1(it.ID) || errors.Is(err, pgsrc.ErrLogBroken) {
			return h, "", problem(core.ProbLogBroken)
		}
		if last := st.Bases[len(st.Bases)-1]; err == nil && (h.System != st.System || h.From[8:] > last.From[8:]) {
			return h, "", problem(core.ProbLogBroken)
		}
		return
	}()
	r.End = a.now()
	if err != nil {
		if ctx.Err() != nil {
			return r, ctx.Err()
		}
		r.Result, r.Problems = core.ResFailed, []core.Problem{{Code: problemCode(pgsrc.Named(err))}}
	} else {
		r.Result, r.Snapshot, r.AsOf = core.ResOK, snap, h.At
		if !slices.Equal(h.Spaces, st.Bases[len(st.Bases)-1].Spaces) { // 새 표 공간은 이어 돌리는 것만으로 되살릴 수 없다
			r.Result, r.Problems = core.ResPartial, []core.Problem{{Code: "new_tablespace"}}
		}
	}
	if werr := a.recordLog(r); err == nil {
		err = werr
	}
	return r, err
}

// recordLog 는 결과가 달라졌거나 한 시간이 지났을 때만 기록장에 적는다. 그사이의 좋은 결과는 메모리에만 있다.
// 갑자기 꺼지면 최근 한 시간의 좋은 결과를 잊는데, 그러면 실제보다 오래된 것으로 보일 뿐 더 좋게 보이지는 않는다.
func (a *App) recordLog(r core.Run) error { return a.recordQuiet(r.Item, r, false) }

// recordQuiet 은 자주 도는 일(변경 기록, 다른 장소로 복사)의 결과를 적는다. 잘 된 것은 한 시간에 한 번만 기록장에 적고 그사이의 것은 key로 외워 둔다.
func (a *App) recordQuiet(key string, r core.Run, always bool) error {
	var last *core.Run
	fails := 0
	for _, e := range a.ledgerEvidence() {
		if q := e.Run; q != nil && q.Item == r.Item && q.Job == r.Job && q.Store == r.Store {
			if last = q; q.Result == core.ResFailed {
				fails++
			} else {
				fails = 0
			}
		}
	}
	quiet := !always && last != nil && last.Result == r.Result && r.Start.Sub(last.Start) < logEvidence && !r.Start.Before(last.Start) && (r.Result != core.ResFailed || fails >= 3)
	if r.Job == "copy" && r.Result == core.ResOK { // 적지 않고 지나간 복사가 보낸 크기도 잃지 않는다
		a.mu.Lock()
		if o, ok := a.fresh[key]; ok {
			r.Files, r.Bytes = r.Files+o.Files, r.Bytes+o.Bytes
			for _, h := range o.Holds {
				if h.Kind != engine.KindLog && !slices.ContainsFunc(r.Holds, func(q core.SnapRef) bool { return q.Snapshot == h.Snapshot }) {
					r.Holds = append(r.Holds, h)
				}
			}
		}
		a.mu.Unlock()
	}
	if quiet {
		if r.Result != core.ResFailed {
			a.mu.Lock()
			if n := len(a.evs); n > 0 {
				r.ID, r.Format = core.NewID("r"), core.FormatRun
				r.Seq = seqOf(a.evs[n-1])
			}
			a.fresh[key] = r
			a.mu.Unlock()
		}
		return nil
	}
	a.mu.Lock()
	kept, ok := a.fresh[key]
	delete(a.fresh, key)
	a.mu.Unlock()
	if ok && r.Result == core.ResFailed { // 어디까지 담았었는지는 남긴다
		kept.Seq = 0
		if err := a.record(core.Evidence{Run: &kept}); err != nil {
			return err
		}
	}
	return a.record(core.Evidence{Run: &r})
}

func seqOf(e core.Evidence) int64 {
	switch {
	case e.Run != nil:
		return e.Run.Seq
	case e.Drill != nil:
		return e.Drill.Seq
	case e.Check != nil:
		return e.Check.Seq
	}
	return 0
}

// lastLogs 는 이 저장소에 있어야 하는 가장 새 변경 기록 사본들이다.
func (a *App) lastLogs(store string) (out []string) {
	last := map[string]string{}
	for _, e := range a.Evidence() {
		if r := e.Run; r != nil && r.Job == engine.KindLog && r.Store == store && r.Snapshot != "" {
			last[r.Item] = r.Snapshot
		}
	}
	for _, id := range last {
		out = append(out, id)
	}
	return
}

// logLoop 는 정해 둔 간격마다 변경 기록을 담는다. 전체 백업이 몇 시간 걸려도 이것은 계속 돈다.
func (a *App) logLoop(ctx context.Context) {
	tried := map[string]time.Time{}
	for t := time.NewTicker(10 * time.Second); ; {
		for _, it := range a.Target().Items {
			every := time.Duration(it.Schedule.LogEveryMin) * time.Minute
			s, err := a.store("")
			st := a.dbState(it.ID)
			if it.DB == nil || every <= 0 || err != nil || st.Store != s.ID || len(st.Bases) == 0 {
				continue
			}
			if src, err := a.source(it); err == nil && !a.broken1(it.ID) {
				_ = a.listen(it, src) // 다시 켰을 때 곧바로 받기 시작한다. 늦을수록 운영 DB에 쌓인다
			}
			if now := a.now(); now.Sub(tried[it.ID]) >= every || now.Before(tried[it.ID]) {
				tried[it.ID] = now
				_, _ = a.SaveLog(ctx, it) // 결과는 기록에 있다
			}
		}
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}
