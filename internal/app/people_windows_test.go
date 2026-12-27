package app

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	win "golang.org/x/sys/windows"

	"golang.org/x/text/unicode/norm"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/manifest"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform/windows"
	sheet "github.com/hacknyang-back/Disaster-Recovery-Center-DRC/packaging/windows/answer"
)

func allow(t *testing.T, p, sddl string) {
	t.Helper()
	sd, err := win.SecurityDescriptorFromString(sddl)
	must(t, err)
	acl, _, err := sd.DACL()
	must(t, err)
	must(t, win.SetNamedSecurityInfo(p, win.SE_FILE_OBJECT, win.DACL_SECURITY_INFORMATION|win.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil))
}

// 폴더를 더한 사람이 볼 수 없는 것은 사본에도, 기록표에도, 화면에도 나오지 않는다. 노아는 읽을 수 있어도 그렇다.
func TestWhatTheAdderCannotSee(t *testing.T) {
	o := newOffice(t)
	u, err := win.GetCurrentProcessToken().GetTokenUser()
	must(t, err)
	mine := "(A;OICI;FA;;;" + u.User.Sid.String() + ")(A;OICI;FA;;;SY)"
	d := t.TempDir()
	src := filepath.Join(d, "회사")
	put(t, src, map[string]string{"공지.txt": "모두", "인사/급여.txt": "비밀1", "인사/깊이/평가.txt": "비밀2", "장부/올해.txt": "모두2", "장부/대표만.txt": "비밀3"})
	allow(t, src, "D:P"+mine+"(A;OICI;FRFX;;;WD)") // 모두 볼 수 있는 폴더 안에
	allow(t, filepath.Join(src, "인사"), "D:P"+mine)
	allow(t, filepath.Join(src, "장부", "대표만.txt"), "D:P"+mine)

	other := windows.Person{SID: "S-1-5-21-1-2-3-1234", Groups: []windows.Group{{SID: "S-1-1-0", Attrs: win.SE_GROUP_ENABLED}, {SID: "S-1-5-32-545", Attrs: win.SE_GROUP_ENABLED}}}
	must(t, o.a.writePerson(o.a.personFile(src), other)) // 이 폴더를 더한 사람은 우리가 아니라 이 사람이다
	id, err := o.a.AddFolder(src, "")
	must(t, err)
	_, err = o.a.AddOffice(ctx, filepath.Join(d, "디스크", "노아"))
	if err != nil {
		must(t, os.Mkdir(filepath.Join(d, "디스크"), 0o700))
		_, err = o.a.AddOffice(ctx, filepath.Join(d, "디스크", "노아"))
	}
	must(t, err)
	for round := range 2 { // 두 번째는 지난 기록표를 이어 쓴다
		r := as[core.Run](t, o.job("/api/backup", map[string]string{"item": id}).Result)
		if r.Snapshot == "" || r.Result != core.ResPartial {
			t.Fatalf("%d: %+v", round, r)
		}
		same(t, "못 읽었다고 말한 것", sampleOf(r, core.ProbUnreadable), []string{"인사", "장부/대표만.txt"})
		tab, err := manifest.Read(o.a.manifest(r.Snapshot))
		must(t, err)
		var all []string
		for _, e := range tab.Entries {
			all = append(all, e.Path)
		}
		slices.Sort(all)
		same(t, "기록표의 이름", all, []string{"공지.txt", "인사", "장부", "장부/대표만.txt", "장부/올해.txt"})
		x := as[Restored](t, o.job("/api/restore", map[string]string{"item": id, "snapshot": r.Snapshot, "parent": d}).Result)
		var got []string
		must(t, filepath.WalkDir(x.Path, func(p string, e fs.DirEntry, err error) error {
			if err == nil && !e.IsDir() {
				b, _ := os.ReadFile(p)
				got = append(got, filepath.Base(p)+"="+string(b))
			}
			return err
		}))
		slices.Sort(got)
		same(t, "되살아난 것", got, []string{"공지.txt=모두", "올해.txt=모두2"})
	}
	var s any
	must(t, o.web("GET", "/api/state", nil, &s))
	b := strings.Join(texts(s), "\n")
	for _, w := range []string{"급여", "평가", "깊이"} {
		if strings.Contains(b, w) {
			t.Errorf("볼 수 없는 폴더 안의 이름이 화면에 나왔다: %s", w)
		}
	}
	o.job("/api/drill", map[string]string{"item": id})
	if c := o.a.Verdict(); len(c.Cells) == 0 || c.Cells[0].State == core.Proven {
		t.Errorf("못 담은 것이 있는데 초록이다: %+v", c.Cells)
	}

	may, err := o.a.readerFor(src) // "꼭 있어야 하는 것"으로 물어도, 볼 수 없는 것은 있든 없든 같은 답이다
	must(t, err)
	same(t, "볼 수 없는 것을 물은 답", missing(src, []string{"공지.txt", "인사", "인사/급여.txt", "인사/없다.txt", "장부/올해.txt", "장부", "장부/대표만.txt"}, may), []string{"인사", "인사/급여.txt", "인사/없다.txt", "장부/대표만.txt"})
	may.Close()

	allow(t, src, "D:P"+mine) // 이제 맨 위도 볼 수 없다
	if j := o.job("/api/backup", map[string]string{"item": id}); j.Error == "" || as[core.Run](t, j.Result).Snapshot != "" {
		t.Errorf("볼 수 없게 된 폴더를 백업했다: %+v", j)
	}
}

