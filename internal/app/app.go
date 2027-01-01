// Package app 은 일꾼이다. 일정대로 백업하고, 되살려 보고, 기록한다. 화면과 명령은 모두 여기에 부탁한다.
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/workload"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/drill"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine/kopia"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/manifest"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/paper"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform/local"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/third_party"
)

// Version 은 빌드할 때 넣는다.
var Version = "dev"

// Options 는 자리들이다. 비우면 정해진 자리를 쓴다.
type Options struct {
	Dir      string // 상태 폴더
	Engine   string // 엔진 파일
	Programs string // drc-fetch와 drc-drill이 있는 폴더
	Now      func() time.Time
}

type App struct {
	loadMode   workload.Settings
	pauseUntil time.Time
	tempTag    string // Windows 상태 폴더에서 노아가 만든 임시 자료의 이름표
	o          Options
	plat       platform.Platform
	eng        engine.Engine
	lock       net.Listener // 이 상태 폴더를 쓰는 일꾼은 하나뿐이다
	ledger     *core.Ledger

	mu      sync.Mutex
	target  core.Target
	evs     []core.Evidence
	jobs    []*Job // 줄마다 앞의 것이 지금 도는 것
	done    []*Job
	wake    chan struct{}
	wakeFar chan struct{}
	askTwo  map[string][2]int // 종이 확인: 물어본 묶음
	web     *webUI
	quit    chan struct{}   // drc stop
	life    context.Context // 일꾼이 켜져 있는 동안
	die     context.CancelFunc
	logStop func()               // 지금 도는 담기를 그만두게 한다. a.mu로 지킨다
	logs    turn                 // 변경 기록을 담거나 치우는 일은 한 번에 하나
	recv    map[string]*receiver // DB마다 변경 기록 받기
	exMu    sync.Mutex           // 훈련. a.mu보다 먼저 잡는다
	ex      *core.Exercise
	exPaper *paper.Paper         // 사람이 친 종이의 값. 메모리에만 있다
	exLock  string               // 훈련에서 건드려진 것을 알고 부탁한 잠금 늘리기
	heavy   int                  // 디스크를 많이 쓰는 일이 몇 개 도는지
	fresh   map[string]core.Run  // 기록장에 아직 적지 않은 가장 새 변경 기록 사본
	making  sync.Mutex           // 보관할 곳을 만들거나 바꾸는 일은 한 번에 하나
	tried   map[string]time.Time // 때가 돼서 스스로 백업한 마지막 때. 기록장에 못 적을 때만 본다
	farAt   map[string]farTimes  // 다른 장소마다: 마지막으로 해 본 때
	// again 은 한 순간을 붙잡은 사본(from)에서 읽은 기록표를 원본(root)에 다시 묻는 일이다. 쓰던 파일의 끝이 아직 디스크에 안 내려갔으면 붙잡은 사본에는 0으로
	// 들어 있다. 엔진도 기록표도 같은 0을 읽으므로, 다시 묻지 않으면 틀린 것이 "모두 같음"이 된다. 비어 있으면 붙잡지 않고 원래 자리를 읽는다.
	// 리눅스에는 붙잡는 기능이 없어 비어 있다. Windows는 아직 제 순서(backup_windows.go)로 백업한다.
	again  func(t *manifest.Table, from, root string) error
	unsaid bool // 결과를 기록장에 쓰지 못한 적이 있다. 쓸 수 있을 때까지 아무것도 초록이 아니다
}

// Job 은 사람이 시켰거나 일정이 시킨 일 하나다. 한 줄에서 한 번에 하나씩만 돈다.
type Job struct {
	ID     string    `json:"id"`
	Kind   string    `json:"kind"` // backup, drill, restore, read_part, copy, lock, fit
	Item   string    `json:"item,omitempty"`
	Store  string    `json:"store,omitempty"`
	Snap   string    `json:"snapshot,omitempty"`
	Step   string    `json:"step"`
	Done   int64     `json:"done"`
	Total  int64     `json:"total"`
	Start  time.Time `json:"start,omitzero"`
	End    time.Time `json:"end,omitzero"`
	Error  string    `json:"error,omitempty"`
	Detail string    `json:"detail,omitempty"`
	Result any       `json:"result,omitempty"`

	far    bool // 다른 장소로 보내는 줄
	anew   bool // 이미 시작한 같은 일로 대신하지 않는다
	do     func(context.Context, *Job) (any, error)
	cancel context.CancelFunc
	fin    chan struct{}
}

