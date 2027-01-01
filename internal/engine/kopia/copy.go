package kopia

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/workload"
	"io"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/s3"
)

// 저장소의 조각 이름은 첫 글자로 종류를 안다. p는 자료, q는 목록과 사본의 정보, x는 어느 조각에 무엇이 있는지의 색인이다.
// 색인을 마지막에 올리므로, 도중에 끊겨도 다른 장소에는 "있다고 적혔는데 없는" 자료가 생기지 않는다.
var heads = []string{"kopia.repository", "kopia.blobcfg"}

const suffix = ".f"

// topName 은 저장소 맨 위에 바로 놓인 조각이다. 끝이 바뀐 것(.f.locked)도 여기에 걸려, 모르는 파일로 말한다. 사람이 둔 파일은 보지 않는다.
var topName = regexp.MustCompile(`^[xpq][0-9a-z_-]*\.f(\..*)?$`)

type blob struct {
	name, path string
	size       int64
	mod        time.Time
}

func (b blob) index() bool { return b.name[0] == 'x' }

// epoch 은 엔진이 시대를 넘겼다는 표시(xe)와 지운 것을 정리했다는 표시(xw)다. 이름이 짧아 폴더로 나누지 않고 맨 위에 둔다.
// 읽는 쪽은 이것으로 어느 색인을 볼지 정한다. 안 보내면 다른 장소에서는 그 뒤의 사본이 보이지 않는다.
func (b blob) epoch() bool { return strings.HasPrefix(b.name, "xe") || strings.HasPrefix(b.name, "xw") }

// session 은 조각을 쓴 엔진 한 번의 번호다. 이름 끝에 적혀 있다. 없으면(색인을 합친 것) 비어 있다.
func (b blob) session() string {
	_, s, ok := strings.Cut(b.name, "-s")
	if !ok {
		return ""
	}
	s, _, _ = strings.Cut(s, "-")
	return s
}

// scan 은 사무실 저장소의 자료 조각을 모두 본다. 색인을 먼저 본다: 뒤에 본 자료 조각에는 그 색인이 말하는 것이 모두 들어 있다.
func scan(ctx context.Context, root *os.Root) (out []blob, err error) {
	for _, top := range []string{"", "x", "p", "q"} {
		err := fs.WalkDir(root.FS(), cmp.Or(top, "."), func(p string, d fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) { // 비어 있거나, 보는 사이에 정리됐다
					return nil
				}
				return err
			}
			name, ok := strings.CutSuffix(strings.ReplaceAll(p, "/", ""), suffix)
			if top == "" && p != "." && (d.IsDir() || !topName.MatchString(p)) { // 맨 위에서는 바로 놓인 조각만 본다
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				if d.Name() == "@eaDir" { // NAS가 폴더마다 만든다
					return fs.SkipDir
				}
				return nil
			}
			if !ok {
				if strings.Contains(d.Name(), suffix+".tmp.") { // 엔진이 쓰는 중이다
					return nil
				}
				return engine.Detail(engine.ErrSource, "모르는 파일: "+p) // 랜섬웨어는 이름을 바꾼다. 조각이 사라진 것을 모르고 "다 보냈다"고 하지 않는다
			}
			i, err := d.Info()
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			if !i.Mode().IsRegular() {
				return fmt.Errorf("%w: 저장소 안에 보통 파일이 아닌 것이 있습니다(%s)", engine.ErrSource, name)
			}
			out = append(out, blob{name, p, i.Size(), i.ModTime()})
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return
}

type stat struct {
	Size int64 `json:"s"`
	Mod  int64 `json:"m"`
}

// same 은 지난번에 본 조각이 그대로인지 본다. 랜섬웨어가 사무실 저장소를 망가뜨린 뒤 복사가 돌면 다른 장소까지 망가진다.
// first는 다른 장소에 아직 한 벌이 다 올라가지 않았다는 뜻이다. 그때만 목록이 없어도 된다. 목록을 지우면 막는 것이 풀려서는 안 된다.
func same(file string, now []blob, first bool) (old map[string]stat, err error) {
	old = map[string]stat{}
	if file == "" {
		return
	}
	b, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) && first {
		return old, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &old)
	}
	if err != nil {
		return nil, fmt.Errorf("지난 복사 때 본 조각의 목록을 읽지 못했습니다. 저장소가 멀쩡하면 다른 장소를 다시 정하세요: %w", err)
	}
	var bad []string
	for _, b := range now {
		if o, ok := old[b.name]; ok && (o.Size != b.size || o.Mod != 0 && o.Mod != b.mod.UnixNano() && !b.epoch()) {
			bad = append(bad, b.name)
		}
	}
	if len(bad) > 0 {
		return nil, engine.Detail(engine.ErrSource, fmt.Sprintf("%d개: %s", len(bad), strings.Join(bad[:min(len(bad), 10)], ", ")))
	}
	return
}