func texts(v any) (out []string) {
	switch x := v.(type) {
	case string:
		return []string{x}
	case []any:
		for _, y := range x {
			out = append(out, texts(y)...)
		}
	case map[string]any:
		for k, y := range x {
			out = append(append(out, k), texts(y)...)
		}
	}
	return
}

// 누가 열어 두고 이어 쓰는 파일. 폴더 목록이 알려 주는 옛 크기를 적으면 멀쩡한 사본이 "크기가 다름"이 된다.
func TestSizeOfAnOpenFile(t *testing.T) {
	d := t.TempDir()
	f, err := os.Create(filepath.Join(d, "일지.bin"))
	must(t, err)
	defer f.Close()
	_, err = f.Write(make([]byte, 5000))
	must(t, err)
	l, err := os.ReadDir(d)
	must(t, err)
	i, err := l[0].Info()
	must(t, err)
	if i.Size() == 5000 {
		t.Fatal("이 시험이 보려는 일이 일어나지 않았다: 목록이 진짜 크기를 말한다")
	}
	mk := func() *manifest.Table {
		return &manifest.Table{Entries: []manifest.Entry{{Path: "일지.bin", Type: "f", Size: i.Size(), Hash: "x"}}}
	}
	twin := t.TempDir() // 붙잡은 순간을 흉내 낸 다른 폴더
	must(t, os.WriteFile(filepath.Join(twin, "일지.bin"), make([]byte, 5000), 0o600))
	a := mk()
	trueSizes(a, twin, d)
	if e := a.Entries[0]; e.Size != 5000 || e.Hash != "x" || a.Head.Bytes != 5000 {
		t.Errorf("붙잡은 순간의 크기가 아니다: %+v", e)
	}
	b := mk()
	trueSizes(b, d, d)
	if e := b.Entries[0]; e.Why != manifest.WhyChanging || e.Hash != "" {
		t.Errorf("바뀌고 있는 파일을 견줄 수 있다고 했다: %+v", e)
	}
}

