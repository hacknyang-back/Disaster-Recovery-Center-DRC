package app

import (
	"crypto/sha256"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform/windows"
	win "golang.org/x/sys/windows"
)

// 원본 기록표나 엔진의 파일 목록을 정답지로 쓰지 않는다.
type observedFile struct {
	dir, readonly   bool
	bytes, modified int64
	hash            [32]byte
	acl             string
}

func observeFiles(t *testing.T, root string) map[string]observedFile {
	t.Helper()
	out := map[string]observedFile{}
	must(t, filepath.WalkDir(root, func(p string, d os.DirEntry, e error) error {
		if e != nil || p == root {
			return e
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		// NTFS 열거 결과에는 자식이 생기기 전의 수정 시각이 남기도 한다.
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		s, err := f.Stat()
		f.Close()
		if err != nil {
			return err
		}
		v := observedFile{dir: d.IsDir(), readonly: s.Mode()&0200 == 0, modified: s.ModTime().UnixNano()}
		if !v.dir {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			v.hash = sha256.Sum256(b)
			v.bytes = int64(len(b))
		}
		name := p
		if len(name) > 245 {
			name = `\\?\` + p
		}
		acl, err := win.GetNamedSecurityInfo(name, win.SE_FILE_OBJECT, win.DACL_SECURITY_INFORMATION)
		if err != nil {
			return err
		}
		v.acl = acl.String()
		out[rel] = v
		return nil
	}))
	return out
}
func TestWindowsRestoreQuality(t *testing.T) {
	o := newOffice(t)
	src := t.TempDir()
	long := strings.Repeat("긴-폴더_01234567890123456789"+string(os.PathSeparator), 10) + "끝.txt"
	put(t, src, map[string]string{"빈 파일": "", "읽기 전용 [#] (한글) & !.txt": "한 줄", "자료.bin": "\x00\x01\xff", long: "긴 경로"})
	must(t, os.Mkdir(filepath.Join(src, "빈 폴더"), 0700))
	must(t, os.Mkdir(filepath.Join(src, strings.Repeat("길", 104)), 0700))
	readOnly := filepath.Join(src, "읽기 전용 [#] (한글) & !.txt")
	at := time.Date(2022, 3, 4, 5, 6, 7, 345600000, time.UTC)
	must(t, os.Chtimes(readOnly, at, at))
	must(t, os.Chmod(readOnly, 0400))
	defer os.Chmod(readOnly, 0600)
	must(t, os.WriteFile(filepath.Join(src, "자료.bin")+":memo", []byte("추가 정보"), 0600))
	folderTime := time.Date(2019, 3, 4, 5, 6, 7, 123456700, time.UTC)
	must(t, os.Chtimes(filepath.Join(src, "빈 폴더"), folderTime, folderTime))
	must(t, os.Chtimes(filepath.Dir(filepath.Join(src, long)), folderTime, folderTime))
	before := observeFiles(t, src)
	dir, err := os.OpenRoot(src)
	must(t, err)
	defer dir.Close()
	for path := range before {
		_, extra, err := windows.Metadata(dir, path)
		if err != nil || extra != (path == "자료.bin") {
			t.Fatalf("속성 %s %t %v", path, extra, err)
		}
	}
	r := as[core.Run](t, o.job("/api/setup", map[string]string{"folder": src, "store": filepath.Join(t.TempDir(), "repo")}).Result)
	if r.Result != core.ResOK {
		t.Fatal("백업 실패", r.Problems)
	}
	parent := t.TempDir()
	sentinel := filepath.Join(parent, "이미 있는 파일")
	must(t, os.WriteFile(sentinel, []byte("그대로"), 0600))
	body := map[string]string{"item": r.Item, "store": r.Store, "snapshot": r.Snapshot, "parent": parent}
	j := o.job("/api/restore", body)
	if j.Error != "" {
		t.Fatal(j.Error)
	}
	restored := as[Restored](t, j.Result)
	after := observeFiles(t, restored.Path)
	if restored.Snapshot != r.Snapshot {
		t.Error("사본 번호 불일치")
	}
	if b, e := os.ReadFile(o.a.coveragePath(r.Item)); e != nil || !strings.Contains(string(b), "acl") || !strings.Contains(string(b), strings.Repeat("길", 104)) {
		t.Error("속성 기록 없음")
	}
	if len(before) != len(after) || !restored.OK || restored.Quality != "limited" || !strings.Contains(restored.Text, "추가 데이터 스트림이 있는 원본 항목 1개") || !strings.Contains(restored.Text, "권한이 다릅니다") {
		t.Fatal("목록 또는 안내 오류", len(before), len(after), restored.Text)
	}
	if after["빈 폴더"].modified != folderTime.UnixNano() {
		t.Error("빈 폴더 수정 시각 손실")
	}
	if !strings.Contains(restored.Text, "스트림 내용은 복원하지") {
		t.Error("추가 스트림 내용 미복원 안내 누락")
	}
	var total, files, diffs, aclDiff int64
	for path, a := range before {
		b, ok := after[path]
		if !ok || a.dir != b.dir || a.bytes != b.bytes || a.hash != b.hash {
			t.Fatal("내용 불일치", path)
		}
		if b.acl == "" || strings.Contains(b.acl, ";;;WD)") || strings.Contains(b.acl, ";;;BU)") {
			t.Fatal("복원 결과 공개됨")
		}
		if a.dir && a.modified != b.modified {
			t.Error("하위 폴더 수정 시각 손실", len(path), a.modified, b.modified)
		}
		if a.acl != b.acl {
			aclDiff++
		}
		if !a.dir {
			total += a.bytes
			files++
			if a.readonly != b.readonly || a.modified != b.modified {
				diffs++
			}
		}
	}
	if files != restored.Files.HashEqual || total != restored.Bytes || restored.Files.MetaDiff < diffs || diffs != 0 && restored.Quality != "limited" {
		t.Fatal("비교 수치", restored.Text)
	}
	if _, err := os.Stat(filepath.Join(restored.Path, "자료.bin") + ":memo"); !os.IsNotExist(err) {
		t.Fatal("스트림 지원 범위가 달라졌다")
	}
	t.Logf("files=%d bytes=%d attrDiff=%d aclDiff=%d quality=%s", files, total, diffs, aclDiff, restored.Quality)
	body["snapshot"] = "missing"
	if j = o.job("/api/restore", body); j.Error == "" {
		t.Fatal("없는 사본 복원")
	}
	if b, err := os.ReadFile(sentinel); err != nil || string(b) != "그대로" {
		t.Fatal("기존 자료 훼손")
	}
}
func TestWindowsQualityClasses(t *testing.T) {
	for _, want := range []string{"complete", "limited", "failed", "partial"} {
		r := Restored{OK: true, Files: core.FileCompare{Total: 2, HashEqual: 2}}
		switch want {
		case "limited":
			r.Files.MetaDiff = 1
		case "partial":
			r.Files.HashEqual--
			r.Files.Volatile++
		case "failed":
			r.Files.Mismatch++
		}
		describeRestore(&r, nil)
		if r.Quality != want || r.OK != (want == "complete" || want == "limited") {
			t.Fatal(want, r)
		}
	}
}
func TestWindowsSpace(t *testing.T) {
	for _, s := range [][3]int64{{math.MaxInt64, 2, 0}, {math.MaxInt64, 0, math.MaxInt64}, {-1, 10, 10}, {1 << 30, 2 << 30, 3 << 30}} {
		if _, err := estimateSpace(s[0], s[1], s[2]); !errors.Is(err, problem(core.ProbNoSpace)) {
			t.Fatal("공간 확인", s)
		}
	}
	if note, err := estimateSpace(1<<30, 2<<30, 4<<30); err != nil || !strings.Contains(note, "2048.0") || !strings.Contains(note, "4096.0") {
		t.Fatal(note, err)
	}
}

func TestWindowsFileCreationAndLimits(t *testing.T) {
	o := newOffice(t)
	src := t.TempDir()
	put(t, src, map[string]string{"날짜": "abcdef", "숨김": "other"})
	p := filepath.Join(src, "날짜")
	at := win.NsecToFiletime(time.Date(2016, 1, 2, 3, 4, 5, 0, time.UTC).UnixNano())
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	must(t, err)
	must(t, win.SetFileTime(win.Handle(f.Fd()), &at, nil, nil))
	must(t, f.Close())
	hidden, err := win.UTF16PtrFromString(filepath.Join(src, "숨김"))
	must(t, err)
	must(t, win.SetFileAttributes(hidden, win.FILE_ATTRIBUTE_HIDDEN))
	must(t, os.WriteFile(p+":Zone.Identifier", []byte("[ZoneTransfer]\r\nZoneId=3\r\n"), 0600))
	first := as[core.Run](t, o.job("/api/setup", map[string]string{"folder": src, "store": filepath.Join(t.TempDir(), "repo")}).Result)
	if first.Result != core.ResOK {
		t.Fatal(first.Result)
	}
	r := as[Restored](t, o.job("/api/restore", map[string]string{"item": first.Item, "store": first.Store, "snapshot": first.Snapshot, "parent": t.TempDir()}).Result)
	if !r.OK || r.Quality != "limited" || !strings.Contains(r.Text, "숨김") || !strings.Contains(r.Text, "상속") || !strings.Contains(r.Text, "출처") {
		t.Error("속성 한계 안내 누락", r.Text)
	}
	g, err := os.Open(filepath.Join(r.Path, "날짜"))
	must(t, err)
	defer g.Close()
	var info win.ByHandleFileInformation
	must(t, win.GetFileInformationByHandle(win.Handle(g.Fd()), &info))
	if info.CreationTime != at {
		t.Fatal("생성 시각이 다름")
	}
}

func TestWindowsLinkedMetadata(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	f, err := root.Create("sparse")
	if err != nil {
		t.Fatal(err)
	}
	var n uint32
	err = win.DeviceIoControl(win.Handle(f.Fd()), 0x900c4, nil, 0, nil, 0, &n, nil) // FSCTL_SET_SPARSE
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err = root.Link("sparse", "other"); err != nil {
		t.Fatal(err)
	}
	m, err := windows.Inspect(root, "other")
	if err != nil || !m.Hard || !m.Sparse {
		t.Fatalf("hard=%v sparse=%v err=%v", m.Hard, m.Sparse, err)
	}
	if windows.RestoreCreated(root, "sparse", time.Now().Add(-time.Hour).UnixNano()) == nil {
		t.Fatal("changed a shared file")
	}
	after, err := windows.Inspect(root, "other")
	if err != nil || after.Created != m.Created {
		t.Fatal("link changed")
	}
}

func TestWindowsZoneAmongManyStreams(t *testing.T) {
	dir := t.TempDir()
	name := "sample"
	p := filepath.Join(dir, name)
	must(t, os.WriteFile(p, []byte("file"), 0600))
	for _, s := range []string{"one", "two", "three", "Zone.Identifier", "five"} {
		must(t, os.WriteFile(p+":"+s, []byte("synthetic"), 0600))
	}
	root, e := os.OpenRoot(dir)
	must(t, e)
	defer root.Close()
	m, e := windows.Inspect(root, name)
	must(t, e)
	if !m.Extra || !m.Zone {
		t.Fatal("여러 스트림 속 출처 표시 누락")
	}
}

func TestWindowsFolderTimeHandle(t *testing.T) {
	base := t.TempDir()
	p := filepath.Join(base, "folder")
	must(t, os.Mkdir(p, 0700))
	r, e := os.OpenRoot(base)
	must(t, e)
	defer r.Close()
	at := time.Now().Add(-time.Hour).Truncate(100 * time.Nanosecond)
	must(t, windows.RestoreFolderTime(r, "folder", at.UnixNano()))
	st, e := os.Stat(p)
	must(t, e)
	if !st.ModTime().Equal(at) {
		t.Fatal("folder timestamp")
	}
	target := t.TempDir()
	j := filepath.Join(base, "outside")
	junction(t, j, target)
	if windows.RestoreFolderTime(r, "outside", at.UnixNano()) == nil {
		t.Fatal("junction")
	}
}
