package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/workload"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	win "golang.org/x/sys/windows"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/manifest"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform/windows"
)

// 지킬 폴더마다 누가 더했는지 적어 둔다(상태 폴더의 people). 날마다 도는 백업은 시스템의 힘으로 읽지만, 더한 사람이 볼 수 없는 파일은 담지 않는다.

var peopleLock sync.Mutex

func (a *App) personFile(folder string) string {
	h := sha256.Sum256([]byte(strings.ToLower(filepath.Clean(folder))))
	return a.path("people", hex.EncodeToString(h[:16])+".json")
}

// knows 는 이미 지키고 있는 폴더인지다. 그러면 더한 사람을 바꿔 적지 않는다.
func (a *App) knows(folder string) bool {
	for _, it := range a.Target().Items {
		if strings.EqualFold(it.Scope.Path, folder) {
			return true
		}
	}
	return false
}

// putPerson 은 폴더를 더하기 전에 적는다. 더한 다음에 적으면 그 사이에 도는 백업은 누구의 권한으로 읽을지 모른다.
func (a *App) putPerson(folder string, c *windows.Caller) error {
	if a.knows(folder) {
		return nil
	}
	p, err := c.Person()
	if err != nil {
		return fmt.Errorf("누가 이 폴더를 더하는지 알 수 없습니다: %w", err)
	}
	peopleLock.Lock()
	defer peopleLock.Unlock()
	return a.writePerson(a.personFile(folder), p)
}

// enter 는 지킬 폴더를 받아들이기 바로 앞에서 부른다.
func (a *App) enter(folder string, c *windows.Caller) error {
	if err := a.joinSource(folder); err != nil {
		return err
	}
	if err := a.lentBy(folder, c.SID, c.Admin); err != nil {
		return err
	}
	return a.putPerson(folder, c)
}

func (a *App) writePerson(file string, p windows.Person) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if err := os.WriteFile(file+".new", b, 0o600); err != nil {
		return err
	}
	return os.Rename(file+".new", file)
}

func (a *App) readPerson(file string) (p windows.Person, err error) {
	b, err := os.ReadFile(file)
	if err == nil {
		err = json.Unmarshal(b, &p)
	}
	return
}

// freshen 은 화면을 여는 사람이 드는 묶음을 새로 적는다. 묶음에서 빠졌으면 다음 백업부터 그 묶음의 파일을 담지 않는다.
func (a *App) freshen(c *windows.Caller) {
	now, err := c.Person()
	if err != nil {
		return
	}
	peopleLock.Lock()
	defer peopleLock.Unlock()
	for _, it := range a.Target().Items {
		f := a.personFile(it.Scope.Path)
		if p, err := a.readPerson(f); err == nil && p.SID == now.SID && p.Admin == now.Admin {
			_ = a.writePerson(f, now)
		}
	}
}

// readerFor 는 이 폴더를 더한 사람이 읽을 수 있는지 답하는 것을 준다. nil이면 가리지 않는다: 관리자가 더했거나, 디스크에 권한이 없거나, 공유 폴더라 저쪽 서버가 가린다.
func (a *App) readerFor(folder string) (*windows.Reader, error) {
	if windows.ShareOf(folder) != "" && windows.IsSystem() { // 더한 뒤에 다른 사람이 더 센 계정을 맡겼을 수 있다
		p, err := a.readPerson(a.personFile(folder))
		if err != nil {
			return nil, fmt.Errorf("누가 더한 폴더인지 알 수 없어 백업하지 않았습니다. 이 폴더를 빼고 다시 더해 주세요: %s\n%w", folder, err)
		}
		return nil, a.lentBy(folder, p.SID, p.Admin)
	}
	if ok, err := windows.HasRights(folder); err != nil || !ok {
		return nil, err
	}
	p, err := a.readPerson(a.personFile(folder))
	if errors.Is(err, fs.ErrNotExist) && !windows.IsSystem() {
		return nil, nil // 우리가 그 사람의 권한으로 돌고 있다
	}
	if err != nil {
		return nil, fmt.Errorf("누가 더한 폴더인지 알 수 없어 백업하지 않았습니다. 이 폴더를 빼고 다시 더해 주세요: %s\n%w", folder, err)
	}
	if p.Admin {
		return nil, nil
	}
	return windows.NewReader(p)
}

