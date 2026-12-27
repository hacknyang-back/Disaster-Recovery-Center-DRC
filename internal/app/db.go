package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/dbsrc"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/mylog"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/myroom"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/mysrc"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgroom"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgsrc"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgsum"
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
	System string       `json:"system"`
	Store  string       `json:"store"`
	Line   string       `json:"line"`           // 끊김 없이 받은 한 줄. 끊기면 새 번호로 새 줄을 시작한다
	Left   string       `json:"left,omitempty"` // 끊긴 옛 줄. 받아 둔 것이 아직 폴더에 있다
	Seal   string       `json:"seal,omitempty"` // Last를 담을 때 그 조각의 해시(Source.Seal)
	Last   core.LogHead `json:"last,omitzero"`  // 마지막으로 담은 끝. 다음 것이 여기서 이어지는지 본다
	Bases  []dbBase     `json:"bases"`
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

func (a *App) source(it core.Item) (dbsrc.Source, error) {
	if it.DB == nil {
		return nil, errors.New("DB 항목이 아닙니다")
	}
	p, err := a.plat.LoadSecret(dbsrc.SecretName(it.ID))
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	return sourceOf(it.Kind, *it.DB, string(p), it.ID), err // 비밀번호를 못 읽어도 슬롯의 이름은 안다. 사람에게 말해 줘야 한다
}

// sourceOf 는 DB의 종류에 맞는 문이다.
func sourceOf(kind string, d core.DBConn, password, item string) dbsrc.Source {
	if kind == "postgres" {
		return pgsrc.Door{Source: pgsrc.Of(d, password, item)}
	}
	return mysrc.Of(kind, d, password, item)
}

// Product 는 사람이 부르는 DB의 이름이다.
func Product(kind string) string {
	return map[string]string{"postgres": "PostgreSQL", "mariadb": "MariaDB", "mysql": "MySQL"}[kind]
}

// findBins 는 서버와 판이 맞는 프로그램 폴더를 이 컴퓨터에서 찾는다.
func findBins(ctx context.Context, s core.DBServer) string {
	if s.Kind == "postgres" {
		return pgroom.FindBins(ctx, s.Major)
	}
	return myroom.FindBins(ctx, s.Kind, s.Major)
}

// versionOf 는 되살릴 컴퓨터에 있어야 하는 판이다.
func versionOf(s core.DBServer) string {
	if s.Kind == "postgres" {
		return strconv.Itoa(s.Major)
	}
	return fmt.Sprintf("%d.%d", s.Major/100, s.Major%100)
}

func sameMachine(host string) bool { return pgsum.Addr{Host: host}.Local() }

// DBCheck 는 연결해 보고 알게 된 것이다. 비밀은 들어 있지 않다.
type DBCheck struct {
	OK        bool            `json:"ok"`
	Version   string          `json:"version,omitempty"`
	Databases []string        `json:"databases,omitempty"`
	Bytes     int64           `json:"bytes,omitempty"`
	BinDir    string          `json:"bin_dir,omitempty"`
	Findings  []dbsrc.Finding `json:"findings"`

	info dbsrc.Info
}

