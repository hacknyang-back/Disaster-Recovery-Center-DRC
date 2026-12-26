package app

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	win "golang.org/x/sys/windows"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/manifest"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform/windows"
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
	a := mk()
	trueSizes(a, d, true)
	if e := a.Entries[0]; e.Size != 5000 || e.Hash != "x" || a.Head.Bytes != 5000 {
		t.Errorf("붙잡은 순간의 크기가 아니다: %+v", e)
	}
	b := mk()
	trueSizes(b, d, false)
	if e := b.Entries[0]; e.Why != manifest.WhyChanging || e.Hash != "" {
		t.Errorf("바뀌고 있는 파일을 견줄 수 있다고 했다: %+v", e)
	}
}