// hideDenied 는 더한 사람이 읽을 수 없는 것을 "못 읽음"으로 적고, 엔진에게 뺄 것(맨 위의 것만)을 준다. 열어 볼 수 없는 폴더 안의 것은 이름도 적지 않는다.
func hideDenied(t *manifest.Table, n *manifest.Notes, from string, r *windows.Reader) (top []string, err error) {
	if r == nil {
		return nil, nil
	}
	if ok, err := r.Can(from); err != nil || !ok {
		return nil, errors.Join(errors.New("이 폴더를 더한 사람이 이제 이 폴더를 볼 수 없어 백업하지 않았습니다"), err)
	}
	slices.SortStableFunc(t.Entries, func(a, b manifest.Entry) int { return strings.Compare(manifest.Name(a), manifest.Name(b)) })
	shut := map[string]bool{} // 거절된 것과 그 안의 것
	hidden := func(rel string) bool {
		for p := rel; p != "." && p != "/"; p = path.Dir(p) {
			if shut[p] {
				return true
			}
		}
		return false
	}
	left := t.Entries[:0:0]
	for _, e := range t.Entries {
		rel := manifest.Name(e)
		if hidden(rel) {
			continue
		}
		ok, err := r.Can(from + `\` + filepath.FromSlash(rel))
		if errors.Is(err, fs.ErrNotExist) { // 그사이 없어졌다
			ok = true
		}
		if !ok {
			shut[rel] = true
			top = append(top, rel)
			e.Hash, e.Size, e.Why, e.Vol = "", 0, manifest.WhyUnreadable, false
		}
		left = append(left, e)
	}
	t.Entries, t.Head.Entries = left, int64(len(left))
	out := func(s string) bool { return hidden(s) }
	t.Head.Skipped = slices.DeleteFunc(t.Head.Skipped, out)
	if n != nil {
		n.Silent = slices.DeleteFunc(n.Silent, out)
	}
	return top, nil
}

// trueSizes 는 파일을 하나씩 열어 진짜 크기를 본다. Windows의 폴더 목록은 누가 열어 둔 파일의 크기를 옛 값으로 알려 준다.
// 한 순간을 붙잡았으면 크기만 바로 적는다. 붙잡지 못했으면 지금 바뀌고 있는 파일이므로 견줄 수 없다고 적는다.
//
// 붙잡은 순간에 쓰던 파일은 끝부분이 아직 디스크에 내려가지 않아 0으로 담길 수 있다(시험에서 64KB가 그랬다). 사본끼리 견주면 똑같이 0이라 같다고 나온다.
// 그래서 "정말로 쓰인 데"가 크기보다 짧은 파일은 원본(root)에도 물어, 원본은 더 쓰여 있으면 "도중에 바뀜"으로 적는다. 원본도 같으면 자리만 잡아 둔 파일이다.
func trueSizes(t *manifest.Table, from, root string) {
	_ = verifySizes(context.Background(), t, from, root)
}
func verifySizes(ctx context.Context, t *manifest.Table, from, root string) error {
	frozen := from != root
	err := workload.Parallel(ctx, len(t.Entries), func(_, i int) {
		e := &t.Entries[i]
		if e.Type == "f" && e.Why == "" {
			rel := `\` + filepath.FromSlash(manifest.Name(*e))
			var size, done int64
			var err error
			if frozen {
				size, done, err = windows.Written(from + rel)
			} else {
				size, err = windows.LiveSize(ctx, from+rel, e.Chg)
			}
			ok := err == nil && (frozen || size == e.Size)
			if ok && frozen && done < 0 { // 어디까지 쓰였는지 모르면 견줄 수 없다
				ok = false
			} else if ok && frozen && done < size {
				_, now, err := windows.Written(root + rel)
				ok = err == nil && now == done
			}
			if ok {
				e.Size = size
			} else if !e.Vol {
				e.Hash, e.Why = "", manifest.WhyChanging
			}
		}
	})
	if err != nil {
		return err
	}
	t.Head.Bytes = 0
	for _, e := range t.Entries {
		t.Head.Bytes += e.Size
	}
	return nil
}

// rulesStay 는 규칙에 적은 이름이 부탁한 사람도 열어 볼 수 있는 자리의 것인지다. 규칙을 저장할 때 공통의 코드가 한글 이름의 모양을 맞추려고
// 그 폴더를 시스템의 힘으로 읽는다. 남의 폴더(링크 너머, 막아 둔 안쪽 폴더)를 읽으면 거기에 그 이름이 있는지 알려 주게 된다.
func (a *App) rulesStay(body []byte, who *windows.Caller) error {
	var q struct {
		ID    string
		Scope core.Scope
	}
	if json.Unmarshal(body, &q) != nil {
		return errors.New("부탁의 모양이 맞지 않습니다")
	}
	it, err := a.item(q.ID)
	if err != nil {
		return err
	}
	if err := fewRules(q.Scope); err != nil {
		return err
	}
	root, rules := it.Scope.Path, slices.Concat(q.Scope.Exclude, q.Scope.Volatile, q.Scope.Must)
	if len(rules) == 0 {
		return nil
	}
	for _, r := range slices.Concat(q.Scope.Exclude, q.Scope.Must) { // 받아 놓으면 "뺄 것"은 말없이 빠지지 않고, "꼭 있어야 하는 것"은 늘 거짓 빨강이 된다
		if strings.ContainsAny(r, "*?") {
			return fmt.Errorf("*나 ?로 적은 무늬는 \"늘 바뀌는 파일\"에만 쓸 수 있습니다. 뺄 것과 꼭 있어야 하는 것은 폴더나 파일의 이름을 그대로 적어 주세요: %s", r)
		}
	}
	if windows.ShareOf(root) != "" { // 부탁한 사람의 로그인이 아니라 맡긴 계정으로 본다. 맡긴 사람이 아니면 볼 수 없다
		if err := a.lentBy(root, who.SID, who.Admin); err != nil {
			return err
		}
		if err := a.joinSource(root); err != nil {
			return err
		}
		return stay(root, rules)
	}
	return who.Do(func() error { return stay(root, rules) })
}

func stay(root string, rules []string) error {
	seen, open := map[string][]os.DirEntry{}, map[string]error{}
	look := func(rel string) error { // 우리 폴더 안의 진짜 폴더이고 열어 볼 수 있으면 nil
		if err, ok := open[rel]; ok {
			return err
		}
		at := filepath.Join(root, rel)
		_, err := os.ReadDir(at)
		if err == nil {
			if !windows.Inside(windows.Final(at), root) {
				err = errOutside
			}
		}
		open[rel] = err
		return err
	}
	for _, rule := range rules {
		if rule = path.Clean(filepath.ToSlash(rule)); !filepath.IsLocal(rule) {
			continue // 저장하는 쪽이 거절한다
		}
		at := ""
		for _, p := range strings.Split(rule, "/") {
			if strings.TrimRight(p, ". ") != p || strings.Contains(p, ":") { // Windows는 끝의 점과 빈칸을 떼고 다른 것을 연다
				return fmt.Errorf("끝이 점이나 빈칸이거나 쌍점이 든 이름은 정할 수 없습니다: %q", rule)
			}
			err := look(at)
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, win.ERROR_DIRECTORY) {
				break // 없는 폴더다. 저장하는 쪽도 여기서 멈춘다
			}
			if errors.Is(err, errOutside) {
				if at == "" {
					return fmt.Errorf("지킬 폴더가 이제 다른 곳을 가리켜서 규칙을 정할 수 없습니다: %s", root)
				}
				return fmt.Errorf("%s 은(는) 다른 곳을 가리키는 링크라서 그 안의 것은 정할 수 없습니다: %s", at, rule)
			}
			if err != nil {
				return fmt.Errorf("열어 볼 수 없는 폴더 안의 것은 정할 수 없습니다: %s\n%w", rule, err)
			}
			if strings.ContainsAny(p, "*?") {
				break // "늘 바뀌는 파일"의 무늬다(**/*.log). 이런 이름은 디스크에 없으므로 저장하는 쪽도 여기서 멈춘다
			}
			at = filepath.Join(at, onDisk(filepath.Join(root, at), p, seen))
		}
	}
	return nil
}

var errOutside = errors.New("지킬 폴더 밖입니다")

// missing 은 공통의 Missing과 뜻이 같다. 꼭 있어야 하는 것 가운데 없거나 빈 것이다. Windows에서는 두 가지 때문에 따로 둔다.
//  1. 붙잡은 디스크(\\?\GLOBALROOT\Device\…)의 경로는 filepath.EvalSymlinks가 첫 칸에서 틀린다. 그러면 멀쩡히 있는 것도 모두 "없다"가 된다.
//     그래서 root 위는 보지 않고 그 아래의 칸만 하나씩 따라간다.
//  2. 정션을 지나야 나오는 것은 없다고 한다. 정션은 담지 않으므로 사본에도 없다. 시스템의 힘으로 보고 "있다"고 하면 남의 폴더에 무엇이 있는지 알려 주게 된다.
//
// may가 있으면 그 사람(폴더를 더한 사람)이 볼 수 없는 것도 없는 것이다. 사본에 담지 않기 때문이다.
func missing(root string, must []string, may *windows.Reader) (out []string) {
	can := func(p string) bool {
		if may == nil {
			return true
		}
		ok, err := may.Can(p)
		return ok && err == nil
	}
	for _, m := range must {
		if !hasContent(root, filepath.FromSlash(m), can) {
			out = append(out, m)
		}
	}
	return
}

func hasContent(root, rel string, can func(string) bool) bool {
	if !filepath.IsLocal(rel) {
		return false
	}
	at, left := "", strings.Split(filepath.Clean(rel), `\`)
	for links := 0; len(left) > 0; {
		next := filepath.Join(at, left[0])
		st, err := os.Lstat(filepath.Join(root, next))
		if err != nil || !can(filepath.Join(root, next)) {
			return false
		}
		left = left[1:]
		if st.Mode()&fs.ModeSymlink != 0 {
			to, err := os.Readlink(filepath.Join(root, next))
			if err != nil || to == "" || os.IsPathSeparator(to[0]) || filepath.VolumeName(to) != "" {
				return false
			}
			if to = filepath.Join(at, to); !filepath.IsLocal(to) || links == 40 {
				return false // 폴더 밖을 가리킨다. 사본에는 링크만 들어간다
			}
			links++
			at, left = "", append(strings.Split(to, `\`), left...)
			continue
		}
		if !st.IsDir() { // 파일이거나 정션이다. 정션은 크기가 0이다
			return len(left) == 0 && st.Size() > 0
		}
		at = next
	}
	found := errors.New("있다")
	return filepath.WalkDir(filepath.Join(root, at), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if !can(p) {
				return fs.SkipDir
			}
			return nil
		}
		if i, err := d.Info(); err == nil && d.Type().IsRegular() && i.Size() > 0 && can(p) {
			return found
		}
		return nil
	}) == found
}

// nests 는 되살리는 동안 우리만 쓰는 폴더다: 경로 → 쥐고 있는 것.
var nests sync.Map

// nest 는 고른 윗폴더 안에 우리만 쓰는 폴더를 만든다. 되살리기와 견주기를 여기서 끝낸 다음에 사람에게 넘긴다.
// 처음부터 그 사람이 쓸 수 있으면, 되살리는 동안 폴더를 다른 곳을 가리키는 링크로 바꿔 서비스가 엉뚱한 곳에 쓰게 할 수 있다.
func (a *App) nest(g *windows.Grip) (*windows.Grip, error) {
	base := "노아가 되살림 " + a.now().In(core.KST).Format("2006-01-02 15시 04분")
	for n := 1; n < 1000; n++ {
		name := base
		if n > 1 {
			name = fmt.Sprintf("%s %d", base, n)
		}
		in, err := g.NewPrivate(name)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err == nil {
			nests.Store(in.Path, in)
		}
		return in, err
	}
	return nil, errors.New("되살릴 폴더를 만들지 못했습니다")
}

func leaveNest(p string) {
	if v, ok := nests.LoadAndDelete(p); ok {
		_ = v.(*windows.Grip).Close()
		_ = os.Remove(p) // 비어 있을 때만 지워진다: 되살리기를 시작하지 못했다
	}
}

// guardStore 는 보관하는 폴더를 보통 권한이 고치지 못하게 한다. 이미 되어 있으면 맨 위만 보고 끝난다. 일은 하나씩 하므로 엔진이 쓰는 중과 겹치지 않는다.
func (a *App) guardStore(p string) error {
	if windows.ShareOf(p) != "" {
		return nil
	}
	if ok, err := windows.HasRights(p); err != nil || !ok {
		return err
	}
	ok, err := windows.Guarded(p)
	if err != nil || ok {
		return err
	}
	if err := windows.GuardStore(p); err != nil {
		return fmt.Errorf("보관하는 폴더의 권한을 정하지 못했습니다: %w", err)
	}
	return nil
}
