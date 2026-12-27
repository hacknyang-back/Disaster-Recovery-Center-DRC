package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/s3"
)

// KeyPair 는 저장소 회사가 준 열쇠 하나다.
type KeyPair struct{ Access, Secret string }

func (k KeyPair) secrets() engine.Secrets {
	return engine.Secrets{AccessKey: strings.TrimSpace(k.Access), SecretKey: engine.NewSecret(strings.TrimSpace(k.Secret))}
}

// FarSpec 은 다른 장소를 정할 때 사람이 넣는 것이다. Clean은 있으면 더 확실히 검사하고, 저장하지 않는다.
type FarSpec struct {
	Endpoint, Bucket, Prefix, Region string
	Insecure                         bool
	UploadKBps                       int64
	Up, Read, Lock, Clean            KeyPair
}

const (
	lockDays  = 30
	lockBelow = 20
)

var (
	goodBucket = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	goodPrefix = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9_-]{0,60}/){1,6}$`)
	goodRegion = regexp.MustCompile(`^[a-z0-9-]{0,32}$`)
	goodHost   = regexp.MustCompile(`^[A-Za-z0-9.:\[\]-]{1,253}$`)
)

// farStore 는 넣은 값을 가지런히 하고, 쓸 수 있는 것인지 본다. 이 값들은 엔진의 명령줄과 복구 종이의 명령에 들어간다.
func (a *App) farStore(q FarSpec) (s core.Store, err error) {
	host := strings.TrimSuffix(strings.TrimSpace(q.Endpoint), "/")
	if h, ok := strings.CutPrefix(host, "http://"); ok {
		host, q.Insecure = h, true
	}
	host = strings.TrimPrefix(host, "https://")
	if !goodHost.MatchString(host) {
		return s, errors.New("저장소 주소를 확인하세요. 예: s3.ap-northeast-2.amazonaws.com")
	}
	if q.Insecure {
		name, _, e := net.SplitHostPort(host)
		if e != nil {
			name = host
		}
		if ip := net.ParseIP(name); name != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return s, errors.New("암호화하지 않는 연결(http)은 이 컴퓨터 안의 시험용 저장소에만 씁니다. https 주소를 넣으세요")
		}
	}
	bucket, region, prefix := strings.TrimSpace(q.Bucket), strings.TrimSpace(q.Region), strings.Trim(strings.TrimSpace(q.Prefix), "/")
	if prefix == "" {
		prefix = "noah/" + a.Target().ID
	}
	prefix += "/"
	switch {
	case !goodBucket.MatchString(bucket):
		return s, errors.New("버킷 이름을 확인하세요. 영어 소문자, 숫자, 점, 줄표만 씁니다")
	case !goodPrefix.MatchString(prefix):
		return s, errors.New("앞에 붙는 이름은 영어, 숫자, 밑줄, 줄표와 /만 씁니다. 예: noah/office1")
	case !goodRegion.MatchString(region):
		return s, errors.New("지역 이름을 확인하세요. 예: ap-northeast-2")
	case q.UploadKBps < 0:
		return s, errors.New("올리기 속도는 0보다 작을 수 없습니다")
	}
	return core.Store{ID: core.NewID("s"), Place: core.PlaceFar, Kind: "s3", Endpoint: host, Bucket: bucket, Prefix: prefix, Region: region, Insecure: q.Insecure,
		UploadKBps: q.UploadKBps, Lock: &core.LockRule{Mode: "compliance", Days: lockDays, ExtendBelow: lockBelow}}, nil
}

// Far 는 정해 둔 다른 장소다.
func (a *App) Far() (s core.Store, ok bool) {
	for _, s := range a.Target().Stores {
		if s.Place == core.PlaceFar {
			return s, true
		}
	}
	return
}

// SetFar 는 다른 장소를 정한다. 실제로 올리고, 덮고, 지워 보는 검사가 끝나야 정해진다. 같은 자리를 다시 넣으면 열쇠만 바꾼다.
func (a *App) SetFar(ctx context.Context, q FarSpec) (id string, v core.CheckValue, err error) {
	ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute) // 느린 저장소에서는 화면이 기다리는 시간보다 오래 걸린다. 도중에 끊지 않는다
	defer stop()
	a.making.Lock()
	defer a.making.Unlock()
	office, err := a.store("")
	if err != nil {
		return "", v, errors.New("먼저 가까운 곳에 보관할 폴더를 정하세요. 다른 장소에는 그 폴더를 그대로 복사합니다")
	}
	s, err := a.farStore(q)
	if err != nil {
		return
	}
	for _, k := range []struct {
		name string
		k    KeyPair
	}{{"올리는 열쇠", q.Up}, {"읽기 열쇠", q.Read}, {"잠금 지기 열쇠", q.Lock}} {
		if strings.TrimSpace(k.k.Access) == "" || strings.TrimSpace(k.k.Secret) == "" {
			return "", v, fmt.Errorf("%s의 이름과 비밀값을 모두 넣으세요", k.name)
		}
	}
	old, had := a.Far()
	if had && old.Where() == s.Where() {
		s.ID = old.ID
	}
	v, err = s3.Check(ctx, repoOf(s), s3.Keys{Up: q.Up.secrets(), Read: q.Read.secrets(), Lock: q.Lock.secrets(), Clean: q.Clean.secrets()})
	if err != nil {
		return "", v, fmt.Errorf("다른 장소를 쓸 수 있는지 보다가 멈췄습니다: %w", err)
	}
	for role, k := range map[string]KeyPair{keyUp: q.Up, keyRead: q.Read, keyLock: q.Lock} {
		if err = a.plat.SaveSecret(s.ID+role+".access", []byte(strings.TrimSpace(k.Access))); err == nil {
			err = a.plat.SaveSecret(s.ID+role+".secret", []byte(strings.TrimSpace(k.Secret)))
		}
		if err != nil {
			return "", v, err
		}
	}
	if err = a.change(func(t *core.Target) error {
		t.Stores = append(slices.DeleteFunc(t.Stores, func(o core.Store) bool { return o.Place == core.PlaceFar }), s)
		t.PaperID = "" // 종이에 적힌 자리나 열쇠가 바뀌었다
		return nil
	}); err != nil {
		return
	}
	if had && old.ID != s.ID {
		a.dropKeys(old.ID)
	}
	seen := a.seen(office, s)
	if _, e := engine.Sent(seen); e != nil { // 사람이 다시 정했으니, 견줄 목록이 사라졌거나 깨졌으면 여기서부터 새로 본다
		if err = writeFile(seen, []byte("{}")); err != nil {
			return
		}
	}
	if err = a.farCheck(s, "store_fit", v); err == nil {
		a.Copy(s.ID)
	}
	return s.ID, v, err
}

// seen 은 다른 장소로 보낸 조각을 처음 본 모습의 목록이다. 달라졌으면 보내지 않는다.
func (a *App) seen(office, far core.Store) string {
	return a.path("copied-" + office.ID + "-" + far.ID + ".json")
}

func (a *App) farCheck(s core.Store, what string, v core.CheckValue) error {
	return a.record(core.Evidence{Check: &core.Check{Target: a.Target().ID, Store: s.ID, Where: s.Where(), What: what, At: a.now(), Value: v}})
}

func (a *App) dropKeys(store string) {
	for _, r := range []string{keyUp, keyRead, keyLock} {
		_ = a.plat.DeleteSecret(store + r + ".access")
		_ = a.plat.DeleteSecret(store + r + ".secret")
	}
}

// RemoveFar 는 다른 장소로 보내기를 그만둔다. 그곳의 사본은 건드리지 않는다. 지울 수도 없다.
func (a *App) RemoveFar() error {
	s, ok := a.Far()
	if !ok {
		return errors.New("정해 둔 다른 장소가 없습니다")
	}
	a.making.Lock()
	defer a.making.Unlock()
	a.mu.Lock()
	for _, j := range a.jobs { // 도는 복사도 멈춘다
		if j.Store == s.ID && j.cancel != nil {
			j.cancel()
		}
	}
	a.mu.Unlock()
	if err := a.change(func(t *core.Target) error {
		t.Stores = slices.DeleteFunc(t.Stores, func(o core.Store) bool { return o.ID == s.ID })
		t.PaperID = ""
		return nil
	}); err != nil {
		return err
	}
	a.dropKeys(s.ID)
	return nil
}

func (a *App) far(id string) (core.Store, error) {
	s, err := a.store(id)
	if err == nil && s.Place != core.PlaceFar {
		err = errors.New("다른 장소가 아닙니다")
	}
	return s, err
}

// farTimes 는 이번에 켠 뒤로 마지막으로 해 본 때다. 실패를 1초마다 되풀이하지 않으려고 외운다.
type farTimes struct{ copy, lock, fit, mark time.Time }

func (a *App) touch(store string, f func(t *farTimes)) farTimes {
	a.mu.Lock()
	defer a.mu.Unlock()
	t := a.farAt[store]
	f(&t)
	a.farAt[store] = t
	return t
}

// Copy 는 사무실 저장소를 다른 장소에 그대로 복사한다. 덮지도 지우지도 않는다.
//
// 이미 시작한 복사는 그 뒤에 백업한 것을 모른다. 그것으로 대신하면 새 사본이 가지 않았는데 "보냈다"가 된다. 그래서 끝난 뒤에 한 번 더 한다.
func (a *App) Copy(store string) *Job { return a.send(store, true) }

func (a *App) send(store string, anew bool) *Job {
	return a.enqueue(&Job{Kind: "copy", Store: store, far: true, anew: anew, do: func(ctx context.Context, j *Job) (any, error) {
		s, err := a.far(store)
		if err != nil {
			return nil, err
		}
		a.touch(s.ID, func(t *farTimes) { t.copy = a.now() })
		r := core.Run{Target: a.Target().ID, Job: "copy", Store: s.ID, Start: a.now()}
		base, err := a.copy(ctx, j, s, &r)
		r.End = a.now()
		if err != nil {
			r.Holds = nil
			if r.Result = core.ResFailed; ctx.Err() != nil {
				r.Result = core.ResInterrupted
			} else {
				r.Problems = []core.Problem{{Code: problemCode(err)}}
			}
		} else {
			r.Result = core.ResOK
		}
		if werr := a.recordQuiet("copy:"+s.ID, r, base); err == nil {
			err = werr
		}
		return r, err
	}})
}

func (a *App) copy(ctx context.Context, j *Job, s core.Store, r *core.Run) (base bool, err error) {
	office, err := a.store("")
	if err != nil {
		return
	}
	a.step(j, "새로 생긴 것을 찾습니다")
	near, err := a.secrets(office)
	if err != nil {
		return
	}
	up, err := a.key(s, keyUp)
	if err != nil {
		return
	}
	x, err := a.eng.Open(ctx, repoOf(office), near, engine.OpenOpts{ReadOnly: true})
	if err != nil {
		return false, fromOffice(err)
	}
	defer x.Close()
	there, err := x.List(ctx) // 이것들의 조각은 모두 이미 폴더에 있다. 그래서 뒤이은 복사가 끝나면 다른 장소에도 모두 있다
	if err != nil {
		return false, fromOffice(err)
	}
	r.Holds, base = a.holds(there, s.ID)
	var ids []string
	for _, h := range r.Holds {
		ids = append(ids, h.Snapshot)
	}
	if err = x.Whole(ctx, ids); err != nil { // 조각이 빠진 사본을 "다른 장소에 있다"고 적지 않는다
		return false, fromOffice(err)
	}
	a.step(j, "다른 장소로 보냅니다")
	st, err := x.CopyTo(ctx, repoOf(s), up, engine.Limits{UploadBytesPerSec: s.UploadKBps << 10, Seen: a.seen(office, s), Urgent: a.logTimes(office.ID)}, a.progress(j, 0))
	r.Files, r.Bytes = st.Blobs, st.Bytes
	if err != nil {
		return
	}
	if t := a.touch(s.ID, func(*farTimes) {}); !base && st.Blobs == 0 || !base && a.now().Sub(t.mark) < logEvidence {
		return base, nil
	}
	if base { // 보냈다는 것과 보인다는 것은 다르다. 다른 장소를 열어 정말 보이는지 본 뒤에 "있다"고 적는다
		a.step(j, "다른 장소에서 새 사본이 보이는지 엽니다")
		if err = a.visible(ctx, s, r.Holds, func() ([]engine.Snapshot, error) { return x.List(ctx) }); err != nil {
			return
		}
	}
	a.step(j, "다 올라갔다는 표시를 남깁니다")
	if err = mark(ctx, repoOf(s), up, st.Heads, newest(there, r.Holds), a.now()); err == nil {
		a.touch(s.ID, func(t *farTimes) { t.mark = a.now() })
	}
	return
}

func (a *App) visible(ctx context.Context, s core.Store, holds []core.SnapRef, again func() ([]engine.Snapshot, error)) error {
	read, err := a.key(s, keyRead)
	if err != nil {
		return err
	}
	x, err := a.eng.Open(ctx, repoOf(s), read, engine.OpenOpts{ReadOnly: true})
	if err != nil {
		return err
	}
	defer x.Close()
	all, err := x.List(ctx)
	if err != nil {
		return err
	}
	has := func(l []engine.Snapshot, id string) bool {
		return slices.ContainsFunc(l, func(q engine.Snapshot) bool { return q.ID == id })
	}
	for _, h := range holds {
		if !has(all, h.Snapshot) {
			if now, err := again(); err != nil || !has(now, h.Snapshot) { // 보내는 사이에 사무실에서 정리했으면 그 사실도 함께 갔다
				if err != nil {
					return fromOffice(err)
				}
				continue
			}
			return engine.Detail(engine.ErrConflict, "다 올렸는데 다른 장소에서 보이지 않는 사본: "+h.Snapshot)
		}
	}
	return nil
}

// expected 는 복사하는 사이에 끝난 백업을 뺀다. 조각은 함께 올라갔지만 아직 "보냈다"고 적지 않은 것이라, 남의 사본도 빠진 기록도 아니다.
func (a *App) expected(all []engine.Snapshot, far string) []engine.Snapshot {
	made, sent := map[string]bool{}, map[string]bool{}
	for _, e := range a.Evidence() {
		if r := e.Run; r != nil && r.Snapshot != "" {
			made[r.Snapshot] = true
		} else if r != nil && r.Job == "copy" && r.Store == far {
			for _, h := range r.Holds {
				sent[h.Snapshot] = true
			}
		}
	}
	return slices.DeleteFunc(slices.Clone(all), func(q engine.Snapshot) bool { return made[q.ID] && !sent[q.ID] })
}

// fromOffice 는 사무실 저장소를 열지 못한 것이 다른 장소의 탓으로 적히지 않게 한다.
func fromOffice(err error) error {
	switch {
	case errors.Is(err, context.Canceled):
		return err
	case errors.Is(err, engine.ErrCorrupt):
		return fmt.Errorf("%w: %v", engine.ErrSource, err)
	}
	return fmt.Errorf("%w: %v", engine.ErrSourceMissing, err)
}

// logTimes 는 변경 기록을 담던 때들이다. 큰 복사 도중에도 이것부터 보낸다.
func (a *App) logTimes(office string) func() [][2]time.Time {
	return func() (out [][2]time.Time) {
		for _, e := range a.Evidence() {
			if r := e.Run; r != nil && r.Job == engine.KindLog && r.Store == office && r.Snapshot != "" {
				out = append(out, [2]time.Time{r.Start, r.End})
			}
		}
		return tail(out, 200)
	}
}

// holds 는 복사가 끝나면 다른 장소에 있다고 말할 사본들이다. 새 전체 사본과, 항목마다 가장 새 변경 기록이다. 전에 적은 전체 사본은 또 적지 않는다.
func (a *App) holds(there []engine.Snapshot, far string) (out []core.SnapRef, base bool) {
	made, sent := map[string]core.Run{}, map[string]bool{}
	for _, e := range a.Evidence() {
		if r := e.Run; r != nil && r.Snapshot != "" {
			made[r.Snapshot] = *r
		} else if r != nil && r.Job == "copy" && r.Store == far && r.Result == core.ResOK {
			for _, h := range r.Holds {
				sent[h.Snapshot] = true
			}
		}
	}
	for _, q := range whole(there, "") {
		if at := q.Start; !sent[q.ID] {
			if r, ok := made[q.ID]; ok {
				at = r.AsOf
			}
			out, base = append(out, core.SnapRef{Item: q.Tags["item"], Snapshot: q.ID, AsOf: at, Kind: q.Tags["kind"]}), true
		}
	}
	logs := map[string]core.SnapRef{}
	for _, q := range there {
		if r, ok := made[q.ID]; ok && q.Tags["kind"] == engine.KindLog && !r.AsOf.Before(logs[r.Item].AsOf) { // 우리 기록에 없으면 어느 때까지 담겼는지 모른다
			logs[r.Item] = core.SnapRef{Item: r.Item, Snapshot: q.ID, AsOf: r.AsOf, Kind: engine.KindLog}
		}
	}
	for _, h := range logs {
		out = append(out, h)
	}
	slices.SortFunc(out, func(x, y core.SnapRef) int { return strings.Compare(x.Item+x.Snapshot, y.Item+y.Snapshot) })
	return
}

// newest 는 완료 표시에 적을 것이다. 항목마다 새 전체 사본 셋과 이번에 보낸 것. 되살리는 쪽은 이것으로 "더 새 사본이 있었다"는 것을 안다.
func newest(there []engine.Snapshot, holds []core.SnapRef) []core.SnapRef {
	out, n := slices.Clone(holds), map[string]int{}
	l := whole(there, "")
	slices.SortFunc(l, func(x, y engine.Snapshot) int { return y.Start.Compare(x.Start) })
	for _, q := range l {
		it := q.Tags["item"]
		if n[it]++; n[it] <= 3 && !slices.ContainsFunc(holds, func(h core.SnapRef) bool { return h.Snapshot == q.ID }) {
			out = append(out, core.SnapRef{Item: it, Snapshot: q.ID, AsOf: q.Start, Kind: q.Tags["kind"]})
		}
	}
	return out
}

func mark(ctx context.Context, r engine.Repo, up engine.Secrets, heads map[string][]byte, holds []core.SnapRef, now time.Time) error {
	r2 := r
	r2.Prefix = s3.Beside(r.Prefix, "head")
	c := s3.New(r2, up)
	defer c.Close()
	for n, b := range heads { // 머리 파일이 망가지면 암호가 있어도 열 수 없다. 옆에 한 벌 더 둔다
		if err := c.Put(ctx, n, bytes.NewReader(b)); err != nil && !errors.Is(err, s3.ErrExists) {
			return err
		}
	}
	r2.Prefix = s3.Beside(r.Prefix, "done")
	d := s3.New(r2, up)
	defer d.Close()
	b, err := json.Marshal(s3.Done{Format: "drc.done/1", At: now.UTC(), Copies: holds})
	if err != nil {
		return err
	}
	return d.Put(ctx, now.UTC().Format("20060102T150405Z")+"-"+core.NewID("d")+".json", bytes.NewReader(b))
}

// KeepLocks 는 잠금 지기다. 하루에 한 번 돈다.
func (a *App) KeepLocks(store string) *Job {
	return a.enqueue(&Job{Kind: "lock", Store: store, far: true, do: func(ctx context.Context, j *Job) (any, error) {
		s, err := a.far(store)
		if err != nil {
			return nil, err
		}
		a.touch(s.ID, func(t *farTimes) { t.lock = a.now() })
		read, err := a.key(s, keyRead)
		if err != nil {
			return nil, err
		}
		lock, err := a.key(s, keyLock)
		if err != nil {
			return nil, err
		}
		var known map[string]bool
		if office, err := a.store(""); err == nil { // 목록이 없거나 깨졌으면 복사가 그렇게 말한다
			known, _ = engine.Sent(a.seen(office, s))
		}
		a.step(j, "잠금이 끝나 가는 조각을 다시 잠급니다")
		v, err := s3.Keep(ctx, repoOf(s), read, lock, s.Lock.Days, s.Lock.ExtendBelow, a.now(), known, a.progress(j, 0))
		if err != nil {
			return nil, err
		}
		side := repoOf(s)
		side.Prefix = s3.Beside(side.Prefix, "head")
		if h, err := s3.Keep(ctx, side, read, lock, s.Lock.Days, s.Lock.ExtendBelow, a.now(), nil, nil); err != nil {
			return nil, err
		} else if h.Objects > 0 {
			v.Unlocked, v.Unextended, v.Hidden, v.Second, v.OK = v.Unlocked+h.Unlocked, v.Unextended+h.Unextended, v.Hidden+h.Hidden, v.Second+h.Second, v.OK && h.OK
			if h.Floor.Before(v.Floor) {
				v.Floor = h.Floor
			}
		}
		a.step(j, "사본이 그대로 있는지 엽니다")
		lerr := a.look(ctx, s, read, &v)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err = a.farCheck(s, "lock_floor", v); err == nil && !v.OK { // 여는 데 실패해도 잠금에서 본 것은 남긴다
			err = errors.New("잠금을 늘리지 못한 조각이 있습니다")
		}
		err = errors.Join(err, lerr)
		return v, err
	}})
}

// look 은 다른 장소를 지금 모습으로 열어, 보낸 사본이 목록에 있는지 본다.
// 자료 암호까지 빼앗은 사람은 엔진으로 사본을 지울 수 있다. 그것은 "지웠음"이라는 새 조각을 더하는 일이라, 덮거나 숨긴 것만 세면 모른다.
func (a *App) look(ctx context.Context, s core.Store, read engine.Secrets, v *core.CheckValue) error {
	office, err := a.store("")
	if err != nil {
		return err
	}
	near, err := a.secrets(office)
	if err != nil {
		return err
	}
	ids := func(r engine.Repo, k engine.Secrets) ([]engine.Snapshot, error) {
		x, err := a.eng.Open(ctx, r, k, engine.OpenOpts{ReadOnly: true})
		if err != nil {
			return nil, err
		}
		defer x.Close()
		return x.List(ctx)
	}
	had := slices.ContainsFunc(a.Evidence(), func(e core.Evidence) bool {
		return e.Run != nil && e.Run.Job == "copy" && e.Run.Store == s.ID && e.Run.Result == core.ResOK
	})
	if !had { // 첫 복사가 끝나기 전에는 열리지 않는 것이 맞다
		return nil
	}
	var there []engine.Snapshot
	for try := 1; ; try++ {
		if there, err = ids(repoOf(s), read); err == nil {
			break
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if try < 3 {
			select {
			case <-time.After(time.Duration(try) * 5 * time.Second):
			case <-ctx.Done():
				return ctx.Err()
			}
			continue
		}
		// 저장소가 망가졌다고 할 수 있는 것만 적는다. 잠깐 바쁘거나 이 컴퓨터의 디스크가 찬 것은 남의 탓이 아니다
		if errors.Is(err, engine.ErrCorrupt) || errors.Is(err, engine.ErrNoRepo) || errors.Is(err, engine.ErrWrongPassword) {
			v.Shut = problemCode(err)
			return nil
		}
		return err
	}
	there = a.expected(there, s.ID)
	if err = a.present(s.ID, there); err != nil {
		return err
	}
	here, err := ids(repoOf(office), near)
	if err != nil {
		return ctx.Err() // 사무실 것은 다른 검사가 본다
	}
	mine, far := map[string]bool{}, map[string]bool{}
	for _, q := range here {
		mine[q.ID] = true
	}
	for _, q := range there {
		far[q.ID] = true
	}
	for _, e := range a.Evidence() {
		if r := e.Run; r != nil && r.Job == "copy" && r.Store == s.ID && r.Result == core.ResOK {
			for _, h := range r.Holds { // 사무실에서 정리한 것은 다른 장소에서도 빠진다
				if mine[h.Snapshot] && !far[h.Snapshot] && !slices.Contains(v.Gone, h.Snapshot) && len(v.Gone) < 1000 {
					v.Gone = append(v.Gone, h.Snapshot)
				}
			}
		}
	}
	return nil
}

// FitAgain 은 달마다 하는 적합성 검사다. 정리 열쇠는 저장하지 않으므로 여기서는 간접 확인까지만 한다.
func (a *App) FitAgain(store string) *Job {
	return a.enqueue(&Job{Kind: "fit", Store: store, far: true, do: func(ctx context.Context, j *Job) (any, error) {
		s, err := a.far(store)
		if err != nil {
			return nil, err
		}
		a.touch(s.ID, func(t *farTimes) { t.fit = a.now() })
		var k s3.Keys
		for role, p := range map[string]*engine.Secrets{keyUp: &k.Up, keyRead: &k.Read, keyLock: &k.Lock} {
			if *p, err = a.key(s, role); err != nil {
				return nil, err
			}
		}
		a.step(j, "다른 장소가 말한 대로 하는지 해 봅니다")
		v, err := s3.Check(ctx, repoOf(s), k)
		if err != nil {
			return nil, err
		}
		return v, a.farCheck(s, "store_fit", v)
	}})
}

// planFar 는 다른 장소의 일을 때맞춰 넣는다.
func (a *App) planFar() {
	s, ok := a.Far()
	office, err := a.store("")
	if !ok || err != nil {
		return
	}
	now, at := a.now(), a.touch(s.ID, func(*farTimes) {})
	late := func(t time.Time, d time.Duration) bool {
		return t.IsZero() || now.Sub(t) >= d || t.After(now.Add(clockSlack))
	}
	var newest time.Time
	var sent, fails *core.Run
	var floor, fit *core.Check
	for _, e := range a.Evidence() {
		switch r, c := e.Run, e.Check; {
		case r != nil && r.Store == office.ID && r.Snapshot != "" && (r.Job == "backup" || r.Job == engine.KindLog):
			newest = r.End
		case r != nil && r.Store == s.ID && r.Job == "copy":
			if fails = r; r.Result == core.ResOK {
				sent, fails = r, nil
			}
		case c != nil && c.Store == s.ID && c.What == "lock_floor":
			floor = c
		case c != nil && c.Store == s.ID && c.What == "store_fit":
			fit = c
		}
	}
	a.mu.Lock()
	mute := a.mute()
	a.mu.Unlock()
	due := !newest.IsZero() && (sent == nil || !newest.Before(sent.Start) || sent.Start.After(now.Add(clockSlack)))
	if due && (fails == nil || late(fails.End, retryAfter)) && (late(at.copy, retryAfter) || fails == nil && !mute && late(at.copy, 20*time.Second)) {
		a.send(s.ID, false) // 도는 것이 있으면 끝난 뒤에 다시 본다
	}
	if sent != nil && late(at.lock, time.Hour) && (floor == nil || !floor.Value.OK || late(floor.At, 24*time.Hour)) {
		a.KeepLocks(s.ID)
	}
	if late(at.fit, 6*time.Hour) && (fit == nil || late(fit.At, 30*24*time.Hour)) {
		a.FitAgain(s.ID)
	}
}

// farDrills 는 다른 장소의 사본을 때맞춰 되살려 본다. 받는 데 요금이 들 수 있으므로, 처음 한 번과 정한 날마다만 한다.
func (a *App) farDrills(it core.Item, evs []core.Evidence, now time.Time) {
	s, ok := a.Far()
	if !ok {
		return
	}
	var held int64
	var last *core.Drill
	for _, e := range evs {
		if r := e.Run; r != nil && r.Job == "copy" && r.Store == s.ID && slices.ContainsFunc(r.Holds, func(h core.SnapRef) bool { return h.Item == it.ID && h.Kind != engine.KindLog }) {
			held = r.Seq
		}
		if d := e.Drill; d != nil && d.Item == it.ID && d.From.Store == s.ID && d.Scope == "full" && d.From.OpenedAt.IsZero() {
			last = d
		}
	}
	if held == 0 {
		return
	}
	need, wait := last == nil, time.Duration(0)
	if last != nil {
		switch t := core.Truth(*last); {
		case last.End.After(now.Add(clockSlack)):
			need = true
		case last.Result == core.ResInterrupted || last.Result == core.ResNotRun:
			need, wait = true, redoAfter
		case len(t) > 0 && t[0].State == core.Fail:
			need, wait = held > last.Seq, 20*time.Hour
		default:
			need = now.Sub(last.End) > time.Duration(max(it.Tests.FarDays-3, 1))*24*time.Hour
		}
	}
	if need && (last == nil || wait == 0 || now.Sub(last.End) > wait) {
		a.Drill(it.ID, s.ID, "")
	}
}

// Estimate 는 다른 장소에 드는 시간과 크기의 어림이다. 재 보지 않은 값은 비워 둔다.
type Estimate struct {
	Bytes   int64   `json:"bytes"`              // 처음 보낼 크기
	Hours   float64 `json:"hours"`              // 쉬지 않고 올릴 때
	PerDay  int64   `json:"per_day,omitempty"`  // 지난 30일에 하루 평균 더 보낸 크기
	Year    int64   `json:"year,omitempty"`     // 정리하지 않고 1년 뒤에 쌓일 크기
	Fee     float64 `json:"fee,omitempty"`      // 첫 크기의 한 달 보관료
	FeeYear float64 `json:"fee_year,omitempty"` // 1년 뒤의 한 달 보관료
	Days    int     `json:"days,omitempty"`     // 며칠 치를 보고 낸 평균인가
}

// EstimateFar 는 회선 속도(Mbps)와 1GB의 한 달 요금을 받아 어림한다. 회선은 적힌 속도의 70%가 나온다고 본다.
func (a *App) EstimateFar(mbps, price float64) (e Estimate, err error) {
	office, err := a.store("")
	if err != nil {
		return
	}
	if !(mbps > 0 && mbps <= 1e6) || !(price >= 0 && price <= 1e9) {
		return e, errors.New("회선 속도와 요금을 숫자로 넣으세요")
	}
	err = filepath.WalkDir(office.Path, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		if i, err := d.Info(); err == nil {
			e.Bytes += i.Size()
		}
		return nil
	})
	if err != nil {
		return e, errors.New("가까운 곳의 보관 폴더를 읽지 못했습니다")
	}
	const gb = 1 << 30
	e.Hours = float64(e.Bytes) * 8 / (mbps * 1e6 * 0.7) / 3600
	e.Fee = float64(e.Bytes) / gb * price
	if s, ok := a.Far(); ok {
		var first time.Time
		var sum int64
		for _, v := range a.Evidence() {
			if r := v.Run; r != nil && r.Job == "copy" && r.Store == s.ID && r.Result == core.ResOK && a.now().Sub(r.Start) < 30*24*time.Hour {
				if first.IsZero() { // 첫 복사는 하루에 느는 크기가 아니다
					first = r.End
					continue
				}
				sum += r.Bytes
			}
		}
		if e.Days = int(a.now().Sub(first).Hours() / 24); !first.IsZero() && e.Days >= 3 {
			e.PerDay = sum / int64(e.Days)
			e.Year = e.Bytes + 365*e.PerDay
			e.FeeYear = float64(e.Year) / gb * price
		} else {
			e.Days = 0
		}
	}
	return e, nil
}

// Policies 는 저장소 회사의 화면에 붙여 넣을 권한 문서다.
func (a *App) Policies(bucket, prefix string) (map[string]string, error) {
	s, err := a.farStore(FarSpec{Endpoint: "s3.example.com", Bucket: bucket, Prefix: prefix})
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, r := range s3.Roles {
		out[r] = s3.UserPolicy(r, s.Bucket, s.Prefix)
	}
	out["prefix"] = s.Prefix
	return out, nil
}