// 붙잡은 순간에 끝부분이 디스크에 내려가지 않은 파일. 사본에는 0이 담기고, 사본끼리 견주면 같다고 나온다.
func TestTailThatWasNotWritten(t *testing.T) {
	make1 := func(d string, written, size int64) {
		f, err := os.Create(filepath.Join(d, "장부"))
		must(t, err)
		_, err = f.Write(make([]byte, written))
		must(t, err)
		must(t, f.Truncate(size))
		must(t, f.Close())
	}
	for _, c := range []struct {
		name         string
		frozen, live int64
		why          string
	}{{"원본은 더 쓰여 있다", 70_000, 200_000, manifest.WhyChanging}, {"원본도 자리만 잡아 두었다", 70_000, 70_000, ""}, {"다 쓰였다", 200_000, 200_000, ""}} {
		snap, root := t.TempDir(), t.TempDir()
		make1(snap, c.frozen, 200_000)
		make1(root, c.live, 200_000)
		if size, done, err := windows.Written(filepath.Join(snap, "장부")); err != nil || size != 200_000 || done < c.frozen || c.frozen < size && done == size {
			t.Fatalf("%s: 쓰인 데를 알지 못한다: %d %d %v", c.name, size, done, err)
		}
		tab := &manifest.Table{Entries: []manifest.Entry{{Path: "장부", Type: "f", Size: 200_000, Hash: "x"}}}
		trueSizes(tab, snap, root)
		if got := tab.Entries[0].Why; got != c.why {
			t.Errorf("%s: %q라고 했다", c.name, got)
		}
	}
}

// 한 번 담은 파일을 그 뒤에 읽을 수 없게 되면, 엔진은 크기와 시각이 같다고 열어 보지도 않고 옛 내용을 이어 담는다.
// "못 읽음"이라고 했으면 사본에도 없어야 한다. 되살린 사람은 그것이 옛 내용인지 알 수 없다.
func TestUnreadableIsNotCarriedOver(t *testing.T) {
	w := winWorld(t)
	first := w.backup()
	p := filepath.Join(w.src, "계약서.txt")
	must(t, sheet.Deny(p))
	t.Cleanup(func() { _ = openAgain(p) })
	r := w.backup()
	if r.Result != core.ResPartial || len(r.Problems) != 1 || r.Problems[0].Code != core.ProbUnreadable || r.Problems[0].Count != 1 {
		t.Fatalf("못 읽은 파일 하나를 말해야 한다: %s %+v", r.Result, r.Problems)
	}
	for _, c := range []struct {
		snap string
		has  bool
	}{{first.Snapshot, true}, {r.Snapshot, false}} {
		j := w.wait(w.a.Restore(w.item, "", c.snap, "", t.TempDir()))
		x, _ := j.Result.(Restored)
		if j.Error != "" || x.Path == "" {
			t.Fatalf("되살리기: %s %s", j.Error, j.Detail)
		}
		if _, err := os.Stat(filepath.Join(x.Path, "계약서.txt")); (err == nil) != c.has {
			t.Errorf("사본에 있나 %v, 있어야 하나 %v", err == nil, c.has)
		}
		if _, err := os.Stat(filepath.Join(x.Path, "주문.txt")); err != nil {
			t.Error("다른 파일까지 빠졌다")
		}
	}
	must(t, openAgain(p))
	if r = w.backup(); r.Result != core.ResOK {
		t.Errorf("다시 읽을 수 있으면 모두 담아야 한다: %+v", r.Problems)
	}
}

// 못 읽은 것이 많아도 나머지는 담긴다. 엔진에 뺄 것을 한 명령줄로 넘기면 Windows의 한도(32,767자)를 넘어 백업이 통째로 실패한다.
func TestManyUnreadable(t *testing.T) {
	w := winWorld(t)
	long := strings.Repeat("긴이름", 20)
	want := map[string]bool{}
	for i := range 700 {
		p := filepath.Join(w.src, "여럿", fmt.Sprintf("%s %d.txt", long, i))
		put(t, filepath.Dir(p), map[string]string{filepath.Base(p): fmt.Sprint("내용 ", i)})
		if want[filepath.Base(p)] = i%7 == 0; !want[filepath.Base(p)] {
			must(t, sheet.Deny(p))
		}
	}
	r := w.backup()
	if r.Result != core.ResPartial || len(r.Problems) != 1 || r.Problems[0].Count != 600 {
		t.Fatalf("못 읽은 600개를 말해야 한다: %s %+v", r.Result, r.Problems)
	}
	j := w.wait(w.a.Restore(w.item, "", r.Snapshot, "여럿", t.TempDir()))
	x, _ := j.Result.(Restored)
	if j.Error != "" {
		t.Fatalf("되살리기: %s %s", j.Error, j.Detail)
	}
	got := 0
	must(t, filepath.WalkDir(x.Path, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if got++; !want[d.Name()] {
				t.Errorf("못 읽었다고 한 것이 들어 있다: %s", d.Name())
			}
		}
		return err
	}))
	if got != 100 {
		t.Errorf("읽을 수 있던 100개가 있어야 한다: %d", got)
	}
}