// CheckDB 는 DB에 붙어 백업할 수 있는지 본다. 아무것도 바꾸지 않는다.
func (a *App) CheckDB(ctx context.Context, kind string, d core.DBConn, password string) (DBCheck, error) {
	c := DBCheck{Findings: []dbsrc.Finding{}}
	if Product(kind) == "" {
		return c, errors.New("DB의 종류는 postgres, mariadb, mysql 가운데 하나입니다")
	}
	if d.Host == "" || strings.ContainsAny(d.Host+d.User+d.BinDir+d.ToolDir, "\x00\n\r") || d.User == "" || d.Port < 1 || d.Port > 65535 {
		return c, errors.New("주소, 포트, 계정을 적어 주세요")
	}
	if d.BinDir != "" && !filepath.IsAbs(d.BinDir) {
		return c, errors.New(Product(kind) + " 프로그램 폴더는 전체 경로(/로 시작)로 적어 주세요")
	}
	if d.ToolDir != "" && !filepath.IsAbs(d.ToolDir) {
		return c, errors.New("백업 도구의 폴더는 전체 경로(/로 시작)로 적어 주세요")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	in, find, err := sourceOf(kind, d, password, "check").Check(ctx)
	if err != nil {
		if s := err.Error(); strings.Contains(s, "28P01") || strings.Contains(s, "28000") || strings.Contains(s, "Access denied") {
			return c, engine.Detail(errors.New("계정이나 비밀번호가 맞지 않거나, DB가 이 계정의 접속을 받지 않습니다"), s)
		}
		return c, dbsrc.Named(err)
	}
	if d.BinDir == "" { // 서버와 주 버전이 같은 프로그램을 찾아 다시 본다
		if d.BinDir = findBins(ctx, in.Server); d.BinDir != "" {
			if in, find, err = sourceOf(kind, d, password, "check").Check(ctx); err != nil {
				return c, dbsrc.Named(err)
			}
		}
	}
	c.Version, c.Databases, c.Bytes, c.BinDir, c.info = in.Server.Version, in.Databases, in.Bytes, d.BinDir, in
	c.Findings = append(c.Findings, find...)
	c.OK = !slices.ContainsFunc(find, func(f dbsrc.Finding) bool { return f.Stop })
	return c, nil
}

// AddDB 는 지킬 DB를 더한다. 백업할 수 없는 상태면 더하지 않고 무엇을 고쳐야 하는지 준다.
func (a *App) AddDB(ctx context.Context, kind string, d core.DBConn, password, name string) (id string, c DBCheck, err error) {
	if c, err = a.CheckDB(ctx, kind, d, password); err != nil {
		return "", c, err
	}
	if !c.OK {
		return "", c, errors.New("먼저 고칠 것이 있습니다")
	}
	d.BinDir, d.Version = c.BinDir, versionOf(c.info.Server)
	if sameMachine(d.Host) {
		d.DataDir = c.info.DataDir
	}
	if name = strings.TrimSpace(name); name == "" {
		name = Product(kind)
		if h := d.Host; !sameMachine(h) {
			name += " " + h
		}
	}
	id = core.NewID("i")
	if err := a.plat.SaveSecret(dbsrc.SecretName(id), []byte(password)); err != nil {
		return "", c, err
	}
	err = a.change(func(t *core.Target) error {
		for _, it := range t.Items {
			if it.DB != nil && it.DB.Host == d.Host && it.DB.Port == d.Port {
				return errors.New("이미 지키고 있는 DB입니다")
			}
		}
		t.Items = append(t.Items, core.Item{ID: id, Name: name, Kind: kind, Rank: len(t.Items) + 1, DB: &d,
			Schedule: core.Schedule{Full: "daily@03:00", LogEveryMin: defaultLogMin}, Tests: core.Tests{OfficeDays: 30, FarDays: 92}})
		return nil
	})
	if err != nil {
		_ = a.plat.DeleteSecret(dbsrc.SecretName(id))
		return "", c, err
	}
	return id, c, nil
}

// ChangeDB 는 지키던 DB의 계정, 비밀번호, 프로그램 폴더를 바꾼다. 새것으로 붙어 보고 되면 바꾼다. 사본과 기록은 그대로 이어진다.
func (a *App) ChangeDB(ctx context.Context, id, user, password, bin, tool string) (c DBCheck, err error) {
	it, err := a.item(id)
	if err != nil || it.DB == nil {
		return c, errors.Join(err, errors.New("DB 항목이 아닙니다"))
	}
	d := *it.DB
	if tool != "" {
		d.ToolDir = tool
	}
	if d.BinDir = bin; user != "" {
		d.User = user
	}
	if c, err = a.CheckDB(ctx, it.Kind, d, password); err != nil {
		return c, err
	}
	if !c.OK {
		return c, errors.New("먼저 고칠 것이 있습니다")
	}
	d.BinDir, d.Version = c.BinDir, versionOf(c.info.Server)
	if d.DataDir = ""; sameMachine(d.Host) { // DB를 올렸으면 자료 폴더도 옮겨 갔다. 옛 폴더를 지키고 있으면 안 된다
		d.DataDir = c.info.DataDir
	}
	if err := a.plat.SaveSecret(dbsrc.SecretName(id), []byte(password)); err != nil {
		return c, err
	}
	err = a.change(func(t *core.Target) error {
		for i := range t.Items {
			if t.Items[i].ID == id {
				t.Items[i].DB = &d
			}
		}
		return nil
	})
	if !a.broken1(id) {
		a.hush(id) // 새 비밀번호로 다시 받는다. 슬롯이 있으므로 빠지는 것은 없다
	}
	return c, err
}

// leaveDB 는 더 지키지 않는 DB에서 우리가 만든 슬롯을 지운다. 못 지우면 운영 DB에 변경 기록이 쌓이므로, 사람이 지울 명령을 말한다.
func (a *App) leaveDB(it core.Item) error {
	a.logs.Lock() // 백업이 슬롯을 만드는 중이면 다 만든 다음에 지운다
	defer a.logs.Unlock()
	src, err := a.source(it)
	a.hush(it.ID)
	hand := ""
	if src != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		h, e := src.Leave(ctx)
		if hand = h; err == nil || h == "" { // 남긴 것이 없는 DB면 비밀번호를 못 읽었어도 괜찮다
			err = e
		}
	}
	_ = a.plat.DeleteSecret(dbsrc.SecretName(it.ID))
	_ = os.RemoveAll(a.path("db", it.ID))
	if err != nil {
		return fmt.Errorf("더는 지키지 않습니다. 그런데 DB에 노아의 자리(복제 슬롯)를 지우지 못했습니다. 그대로 두면 DB 서버의 디스크가 찰 수 있으니 관리자가 이 명령을 치세요: %s", hand)
	}
	return nil
}