// DefaultDir 은 상태 폴더의 자리다.
func DefaultDir() string {
	if d := os.Getenv("DRC_HOME"); d != "" {
		return d
	}
	if d := os.Getenv("XDG_DATA_HOME"); filepath.IsAbs(d) {
		return filepath.Join(d, "drc")
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(h, ".local", "share", "drc")
}

// FindEngine 은 우리와 함께 깔린 엔진만 찾는다. PATH나 지금 폴더에서 찾지 않는다.
func FindEngine() string {
	if e := os.Getenv("DRC_ENGINE"); filepath.IsAbs(e) {
		return e
	}
	return filepath.Join(programs(), "engine", "kopia")
}

// LocalHost 는 이 컴퓨터에 시험 칸을 여는 쪽이다. 일꾼 없이 되살릴 때 쓴다.
func LocalHost() drill.Host { return drill.Host{Plat: local.New(""), Programs: programs()} }

func programs() string {
	self, err := os.Executable()
	if err != nil {
		return ""
	}
	if real, err := filepath.EvalSymlinks(self); err == nil {
		self = real
	}
	return filepath.Dir(self)
}

// Open 은 상태 폴더를 열고 혼자 쓰는지 확인한다.
func Open(o Options) (*App, error) {
	if o.Dir == "" {
		o.Dir = DefaultDir()
	}
	if o.Engine == "" {
		o.Engine = FindEngine()
	}
	if o.Programs == "" {
		o.Programs = programs()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if !filepath.IsAbs(o.Dir) {
		return nil, errors.New("상태 폴더의 자리를 정하지 못했습니다")
	}
	if err := os.MkdirAll(o.Dir, 0o700); err != nil {
		return nil, err
	}
	a := &App{o: o, plat: local.New(filepath.Join(o.Dir, "secrets")), wake: make(chan struct{}, 1), wakeFar: make(chan struct{}, 1), farAt: map[string]farTimes{}, quit: make(chan struct{}, 1), askTwo: map[string][2]int{}, recv: map[string]*receiver{}, fresh: map[string]core.Run{}, logs: make(turn, 1)}
	a.life, a.die = context.WithCancel(context.Background())
	if ps := a.plat.CheckInstall(o.Dir); len(ps) > 0 {
		return nil, fmt.Errorf("안전하지 않아 켜지 않습니다: %s", ps[0].Text)
	}
	var err error
	if a.lock, err = a.plat.ListenLocal(o.Dir); err != nil {
		return nil, err
	}
	if err := a.load(); err != nil {
		_ = a.lock.Close()
		return nil, err
	}
	// 앞에서 갑자기 꺼졌으면 남은 임시 설정(열쇠가 들어 있을 수 있다)과 시험 폴더를 치운다
	if err := a.prepareTemp(); err != nil {
		_ = a.lock.Close()
		return nil, err
	}
	a.eng = kopia.Engine{Path: o.Engine, TempDir: a.path("tmp"), TempTag: a.tempTag}
	a.loadExercise()
	return a, os.MkdirAll(filepath.Join(o.Dir, "manifests"), 0o700)
}

// removeAll 은 되살린 폴더도 지운다. 되살린 폴더에는 쓰기 권한이 없는 것이 있을 수 있다.
func removeAll(p string) error {
	if err := os.RemoveAll(p); err == nil {
		return nil
	}
	_ = filepath.WalkDir(p, func(q string, d os.DirEntry, err error) error {
		if d != nil && d.IsDir() {
			_ = os.Chmod(q, 0o700)
		}
		return nil
	})
	return os.RemoveAll(p)
}

func (a *App) path(n ...string) string { return filepath.Join(append([]string{a.o.Dir}, n...)...) }
func (a *App) now() time.Time          { return a.o.Now() }

func (a *App) load() error {
	b, err := os.ReadFile(a.path("target.json"))
	switch {
	case errors.Is(err, os.ErrNotExist):
		pin := third_party.PinnedEngine()
		h := a.plat.Describe()
		a.target = core.Target{Format: core.FormatTarget, ID: core.NewID("t"), Name: h.Name, OS: h.OS, AlwaysOn: true, Items: []core.Item{}, Stores: []core.Store{},
			Keep: core.Keep{Daily: 30, Weekly: 8, Monthly: 12}, Engine: core.EngineRef{Name: pin.Name, Version: pin.Version}}
	case err != nil:
		return err
	default:
		if a.target, err = core.ParseTarget(b); err != nil {
			return fmt.Errorf("설정을 읽지 못했습니다: %w", err)
		}
	}
	var broken error // 여는 쪽이 반만 쓴 마지막 줄을 먼저 치운다. 그다음에 읽는다
	if a.ledger, broken = core.OpenLedger(a.path("ledger.jsonl")); broken != nil && !errors.Is(broken, core.ErrLedgerBroken) {
		return broken
	}
	if a.evs, err = core.ReadLedger(a.path("ledger.jsonl")); err != nil {
		return err
	}
	if broken != nil {
		return nil // 화면은 연다. 판정은 모두 "모름"이 되고, 새 기록은 쓰지 않는다
	}
	a.closeGap()
	return nil
}

// closeGap 은 기록이 빠졌다는 사실을 기록장에 적는다. 적지 못하면 적을 수 있을 때까지 unsaid다.
func (a *App) closeGap() {
	why := a.ledger.Gap()
	if a.unsaid {
		why = core.GapLost
	}
	if why == "" {
		return
	}
	e := core.Evidence{Check: &core.Check{Target: a.target.ID, What: "ledger", At: a.now(), Value: core.CheckValue{Reason: why}}}
	if a.unsaid = a.ledger.Append(&e) != nil; !a.unsaid {
		a.evs = append(a.evs, e)
		a.ledger.CloseGap()
	}
}

// mute 는 결과를 기록장에 적을 수 없는 때다. a.mu를 잡고 부른다.
func (a *App) mute() bool { return a.ledger == nil || a.unsaid }

// broken 은 기록장이 깨져 새로 시작할 수 있는지다. a.mu를 잡고 부른다.
func (a *App) broken() bool { return a.ledger == nil || core.Unreadable(a.target, a.evs) }

// ResetRecords 는 깨진 기록장을 옆으로 옮겨 두고 새로 시작한다. 멀쩡한 기록장에는 하지 않는다: 나쁜 결과를 지우는 단추가 되면 안 된다.
// 사본은 그대로 있다. 다시 되살려 볼 때까지 모두 "모름"이다.
func (a *App) ResetRecords() (moved string, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.broken() {
		return "", errors.New("기록장이 깨지지 않았습니다. 새로 시작할 까닭이 없습니다")
	}
	led := a.path("ledger.jsonl")
	moved = a.path("ledger-깨짐-" + a.now().In(core.KST).Format("20060102-150405"))
	if err := os.Mkdir(moved, 0o700); err != nil {
		return "", err
	}
	for _, x := range []string{"", ".head", ".gap"} {
		if err := os.Rename(led+x, filepath.Join(moved, "ledger.jsonl"+x)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	a.ledger, a.evs = nil, nil
	l, err := core.OpenLedger(led)
	if err != nil {
		return moved, err
	}
	a.ledger, a.unsaid = l, true // 앞의 기록이 없다는 것을 첫 줄에 적는다
	a.closeGap()
	return moved, nil
}

// change 는 설정을 고쳐서 확인한 다음 저장한다. 하나라도 어긋나면 아무것도 바뀌지 않는다.
func (a *App) change(f func(t *core.Target) error) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	b, _ := json.Marshal(a.target)
	var t core.Target
	if err := json.Unmarshal(b, &t); err != nil {
		return err
	}
	if err := f(&t); err != nil {
		return err
	}
	if err := t.Validate(); err != nil {
		return err
	}
	b, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	if _, err := core.ParseTarget(b); err != nil { // 다시 못 읽을 설정은 쓰지 않는다
		return err
	}
	if err := writeFile(a.path("target.json"), b); err != nil {
		return err
	}
	a.target = t
	return nil
}

func writeFile(p string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(p), ".new-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), p)
}

// Target 은 지금 설정의 사본이다.
func (a *App) Target() (t core.Target) {
	a.mu.Lock()
	defer a.mu.Unlock()
	b, _ := json.Marshal(a.target)
	_ = json.Unmarshal(b, &t)
	return
}

func (a *App) Evidence() []core.Evidence {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := slices.Clone(a.evs)
	for _, r := range a.fresh { // 기록장에 아직 적지 않은 것은 그것이 끝난 때의 자리에 끼운다
		i := len(out)
		for i > 0 && seqOf(out[i-1]) > r.Seq {
			i--
		}
		out = slices.Insert(out, i, core.Evidence{Run: &r})
	}
	return out
}

// ledgerEvidence 는 기록장에 적힌 것만이다.
func (a *App) ledgerEvidence() []core.Evidence {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.evs)
}

// Verdict 는 저장해 둔 답이 아니라 언제나 증거에서 다시 계산한 답이다.
func (a *App) Verdict() core.Verdict {
	evs := a.Evidence()
	a.mu.Lock()
	if a.unsaid {
		evs = append(evs, core.Evidence{Bad: "결과를 기록장에 쓰지 못했습니다. 디스크의 빈자리와 상태 폴더의 권한을 확인하세요"})
	}
	a.mu.Unlock()
	return core.Judge(a.Target(), evs, a.now())
}

func (a *App) record(e core.Evidence) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ledger == nil {
		return core.ErrLedgerBroken
	}
	if a.unsaid {
		a.closeGap()
	}
	err := a.ledger.Append(&e)
	if err != nil { // 나쁜 결과였을 수도 있다. 다시 켜도 잊지 않게 표시를 남긴다
		a.unsaid = true
		a.ledger.MarkGap(core.GapLost)
		return fmt.Errorf("결과를 기록장에 쓰지 못했습니다: %w", err)
	}
	a.evs = append(a.evs, e)
	return nil
}

func (a *App) item(id string) (core.Item, error) {
	for _, it := range a.Target().Items {
		if it.ID == id {
			return it, nil
		}
	}
	return core.Item{}, errors.New("그런 항목이 없습니다")
}

// store 는 저장소 하나를 준다. id를 비우면 사무실 저장소다.
func (a *App) store(id string) (core.Store, error) {
	for _, s := range a.Target().Stores {
		if s.ID == id || id == "" && s.Place == core.PlaceOffice {
			return s, nil
		}
	}
	if id == "" {
		return core.Store{}, errors.New("보관할 곳을 아직 정하지 않았습니다")
	}
	return core.Store{}, errors.New("그런 보관하는 곳이 없습니다")
}

func repoOf(s core.Store) engine.Repo { return paper.PlaceOf(s).Repo() }

const passwordName = "data.password"

// 다른 장소의 열쇠는 셋이다(DESIGN 7.3). 읽는 일은 모두 읽기만 되는 열쇠로 한다. 지울 수 있는 열쇠는 받아도 저장하지 않는다.
const (
	keyUp   = ".up"
	keyRead = ".recovery"
	keyLock = ".lock"
)

// secrets 는 저장소를 읽을 때 쓴다.
func (a *App) secrets(s core.Store) (engine.Secrets, error) { return a.key(s, keyRead) }

func (a *App) key(s core.Store, role string) (engine.Secrets, error) {
	p, err := a.plat.LoadSecret(passwordName)
	if err != nil {
		return engine.Secrets{}, errors.New("자료 암호를 읽지 못했습니다")
	}
	out := engine.Secrets{Password: engine.NewSecret(string(p))}
	if s.Kind == "s3" {
		k, err1 := a.plat.LoadSecret(s.ID + role + ".access")
		v, err2 := a.plat.LoadSecret(s.ID + role + ".secret")
		if err1 != nil || err2 != nil {
			return out, errors.New("저장소 열쇠를 읽지 못했습니다")
		}
		out.AccessKey, out.SecretKey = string(k), engine.NewSecret(string(v))
	}
	return out, nil
}

// inside 는 p가 dir 안(또는 같은 곳)인지 본다. 둘 다 링크를 푼 절대 경로여야 한다.
func inside(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && filepath.IsLocal(rel)
}

// real 은 링크를 모두 푼 경로다. 아직 없는 곳이면 있는 윗폴더까지 푼다.
func real(p string) (string, error) {
	if !filepath.IsAbs(p) {
		return "", errors.New("전체 경로(/로 시작하는 경로)를 적어 주세요")
	}
	p = filepath.Clean(p)
	for q, tail := p, ""; ; {
		if r, err := filepath.EvalSymlinks(q); err == nil {
			return filepath.Join(r, tail), nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if q == filepath.Dir(q) {
			return p, nil
		}
		tail, q = filepath.Join(filepath.Base(q), tail), filepath.Dir(q)
	}
}

// ownPart 는 지킬 폴더 안에 있는 노아의 상태 폴더다. 비밀과 시험 폴더가 있는 곳이라 언제나 뺀다.
func (a *App) ownPart(src string) []string {
	home, err := real(a.o.Dir)
	if err != nil || !inside(home, src) {
		return nil
	}
	rel, _ := filepath.Rel(src, home)
	return []string{filepath.ToSlash(rel)}
}

// AddFolder 는 지킬 폴더를 하나 더한다.
func (a *App) AddFolder(path, name string) (id string, err error) {
	src, err := real(path)
	if err != nil {
		return "", err
	}
	if src != filepath.Clean(path) { // 링크가 나중에 다른 곳을 가리키면 엉뚱한 폴더를 지키게 된다
		return "", fmt.Errorf("이 경로에는 링크가 들어 있습니다. 링크가 바뀌어도 노아는 따라가지 않으므로 진짜 경로를 골라 주세요: %s", src)
	}
	st, err := os.Stat(src)
	if err != nil || !st.IsDir() {
		return "", fmt.Errorf("폴더를 찾을 수 없습니다: %s", path)
	}
	home, err := real(a.o.Dir)
	if err != nil {
		return "", err
	}
	if inside(src, "/drc") {
		return "", errors.New("/drc는 노아가 시험 칸 안에서 쓰는 이름이라 되살려 볼 수 없습니다. 폴더 이름을 바꾼 뒤 더해 주세요")
	}
	if inside(src, home) {
		return "", errors.New("노아의 설정 폴더는 지킬 폴더로 고를 수 없습니다. 설정은 사본마다 함께 들어갑니다")
	}
	id = core.NewID("i")
	return id, a.change(func(t *core.Target) error {
		it := core.Item{ID: id, Name: strings.TrimSpace(name), Kind: "folder", Rank: 1, Scope: core.Scope{Path: src},
			Schedule: core.Schedule{Full: "daily@02:00"}, Tests: core.Tests{OfficeDays: 92, FarDays: 92}}
		if it.Name == "" {
			it.Name = filepath.Base(src)
		}
		it.Scope.Exclude = a.ownPart(src) // 화면에 뺀 것으로 보인다
		for _, o := range t.Items {
			if o.Scope.Path == src {
				return errors.New("이미 지키고 있는 폴더입니다")
			}
		}
		for _, s := range t.Stores {
			if s.Kind == "folder" && (inside(s.Path, src) || inside(src, s.Path)) {
				return errors.New("보관하는 곳이 지킬 폴더 안에 있거나 그 반대입니다. 서로 다른 곳을 고르세요")
			}
		}
		t.Items = append(t.Items, it)
		return nil
	})
}

// SetItem 은 사람이 정하는 것만 바꾼다: 이름, 범위, 목표, 일정. 자리(경로)는 바꾸지 않는다.
func (a *App) SetItem(id string, name string, scope core.Scope, goal core.Goal, sched core.Schedule) error {
	return a.change(func(t *core.Target) error {
		for i := range t.Items {
			it := &t.Items[i]
			if it.ID != id {
				continue
			}
			if err := fewRules(scope); err != nil {
				return err
			}
			scope = tidy(scope, it.Scope.Path)
			scope.Path = it.Scope.Path
			for _, own := range a.ownPart(scope.Path) { // 사람이 칸을 비워도 비밀이 사본에 들어가면 안 된다
				if it.Kind == "folder" && !slices.Contains(scope.Exclude, own) {
					scope.Exclude = append(scope.Exclude, own)
				}
			}
			if err := checkScope(it.Kind, scope); err != nil {
				return err
			}
			it.Scope, it.Goal, it.Schedule = scope, goal, sched
			if name = strings.TrimSpace(name); name != "" {
				it.Name = name
			}
			return nil
		}
		return errors.New("그런 항목이 없습니다")
	})
}

// RemoveItem 은 더는 지키지 않게 한다. 이미 뜬 사본은 지우지 않는다.
func (a *App) RemoveItem(id string) error {
	it, err := a.item(id)
	if err != nil {
		return err
	}
	a.mu.Lock()
	for _, j := range a.jobs { // 하던 일을 멈춘다. 없앤 뒤에 백업이 끝나면 운영 DB에 우리 자리가 남는다
		if j.Item == id && j.cancel != nil {
			j.cancel()
		}
	}
	a.mu.Unlock()
	if err := a.change(func(t *core.Target) error {
		n := len(t.Items)
		t.Items = slices.DeleteFunc(t.Items, func(it core.Item) bool { return it.ID == id })
		if len(t.Items) == n {
			return errors.New("그런 항목이 없습니다")
		}
		return nil
	}); err != nil || it.DB == nil {
		return err
	}
	return a.leaveDB(it)
}

// AddOffice 는 가까운 곳(다른 디스크, 외장 디스크, 공유 폴더)에 저장소를 만든다.
func (a *App) AddOffice(ctx context.Context, path string) (id string, err error) {
	id, _, err = a.office(ctx, path, false)
	return
}

// MoveOffice 는 보관할 곳을 새 폴더로 바꾼다. note는 옛 곳에 마지막으로 담지 못한 것이 있을 때의 알림이다. 옛 폴더는 건드리지 않는다. 옛 저장소에서 되살려 본 것은 새 저장소의 증거가 되지 않는다.
func (a *App) MoveOffice(ctx context.Context, path string) (id, note string, err error) {
	return a.office(ctx, path, true)
}

func (a *App) office(ctx context.Context, path string, move bool) (id, note string, err error) {
	a.making.Lock() // 저장소 만들기는 오래 걸린다. 둘이 함께 만들면 나중 것이 먼저 것의 자료 암호를 덮는다
	defer a.making.Unlock()
	dst, err := real(path)
	if err != nil {
		return "", "", err
	}
	if st, err := os.Stat(filepath.Dir(dst)); err != nil || !st.IsDir() {
		return "", "", fmt.Errorf("보관할 곳의 윗폴더가 없습니다: %s", filepath.Dir(dst))
	}
	t := a.Target()
	home, _ := real(a.o.Dir)
	if inside(dst, "/drc") {
		return "", "", errors.New("/drc는 노아가 시험 칸 안에서 쓰는 이름이라 되살려 볼 수 없습니다. 다른 이름의 폴더를 고르세요")
	}
	if inside(dst, home) || inside(home, dst) {
		return "", "", errors.New("노아의 설정 폴더에는 보관할 수 없습니다")
	}
	for _, it := range t.Items {
		if it.Scope.Path != "" && (inside(dst, it.Scope.Path) || inside(it.Scope.Path, dst)) {
			return "", "", errors.New("지킬 폴더 안에는 보관할 수 없습니다. 다른 디스크나 외장 디스크를 고르세요")
		}
	}
	for _, s := range t.Stores {
		if s.Kind == "folder" && (inside(dst, s.Path) || inside(s.Path, dst)) && move {
			return "", "", errors.New("지금 쓰는 곳과 겹칩니다. 다른 폴더를 고르세요")
		}
		if s.Place == core.PlaceOffice && !move {
			return "", "", errors.New("가까운 보관 장소는 하나입니다. 바꾸려면 보관하는 곳 화면이나 drc move를 쓰세요")
		}
	}
	if _, err := a.plat.LoadSecret(passwordName); err != nil {
		if !errors.Is(err, os.ErrNotExist) { // 읽지 못하는 것과 없는 것은 다르다. 있던 암호를 덮으면 전의 사본을 영영 못 연다
			return "", "", fmt.Errorf("전에 만든 자료 암호가 있는데 읽지 못했습니다. 덮어쓰지 않았습니다: %w", err)
		}
		if err := a.plat.SaveSecret(passwordName, []byte(paper.NewPassword())); err != nil {
			return "", "", err
		}
	}
	s := core.Store{ID: core.NewID("s"), Place: core.PlaceOffice, Kind: "folder", Path: dst}
	sec, err := a.secrets(s)
	if err != nil {
		return "", "", err
	}
	if ents, err := os.ReadDir(dst); err == nil && len(ents) > 0 {
		if _, err := os.Stat(filepath.Join(dst, "kopia.repository.f")); err != nil {
			return "", "", errors.New("보관할 폴더가 비어 있지 않습니다. 새 폴더 이름을 적어 주세요")
		}
	}
	err = a.eng.Create(ctx, repoOf(s), sec)
	if errors.Is(err, engine.ErrRepoExists) { // 우리 암호로 열리는 저장소면 이어 쓴다. 아니면 건드리지 않는다
		x, oerr := a.eng.Open(ctx, repoOf(s), sec, engine.OpenOpts{ReadOnly: true})
		if oerr != nil {
			return "", "", errors.New("이 폴더에는 다른 백업이 들어 있습니다. 새 폴더를 고르세요")
		}
		err = x.Close()
	}
	if err != nil {
		return "", "", err
	}
	if move { // 옛 곳의 사본은 그대로 남는다. 지금까지의 변경 기록도 짝이 있는 그곳에 마지막으로 담는다
		note = a.farewell(ctx, t, 30*time.Second)
		if _, ok := a.Far(); ok { // 새 저장소의 조각은 다른 장소에 있던 것과 섞일 수 없다. 섞으려 하면 복사가 멈춘다
			note = strings.TrimSpace(note + "\n다른 장소에는 옛 저장소의 사본이 그대로 있습니다. 새 저장소를 보내려면 \"다른 장소 더하기\"나 drc far에서 앞이름(prefix)을 새것으로 바꿔 다시 정하세요. 그때까지 다른 장소에는 새 사본이 가지 않습니다. 옛 종이는 옛 사본을 여는 데 쓰이니 버리지 마세요")
		}
	}
	return s.ID, note, a.change(func(t *core.Target) error {
		for _, it := range t.Items { // 만드는 사이에 지킬 폴더가 더해졌을 수 있다
			if it.Scope.Path != "" && (inside(dst, it.Scope.Path) || inside(it.Scope.Path, dst)) {
				return errors.New("지킬 폴더 안에는 보관할 수 없습니다. 다른 디스크나 외장 디스크를 고르세요")
			}
		}
		t.Stores = append(slices.DeleteFunc(t.Stores, func(o core.Store) bool { return o.Place == core.PlaceOffice }), s)
		t.PaperID = "" // 보관하는 곳이 바뀌면 종이를 다시 만들어야 한다
		return nil
	})
}

// Close 는 도는 일을 멈추고 문을 닫는다.
func (a *App) Close() error {
	a.mu.Lock()
	for _, j := range a.jobs {
		if j.cancel != nil {
			j.cancel()
		}
	}
	var rs []*receiver
	a.die()
	for _, r := range a.recv {
		rs = append(rs, r)
	}
	a.mu.Unlock()
	for _, r := range rs {
		<-r.done
	}
	return a.lock.Close()
}