// 규칙을 저장할 때도 정션 너머를 보지 않는다. 자모를 풀어 적은 이름을 디스크의 모양으로 맞춰 주면, 남의 폴더에 그 이름이 있다는 뜻이 된다.
func TestRulesDoNotLookThroughJunctions(t *testing.T) {
	o := newOffice(t)
	d := windows.Final(t.TempDir())
	src, other := filepath.Join(d, "문서"), filepath.Join(d, "남의 것")
	put(t, src, map[string]string{"안/한글.txt": "1"})
	put(t, other, map[string]string{"비밀.txt": "1"})
	junction(t, filepath.Join(src, "문"), other)
	var ok map[string]any
	must(t, o.web("POST", "/api/folder", map[string]string{"path": src}, &ok))
	put(t, src, map[string]string{"막힘/있다.txt": "1"})
	must(t, sheet.Deny(filepath.Join(src, "막힘")))
	t.Cleanup(func() { _ = openAgain(filepath.Join(src+" 옮김", "막힘")) })
	it := o.a.Target().Items[0]
	save := func(rule string) error {
		return o.web("POST", "/api/item", map[string]any{"id": it.ID, "name": it.Name, "scope": map[string]any{"must": []string{rule}}, "goal": it.Goal, "schedule": it.Schedule}, &ok)
	}
	for _, r := range []string{"문/" + norm.NFD.String("비밀.txt"), "문/비밀.txt", "문/없다.txt", norm.NFD.String("문") + "/비밀.txt", "문./" + norm.NFD.String("비밀.txt"), "문 /비밀.txt", "문::$INDEX_ALLOCATION/비밀.txt", "막힘/" + norm.NFD.String("있다.txt"), "막힘/없다.txt", "안/*.txt", "한글?.txt"} {
		if err := save(r); err == nil || !strings.Contains(err.Error(), "정할 수 없습니다") && !strings.Contains(err.Error(), "에만 쓸 수 있습니다") && !strings.Contains(err.Error(), "폴더 밖을 가리키거나") {
			t.Errorf("%q: 있든 없든 똑같이 거절해야 한다: %v", r, err)
		}
	}
	must(t, save("안/"+norm.NFD.String("한글.txt")))
	if got := o.a.Target().Items[0].Scope.Must; !slices.Equal(got, []string{"안/한글.txt"}) {
		t.Errorf("폴더 안의 이름은 디스크의 모양으로 맞춰야 한다: %q", got)
	}
	for _, r := range []string{"**/*.log", "*/캐시", "안/기록?/x.log", "안/*.log"} { // 이름이 아니라 무늬다
		must(t, o.web("POST", "/api/item", map[string]any{"id": it.ID, "name": it.Name, "scope": map[string]any{"volatile": []string{r}}, "goal": it.Goal, "schedule": it.Schedule}, &ok))
		if got := o.a.Target().Items[0].Scope.Volatile; !slices.Equal(got, []string{r}) {
			t.Errorf("무늬가 그대로 저장돼야 한다: %q", got)
		}
	}
	for _, r := range []string{"문/*.log", "막힘/*.log"} { // 무늬여도 앞의 폴더는 본다
		err := o.web("POST", "/api/item", map[string]any{"id": it.ID, "name": it.Name, "scope": map[string]any{"volatile": []string{r}}, "goal": it.Goal, "schedule": it.Schedule}, &ok)
		if err == nil || !strings.Contains(err.Error(), "정할 수 없습니다") {
			t.Errorf("%q: %v", r, err)
		}
	}
	if err := o.web("POST", "/api/item", map[string]any{"id": it.ID, "name": it.Name, "scope": map[string]any{"exclude": []string{"임시*/x"}}, "goal": it.Goal, "schedule": it.Schedule}, &ok); err == nil || !strings.Contains(err.Error(), "에만 쓸 수 있습니다") {
		t.Errorf("빼지도 않을 무늬를 받았다: %v", err)
	}
	must(t, save("없는 폴더/아직 없는 것.txt")) // 나중에 생길 것도 정할 수 있다
	must(t, os.Rename(src, src+" 옮김")) // 더한 다음에 폴더를 남의 폴더로 가는 정션으로 바꿔도 따라가지 않는다
	junction(t, src, other)
	if err := save(norm.NFD.String("비밀.txt")); err == nil {
		t.Error("바꿔치기한 폴더 안을 보고 규칙을 받았다")
	}
}