// listen 은 변경 기록 받기를 켠다. 이미 받고 있으면 그대로 둔다.
func (a *App) listen(it core.Item, src dbsrc.Source) error {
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
		ctx, quit := context.WithCancel(ctx)
		seen := make(chan struct{})
		go func() { defer close(seen); src.Watch(ctx, dir) }()
		defer func() { quit(); <-seen }()
		for ctx.Err() == nil {
			err := src.Receive(ctx, dir)
			if ctx.Err() != nil {
				return
			}
			a.mu.Lock()
			r.err, r.broken = err, r.broken || errors.Is(err, dbsrc.ErrLogBroken)
			broken := r.broken
			a.mu.Unlock()
			if broken {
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
		return nil, notReady(dbsrc.Named(err).Error())
	}
	for _, f := range find {
		if f.Stop {
			return nil, notReady(f.Text + "\n" + f.Fix)
		}
	}
	if l := a.plat.Describe().Libc; in.Server.Libc != "" && strings.HasSuffix(l, " "+in.Server.Libc) {
		in.Server.Libc = l // 이 컴퓨터와 같은 판이다
	}
	work, err := os.MkdirTemp(a.path("work"), "base-")
	if err != nil {
		return nil, err
	}
	defer removeAll(work)
	sec, err := a.secrets(s)
	if err != nil {
		return nil, err
	}
	x, err := a.eng.Open(ctx, repoOf(s), sec, engine.OpenOpts{})
	if err != nil {
		return nil, err
	}
	defer x.Close()

	if err := a.logs.wait(ctx); err != nil { // 그만두라고 하면 그만 기다린다
		return nil, err
	}
	if a.broken1(it.ID) {
		a.cutLine(it.ID)
	}
	err = a.saveTail(ctx, x, s.ID, it, src) // 끊긴 줄에 받아 둔 것이 있으면 먼저 담고 치운다. 자리도 난다
	a.logs.Unlock()
	if err != nil {
		return nil, err
	}
	// 뜬 것을 잠깐 두는 자리와 저장소가 늘어나는 자리. 같은 디스크면 둘 다 든다
	grow, need := in.Bytes/5, in.Bytes
	if !slices.ContainsFunc(past, func(r core.Run) bool { return r.Store == s.ID && r.Snapshot != "" }) {
		grow = in.Bytes
	}
	if s.Kind == "folder" {
		if a.plat.SameDisk(s.Path, work) == "yes" {
			need += grow
		} else if a.tight(s.Path, grow, false) {
			return nil, problem(core.ProbNoSpace)
		}
	}
	if free, err := a.plat.FreeBytes(work); err != nil || free < in.Bytes+in.Bytes/10+1<<30 || a.tight(work, need, true) {
		return nil, problem(core.ProbNoSpace)
	}

	if err := a.logs.wait(ctx); err != nil { // 5분마다 도는 변경 기록 담기와 겹치지 않게 한다
		return nil, err
	}
	if _, err := a.item(it.ID); err != nil { // 그사이 없앤 항목이면 슬롯을 만들지 않는다. 만들면 아무도 지우지 않는다
		a.logs.Unlock()
		return nil, err
	}
	st := a.dbState(it.ID)
	other := st.System != "" && st.System != in.Server.System
	made, err := src.Open(ctx, a.wal(it.ID), false)
	if err == nil && (made || other || st.System == "" || st.Store != s.ID || st.Line == "" || len(st.Bases) == 0 || a.broken1(it.ID)) { // 앞의 기록과 이어지지 않는다. 새 줄을 시작한다
		a.cutLine(it.ID)
		if err = a.saveTail(ctx, x, s.ID, it, src); err != nil { // 아직 담지 못한 것을 버리지 않는다
			a.logs.Unlock()
			return nil, err
		}
		st = dbState{System: in.Server.System, Store: s.ID, Line: core.NewID("l")}
		if err = os.RemoveAll(a.wal(it.ID)); err == nil {
			_, err = src.Open(ctx, a.wal(it.ID), true)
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
	ctx, full := context.WithCancelCause(ctx)
	defer full(nil)
	seen := a.progress(j, in.Bytes)
	stop := watchSize(ctx, into.Path(), func(done, total int64) {
		if seen(done, total); a.tight(work, 0, true) { // 뜨는 동안 다른 것이 디스크를 채울 수 있다
			full(problem(core.ProbNoSpace))
		}
	})
	began := a.now()
	notes, err := src.Base(ctx, in, into, len(past) == 0) // 처음은 사람이 기다리고 있으므로 바로 시작한다. 그 뒤로는 운영에 부담이 없게 천천히 시작한다
	stop()
	if errors.Is(context.Cause(ctx), problem(core.ProbNoSpace)) {
		return nil, problem(core.ProbNoSpace)
	}
	if err != nil {
		return nil, err
	}
	from, err := src.BaseFrom(into.Path())
	if err != nil {
		return nil, err
	}
	end, at, err := src.Now(ctx)
	if err != nil {
		return nil, err
	}
	a.step(j, "저장합니다")
	snap, err := x.Backup(ctx, engine.BackupSpec{ReadFrom: into.Path(), RecordAs: "/" + it.ID,
		Tags: map[string]string{"item": it.ID, "kind": "base", "db": it.Kind, "from": from, "system": in.Server.System, "line": st.Line, "end": tagPos(end), "at": tagTime(at)}}, a.progress(j, in.Bytes))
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
	for _, d := range in.Closed {
		m.NoMark = append(m.NoMark, d)
	}
	m.Notes = append(m.Notes, m.Try.Why...)
	r.Marks = &m.Try
	b, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	if err := writeFile(a.marks(snap.ID), b); err != nil {
		return nil, err
	}

	a.step(j, "변경 기록을 함께 담습니다")
	if err := a.logs.wait(ctx); err != nil {
		return nil, err
	}
	defer a.logs.Unlock()
	h, _, err := a.putLog(ctx, x, it, src)
	if err != nil {
		return nil, err
	}
	st = a.dbState(it.ID)      // 뜨는 동안에도 변경 기록 담기가 끝을 고쳐 적었다
	if h.From[8:] > from[8:] { // 전체를 뜨는 동안 끊겼다
		return nil, dbsrc.ErrLogBroken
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
	if err := src.Trim(a.wal(it.ID), st.Bases[0].From); err != nil {
		a.note(j, "받아 둔 옛 변경 기록을 치우지 못했습니다")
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
	if r.SuddenChange = other || a.suddenDB(past, m); other {
		r.Problems = append(r.Problems, core.Problem{Code: "other_server"})
	}
	if r.Result = core.ResOK; len(r.Problems) > 0 {
		r.Result = core.ResPartial
	}
	return a.tidyUp(ctx, j, x, r), nil
}

// suddenDB 는 지난 사본에 있던 줄이 갑자기 많이 없어졌는지 본다. 빈 DB로 바뀌었거나 누가 비워 버린 날이다. 되살려 보면 "빈 것끼리 같다"고 나온다.
// 사람이 확인하기 전에는 초록이 되지 않고, 옛 사본도 정리하지 않는다.
func (a *App) suddenDB(past []core.Run, now core.Marks) bool {
	type table struct {
		rows    int64
		settled bool  // 가장 최근에 센 것을 이미 봤다
		next    int64 // 바로 뒤의 날에 센 줄 수
		emptied []int // 차 있다가 빈 날들. 이번이 0이고 바로 앞 사본이 1이다
	}
	was, seen := map[string]map[string]*table{}, 0     // DB마다, 표마다 마지막으로 셀 수 있었던 때의 줄 수. 어제 못 셌으면 그제 것을 본다
	known := map[string]bool{}                         // 가장 최근 사본에 있던 DB(못 센 것도). 그 전에 없앤 DB를 날마다 다시 묻지 않는다
	for i := len(past) - 1; i >= 0 && seen < 60; i-- { // 주마다 비우는 표를 알아보려면 길게 봐야 한다
		var m core.Marks
		if past[i].Snapshot == "" || pgroom.ReadJSON(a.marks(past[i].Snapshot), core.FormatMarks, &m) != nil {
			continue
		}
		dbs := m.Largest()
		if seen++; seen == 1 {
			for name := range dbs {
				known[name] = true
			}
			for _, name := range m.NoMark {
				known[name] = true
			}
		}
		for name, d := range dbs {
			if !known[name] {
				continue
			}
			first := was[name] == nil
			if first {
				was[name] = map[string]*table{}
			}
			for _, t := range d.Tables {
				q := was[name][t.Name]
				if q == nil && first { // 가장 최근에 있던 표만 본다. 그 전에 없앤 표를 다시 묻지 않는다
					q = &table{}
					was[name][t.Name] = q
				}
				if q == nil || t.Why != "" {
					continue
				}
				if !q.settled {
					q.rows, q.settled = t.Rows, true
				} else if t.Rows > 0 && q.next == 0 {
					q.emptied = append(q.emptied, seen-1)
				}
				q.next = t.Rows
			}
		}
	}
	is := now.Largest()
	var before, after, emptied int64
	for name, l := range was {
		n, ok := is[name]
		if !ok && slices.Contains(now.NoMark, name) {
			continue // 이번에는 못 셌다. 없어진 것이 아니다
		}
		rows, fresh := map[string]core.TableSum{}, map[string]int64{} // 새로 생긴 표는 이름의 숫자만 다른 옛 표가 없어졌을 때만 그 몫으로 센다. 아니면 줄어든 것을 가린다
		for _, t := range n.Tables {
			if rows[t.Name] = t; l[t.Name] == nil && digits.MatchString(t.Name) {
				fresh[digits.ReplaceAllString(t.Name, "#")] += t.Rows
			}
		}
		gone := !slices.ContainsFunc(n.Tables, func(t core.TableSum) bool { return t.Rows > 0 || t.Why != "" }) // DB가 통째로 없거나 비었으면 봐주는 표가 없다
		for t, q := range l {
			r, there := rows[t]
			if !q.settled || r.Why != "" || there && !gone && r.Rows == 0 && regular(q.emptied) {
				continue
			}
			before, after = before+q.rows, after+r.Rows
			// 날짜가 붙은 표를 날마다 새로 만들고 옛것을 없애는 것(report_20261227, log_p12)은 늘 있는 일이다
			shape := digits.ReplaceAllString(t, "#")
			left, old := fresh[shape]
			if old = old && !there; old {
				k := min(left, q.rows)
				after, fresh[shape] = after+k, left-k
			}
			often := len(q.emptied) > 1 && q.emptied[1] < 10 && !gone // 요즘 두 번 넘게 비었던 표는 비었다 찼다 하는 표다. 그래도 전체가 절반 밑으로 줄면 묻는다
			if r.Rows == 0 && !old && !often {
				emptied = max(emptied, q.rows)
			}
		}
	}
	return before >= 20 && (after*2 < before || emptied*5 >= before)
}

// regular 는 이번에 빈 것까지 넣어, 비는 간격이 고른지 본다. 주마다 비우는 표는 고르고, 사고로 두 번 비었던 표는 고르지 않다.
func regular(at []int) bool {
	if len(at) < 3 {
		return false
	}
	lo, hi := at[0], at[0]
	for i := 1; i < min(len(at), 4); i++ {
		lo, hi = min(lo, at[i]-at[i-1]), max(hi, at[i]-at[i-1])
	}
	return hi-lo <= lo/4
}

var digits = regexp.MustCompile(`[0-9]+`)

func tagPos(p uint64) string     { return fmt.Sprintf("%016X", p) }
func tagTime(t time.Time) string { return strconv.FormatInt(t.UnixMilli(), 10) }

// cutLine 은 이 줄이 끊겼다고 적어 둔다. 다음 백업이 새 줄을 시작한다.
func (a *App) cutLine(item string) {
	a.hush(item)
	st := a.dbState(item)
	if st.Line != "" {
		st.Left, st.Line = st.Line, ""
	}
	_ = a.saveDBState(item, st)
}

// saveTail 은 끊긴 줄에 받아 두고 아직 담지 못한 변경 기록을, 옛 줄의 번호로 담고 나서 치운다. 사고 직전의 몇 분이 여기에 있다.
// 저장소에 닿지 못하면 치우지 않고 오류를 준다. 이어지지 않아 쓸 수 없는 것은 그냥 치운다. a.logs를 잡고 부른다.
func (a *App) saveTail(ctx context.Context, x engine.Session, store string, it core.Item, src dbsrc.Source) error {
	st := a.dbState(it.ID)
	if st.Left == "" {
		return nil
	}
	if st.Store != store { // 짝이 되는 전체 사본이 이 저장소에 없어 담아도 되살릴 수 없다. 보관할 곳을 바꿀 때 옛 곳에 마지막으로 담았고, 못 담았으면 그때 말했다
		return a.dropTail(it.ID, st)
	}
	d, err := os.MkdirTemp(a.path("work"), "tail-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(d)
	from, err := src.Collect(a.wal(it.ID), filepath.Join(d, drill.WALDir), core.LogHead{})
	var h core.LogHead
	if err == nil {
		h, err = src.Tail(ctx, filepath.Join(d, drill.WALDir), st.Last, st.Seal)
	}
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case err == nil:
		h.Item, h.From, h.Files = it.ID, from, pieces(it.Kind, filepath.Join(d, drill.WALDir))
		end, err := src.Pos(h.End)
		if err != nil {
			return err
		}
		b, err := json.Marshal(h)
		if err != nil {
			return err
		}
		if err = os.WriteFile(filepath.Join(d, drill.LogName), b, 0o600); err != nil {
			return err
		}
		q, err := x.Backup(ctx, engine.BackupSpec{ReadFrom: d, RecordAs: "/" + it.ID + "/log",
			Tags: map[string]string{"item": it.ID, "kind": engine.KindLog, "from": from, "system": h.System, "line": st.Left, "end": tagPos(end), "at": tagTime(h.At)}}, nil)
		if err == nil && q.Failed > 0 {
			err = engine.ErrPartial
		}
		if err != nil {
			return err
		}
	case !errors.Is(err, dbsrc.ErrLogBroken) && !errors.Is(err, dbsrc.ErrNoLog) && !errors.Is(err, os.ErrNotExist):
		return err
	}
	return a.dropTail(it.ID, st)
}

// pieces 는 담는 조각마다의 크기다. PostgreSQL의 조각은 크기가 늘 같아 적을 것이 없다.
func pieces(kind, dir string) map[string]int64 {
	if kind == "postgres" {
		return nil
	}
	out := map[string]int64{}
	l, _ := os.ReadDir(dir)
	for _, e := range l {
		if i, err := e.Info(); err == nil && mylog.Number(e.Name()) > 0 {
			out[e.Name()] = i.Size()
		}
	}
	return out
}

func (a *App) dropTail(item string, st dbState) error {
	if err := os.RemoveAll(a.wal(item)); err != nil {
		return err
	}
	st.Left = ""
	return a.saveDBState(item, st)
}

func notReady(detail string) error { return fmt.Errorf("%w\n%s", problem(core.ProbDBNotReady), detail) }

// putLog 는 지금까지의 변경 기록에 이름표를 남기고, 받아 둔 조각을 모두 한 사본으로 담는다. a.logs를 잡고 부른다.
func (a *App) putLog(ctx context.Context, x engine.Session, it core.Item, src dbsrc.Source) (h core.LogHead, snap string, err error) {
	st := a.dbState(it.ID)
	defer func() {
		if errors.Is(err, dbsrc.ErrLogBroken) {
			a.cutLine(it.ID)
		}
	}()
	if st.Line == "" {
		return h, "", dbsrc.ErrLogBroken
	}
	h, err = src.Stamp(ctx, a.wal(it.ID), core.NewID("drc_l"), time.Minute)
	if b, e := src.Pos(h.LSN); e == nil && st.Last.Name != "" { // 서버가 옛 모습으로 돌아갔으면 받기부터 되지 않는다. 자리를 먼저 본다
		if was, e := src.Pos(st.Last.LSN); e == nil && b < was {
			return h, "", fmt.Errorf("%w\n서버가 전보다 앞의 자리로 돌아갔습니다", dbsrc.ErrLogBroken)
		}
	}
	if err != nil {
		return
	}
	d, err := os.MkdirTemp(a.path("work"), "log-")
	if err != nil {
		return
	}
	defer os.RemoveAll(d)
	if h.From, err = src.Collect(a.wal(it.ID), filepath.Join(d, drill.WALDir), h); err != nil {
		return
	}
	if err = src.Linked(ctx, filepath.Join(d, drill.WALDir), st.Last, st.Seal, h); err != nil {
		return
	}
	h.Item, h.Files = it.ID, pieces(it.Kind, filepath.Join(d, drill.WALDir))
	end, err := src.Pos(h.End)
	if err != nil {
		return
	}
	b, err := json.Marshal(h)
	if err != nil {
		return
	}
	if err = os.WriteFile(filepath.Join(d, drill.LogName), b, 0o600); err != nil {
		return
	}
	s, err := x.Backup(ctx, engine.BackupSpec{ReadFrom: d, RecordAs: "/" + it.ID + "/log",
		Tags: map[string]string{"item": it.ID, "kind": engine.KindLog, "from": h.From, "system": h.System, "line": st.Line, "end": tagPos(end), "at": tagTime(h.At)}}, nil)
	if err == nil && s.Failed > 0 {
		err = engine.ErrPartial
	}
	if err == nil {
		st.Last = h
		if st.Seal, err = src.Seal(filepath.Join(d, drill.WALDir), h); err != nil {
			return h, s.ID, err
		}
		err = a.saveDBState(it.ID, st)
	}
	return h, s.ID, err
}

// SaveLog 는 변경 기록을 저장소에 담고 결과를 적는다. 5분마다 돈다. 전체 백업이나 시험과 나란히 돈다.
func (a *App) SaveLog(ctx context.Context, it core.Item) (r core.Run, err error) {
	if err = a.logs.wait(ctx); err != nil {
		return
	}
	defer a.logs.Unlock()
	return a.saveLog(ctx, it)
}

// turn 은 기다리다가 그만둘 수 있는 잠금이다. 멈춘 저장소를 기다리는 일 뒤에 다른 일이 끝없이 서 있지 않게 한다.
type turn chan struct{}

func (t turn) wait(ctx context.Context) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	select {
	case t <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (t turn) Lock()   { t <- struct{}{} }
func (t turn) Unlock() { <-t }

// farewell 은 담지 못한 DB와, 옛 곳에서 되돌릴 수 있는 마지막 시각을 말한다. 말없이 버리지 않는다.
// 화면을 닫아도 담기는 이어 하고, 못 담은 것은 기록에도 남긴다.
func (a *App) farewell(ctx context.Context, t core.Target, wait time.Duration) string {
	ctx = context.WithoutCancel(ctx)
	old, err := a.store("")
	if err != nil {
		return ""
	}
	var lost []string
	for _, it := range t.Items {
		st := a.dbState(it.ID)
		if it.DB == nil || len(st.Bases) == 0 || st.Store != old.ID { // 옛 곳에 이 DB의 사본이 없다. 담아도 되살릴 수 없다
			continue
		}
		start := a.now()
		err := a.lastLog(ctx, it, wait)
		if err == nil {
			continue
		}
		if errors.Is(err, context.DeadlineExceeded) {
			wait = min(wait, 10*time.Second) // 멈춘 곳일 수 있다. 나머지 DB는 짧게만 기다린다
		} else if q := a.dbState(it.ID); q.Line == "" && q.Left == "" { // 끊긴 줄의 남은 것은 담고 치웠다
			continue
		}
		_ = a.recordLog(core.Run{Target: t.ID, Item: it.ID, Job: engine.KindLog, Store: old.ID, Start: start, End: a.now(), Result: core.ResFailed, Problems: []core.Problem{{Code: problemCode(err)}}})
		lost = append(lost, fmt.Sprintf("%s(%s)", it.Name, st.Last.At.In(core.KST).Format(time.DateTime)))
	}
	if len(lost) == 0 {
		return ""
	}
	return "옛 곳에 마지막 변경 기록을 담지 못했습니다. 옛 곳에 마지막으로 담은 시각: " + strings.Join(lost, ", ")
}

// lastLog 는 보관할 곳을 바꾸기 전에 옛 곳에 마지막으로 담아 본다. 옛 곳이 멈춰서 옮기는 것일 수 있으므로, 얼마 기다리다가 돌던 담기까지 그만두게 하고 돌아온다.
func (a *App) lastLog(ctx context.Context, it core.Item, wait time.Duration) error {
	ctx, stop := context.WithTimeout(ctx, wait)
	defer stop()
	if err := a.logs.wait(ctx); err != nil {
		a.mu.Lock()
		if a.logStop != nil {
			a.logStop()
		}
		a.mu.Unlock()
		return err
	}
	done := make(chan error, 1)
	go func() {
		defer a.logs.Unlock()
		_, err := a.saveLog(ctx, it)
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// saveLog 는 a.logs를 잡고 부른다.
func (a *App) saveLog(ctx context.Context, it core.Item) (r core.Run, err error) {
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
	ctx, stop := context.WithTimeout(ctx, time.Hour) // 멈춘 저장소를 끝없이 기다리지 않는다
	a.mu.Lock()
	a.logStop = stop
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.logStop = nil
		a.mu.Unlock()
		stop()
	}()
	r = core.Run{Target: a.Target().ID, Item: it.ID, Job: engine.KindLog, Store: s.ID, Start: a.now()}
	h, snap, err := func() (h core.LogHead, snap string, err error) {
		broken := a.broken1(it.ID) || st.Line == ""
		if broken {
			a.cutLine(it.ID)
			if a.dbState(it.ID).Left == "" {
				return h, "", problem(core.ProbLogBroken)
			}
		} else if err = a.listen(it, src); err != nil {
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
		if broken {
			_ = a.saveTail(ctx, x, s.ID, it, src) // 못 담으면 다음에 다시 한다
			return h, "", problem(core.ProbLogBroken)
		}
		if h, snap, err = a.putLog(ctx, x, it, src); a.broken1(it.ID) || errors.Is(err, dbsrc.ErrLogBroken) {
			return h, "", problem(core.ProbLogBroken)
		}
		if last := st.Bases[len(st.Bases)-1]; err == nil && (h.System != st.System || h.From[8:] > last.From[8:]) {
			return h, "", problem(core.ProbLogBroken)
		}
		return
	}()
	r.End = a.now()
	if err != nil {
		if ctx.Err() == context.Canceled { // 시간이 다 된 것은 실패로 적는다
			return r, ctx.Err()
		}
		r.Result, r.Problems = core.ResFailed, []core.Problem{{Code: problemCode(dbsrc.Named(err))}}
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
			if src, err := a.source(it); err == nil && st.Line != "" && !a.broken1(it.ID) {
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