// remember 는 본 것을 더해 적는다. 사무실에서 정리한 것도 남긴다. 다른 장소에는 그대로 있기 때문이다(engine.Sent).
func remember(file string, m map[string]stat, now []blob) error {
	if file == "" {
		return nil
	}
	for _, b := range now {
		m[b.name] = stat{b.size, b.mod.UnixNano()}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(file+".new", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil { // 정전 뒤에 빈 목록이 남으면 다시 보내지 못한다
		return err
	}
	return os.Rename(file+".new", file)
}

const senders = 4

// late 는 시대 표시를 색인 가운데서도 뒤로 보낸다. 표시가 먼저 가면, 도중에 끊겼을 때 앞의 색인이 있어야 할 자리를 엔진이 비었다고 본다.
func late(b blob) int {
	if b.epoch() {
		return 1
	}
	return 0
}

// CopyTo 는 폴더 저장소의 조각을 다른 장소에 올린다. 있는 것은 덮지 않고, 아무것도 지우지 않는다. 끊기면 다음에 빠진 것부터 이어진다.
func (x *session) CopyTo(ctx context.Context, dst engine.Repo, sec engine.Secrets, lim engine.Limits, p engine.Progress) (st engine.CopyStats, err error) {
	if x.repo.S3() || !dst.S3() || dst.Prefix == "" || !strings.HasSuffix(dst.Prefix, "/") {
		return st, errors.New("폴더 저장소에서 S3의 자리로만 복사합니다")
	}
	root, err := os.OpenRoot(x.repo.Path)
	if err != nil {
		return st, fmt.Errorf("%w: %v", engine.ErrSourceMissing, err)
	}
	defer root.Close()
	c := s3.New(dst, sec)
	defer c.Close()
	c.Limit = lim.UploadBytesPerSec
	parallel := senders
	if workload.Get(ctx).Gentle {
		parallel = 1
		if c.Limit <= 0 || c.Limit > 4<<20 {
			c.Limit = 4 << 20
		}
	}

	// 다른 장소에 있는 것. 우리만 올리므로 한 번 보고 외워 둔다
	listed := workload.Time(ctx, "remote_list_ns")
	there := map[string]int64{}
	if err = c.List(ctx, "", func(o s3.Object) error { there[o.Name] = o.Size; return nil }); err != nil {
		return
	}
	listed()
	st.Already = int64(len(there))
	st.Heads = map[string][]byte{}
	for _, h := range heads { // 다른 저장소의 조각과 섞이지 않게 머리부터 견준다
		b, err := read(root, h+suffix)
		if err != nil {
			return st, fmt.Errorf("%w: %s: %v", engine.ErrSourceMissing, h, err)
		}
		st.Heads[h] = b
		if _, ok := there[h]; !ok {
			continue
		}
		far, err := c.Get(ctx, h, "", 1<<20)
		if err != nil {
			return st, err
		}
		if !bytes.Equal(b, far) {
			return st, engine.Detail(engine.ErrConflict, h)
		}
	}

	all, err := scan(ctx, root)
	if err != nil {
		return
	}
	_, full := there[heads[0]]
	check := func() error { // 본 것은 올리기 전에 적어 둔다. 첫 복사가 며칠 걸려도 그사이에 바뀐 것을 안다
		old, err := same(lim.Seen, all, !full)
		if err != nil {
			return err
		}
		if len(old) == 0 { // 처음이거나, 사람이 다른 장소를 다시 정했다. 이미 있는 것은 우리 것으로 친다
			for n, size := range there {
				old[n] = stat{Size: size}
			}
		}
		full = true
		return remember(lim.Seen, old, all)
	}
	if err = check(); err != nil {
		return
	}
	urgent := func() [][2]time.Time {
		if lim.Urgent == nil {
			return nil
		}
		return lim.Urgent()
	}
	var mu sync.Mutex
	var total int64
	for _, b := range all {
		if _, ok := there[b.name]; !ok {
			total += b.size
		}
	}
	// send 는 묶음 하나를 나란히 올린다. 그 묶음이 다 올라가야 다음으로 간다
	send := func(l []blob, brk func() bool) (cut bool, err error) {
		ctx, stop := context.WithCancelCause(ctx)
		defer stop(nil)
		work := make(chan blob)
		var wg sync.WaitGroup
		for range parallel {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for b := range work {
					if err := put(ctx, c, root, b); err != nil {
						stop(fmt.Errorf("%s: %w", b.name, err))
						return
					}
					mu.Lock()
					there[b.name] = b.size
					st.Blobs++
					if st.Bytes += b.size; p != nil {
						p(st.Bytes, max(total, st.Bytes))
					}
					mu.Unlock()
				}
			}()
		}
	feed:
		for _, b := range l {
			mu.Lock()
			size, ok := there[b.name]
			mu.Unlock()
			if ok && size != b.size {
				stop(engine.Detail(engine.ErrConflict, b.name))
				break
			}
			if ok {
				continue
			}
			if cut = brk != nil && brk(); cut {
				break
			}
			select {
			case work <- b:
			case <-ctx.Done():
				break feed
			}
		}
		close(work)
		wg.Wait()
		return cut, context.Cause(ctx)
	}
	split := func(l []blob) (data, index []blob) {
		for _, b := range l {
			if b.index() {
				index = append(index, b)
			} else {
				data = append(data, b)
			}
		}
		slices.SortStableFunc(index, func(a, b blob) int { return cmp.Compare(late(a), late(b)) })
		return
	}

	for gone := 0; ; { // 변경 기록을 먼저, 그다음 나머지. 도중에 새 변경 기록이 생기면 다시 앞에서부터
		n := urgent()
		first, rest := pickFirst(all, n)
		data, index := split(first)
		if _, err = send(data, nil); err == nil {
			_, err = send(index, nil)
		}
		cut := false
		if err == nil {
			data, index = split(rest)
			more := func() bool { l := urgent(); return len(l) > 0 && (len(n) == 0 || l[len(l)-1][0].After(n[len(n)-1][0])) } // 개수로 견주면 목록이 꽉 찬 뒤로는 새것을 모른다
			if cut, err = send(data, more); err == nil && !cut {
				cut, err = send(index, nil)
			}
		}
		if errors.Is(err, fs.ErrNotExist) && gone < 3 && ctx.Err() == nil { // 올리는 사이에 정리되어 사라졌다. 지금 있는 것으로 다시 본다
			gone++
			err, cut = nil, true
		}
		if err != nil {
			return
		}
		if !cut {
			break
		}
		if all, err = scan(ctx, root); err != nil {
			return
		}
		if err = check(); err != nil {
			return
		}
	}
	for _, h := range heads { // 머리는 맨 나중이다. 이것이 없으면 열리지 않으므로, 열린다면 처음 한 벌은 다 올라간 것이다
		if _, ok := there[h]; !ok {
			if err = c.Put(ctx, h, bytes.NewReader(st.Heads[h])); err != nil {
				return
			}
			st.Blobs++
		}
	}
	return st, nil
}

// pickFirst 는 정해 준 때 안에서 시작하고 끝난 엔진의 일을 골라낸다. 그때 함께 돌던 큰 백업은 앞뒤로 삐져나오므로 들어가지 않는다.
func pickFirst(all []blob, times [][2]time.Time) (first, rest []blob) {
	in := map[string]int{} // 세션마다: 몇 번째 때에 들어 있나. -1이면 아니다
	at := func(t time.Time) int {
		return slices.IndexFunc(times, func(w [2]time.Time) bool { return !t.Before(w[0].Add(-time.Second)) && !t.After(w[1].Add(time.Second)) })
	}
	for _, b := range all {
		s := b.session()
		if s == "" {
			continue
		}
		k := at(b.mod)
		if old, ok := in[s]; ok && old != k {
			k = -1
		}
		in[s] = k
	}
	for _, b := range all {
		if k, ok := in[b.session()]; ok && k >= 0 {
			first = append(first, b)
		} else {
			rest = append(rest, b)
		}
	}
	slices.SortStableFunc(first, func(a, b blob) int { return a.mod.Compare(b.mod) })
	slices.SortStableFunc(rest, func(a, b blob) int { return a.mod.Compare(b.mod) })
	return
}

func read(root *os.Root, name string) ([]byte, error) {
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, 1<<20))
}

// put 은 조각 하나를 올린다. 잠깐 끊긴 것은 세 번까지 다시 한다.
func put(ctx context.Context, c *s3.Client, root *os.Root, b blob) error {
	f, err := root.Open(b.path)
	if err != nil {
		return err
	}
	defer f.Close()
	if i, err := f.Stat(); err != nil || !i.Mode().IsRegular() || i.Size() != b.size {
		return errors.Join(engine.ErrSource, err)
	}
	for try := 1; ; try++ {
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return err
		}
		err := c.Put(ctx, b.name, workload.Repository(ctx, f))
		switch {
		case err == nil:
			return nil
		case errors.Is(err, s3.ErrExists): // 끊긴 줄 알았던 지난 시도가 사실은 올라갔거나, 남이 먼저 놓았다. 크기를 다시 본다
			ok := false
			if e := c.List(ctx, b.name, func(o s3.Object) error { ok = ok || o.Name == b.name && o.Size == b.size; return nil }); e != nil {
				return e
			}
			if !ok {
				return engine.ErrConflict
			}
			return nil
		case !errors.Is(err, engine.ErrUnreachable) || try >= 3:
			return err
		}
		select {
		case <-time.After(time.Duration(try) * 2 * time.Second):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