// 폴더 안을 가리키는 링크는 따라가고, 밖을 가리키거나 끝없이 도는 링크는 없는 것이다.
func TestMustFollowsLinksInside(t *testing.T) {
	d := windows.Final(t.TempDir())
	src := filepath.Join(d, "문서")
	put(t, src, map[string]string{"안/깊이/있다.txt": "1"})
	put(t, d, map[string]string{"밖.txt": "1"})
	for at, to := range map[string]string{"바로": `안\깊이`, `안\위로`: `..\안\깊이\있다.txt`, "밖으로": `..\밖.txt`, "전체": filepath.Join(src, "안"), "돌기": "돌기", "맨 위": `\안\깊이`} {
		if err := os.Symlink(to, filepath.Join(src, at)); err != nil {
			t.Skipf("NOT RUN: 링크를 만들 권한이 없다: %v", err)
		}
	}
	got := missing(src, []string{"바로", "바로/있다.txt", "안/위로", "밖으로", "전체/깊이/있다.txt", "돌기", "바로/없다.txt", "맨 위"}, nil)
	if want := []string{"밖으로", "전체/깊이/있다.txt", "돌기", "바로/없다.txt", "맨 위"}; !slices.Equal(got, want) {
		t.Errorf("나온 것 %q\n정답   %q", got, want)
	}
}

// "꼭 있어야 하는 것"으로 정션 너머를 물어볼 수 없다. 시스템의 힘으로 본 답이 화면에 나오면, 남의 폴더에 무엇이 있는지 알게 된다.
func TestMustDoesNotLookThroughJunctions(t *testing.T) {
	d := windows.Final(t.TempDir())
	src, other := filepath.Join(d, "문서"), filepath.Join(d, "남의 것")
	put(t, src, map[string]string{"안/있다.txt": "1", "빔.txt": ""})
	put(t, other, map[string]string{"비밀.txt": "1"})
	junction(t, filepath.Join(src, "문"), other)
	got := missing(src, []string{"안", "안/있다.txt", "빔.txt", "없다.txt", "문", "문/비밀.txt", "../남의 것/비밀.txt"}, nil)
	if want := []string{"빔.txt", "없다.txt", "문", "문/비밀.txt", "../남의 것/비밀.txt"}; !slices.Equal(got, want) {
		t.Errorf("나온 것 %q\n정답   %q", got, want)
	}
}

// 닿지 못한 곳이 어디인지 기록에도 바르게 남는다. 오류 53(꺼진 서버)과 3(뽑힌 디스크)은 Go가 "파일이 없다"로도 여긴다.
func TestUnreachableIsNotMissing(t *testing.T) {
	for _, e := range []error{win.ERROR_BAD_NETPATH, win.ERROR_PATH_NOT_FOUND, win.ERROR_BAD_NET_NAME, win.ERROR_LOGON_FAILURE, win.ERROR_ACCESS_DENIED} {
		e = fmt.Errorf("들어가지 못했습니다: %w", e)
		if c := problemCode(because(engine.ErrUnreachable, e)); c != core.ProbUnreachable {
			t.Errorf("보관하는 곳(%v): %s", e, c)
		}
		if c := problemCode(because(noSource{}, e)); c != core.ProbMustMissing {
			t.Errorf("지킬 폴더(%v): %s", e, c)
		}
	}
}
