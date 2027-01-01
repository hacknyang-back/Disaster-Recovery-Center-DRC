package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	gotoken "go/token"
	"io"
	"io/fs"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	win "golang.org/x/sys/windows"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform/local"
	sheet "github.com/hacknyang-back/Disaster-Recovery-Center-DRC/packaging/windows/answer"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/web"
)

// 공통에서 베껴 온 것들이다. 공통이 바뀌면 여기서 떨어진다. 바뀐 까닭을 보고 *_windows.go를 맞춘 다음 값을 고친다.
func TestCopiedFromCommon(t *testing.T) {
	want := map[string]string{
		"backup.go Backup":                "598f5d8b2d43c373",
		"backup.go backupFolder":          "116c0ec3ef68d16f",
		"../engine/kopia/kopia.go Backup": "38661cd48baa516f",
		"backup.go tidyUp":                "f08e86de74acab9e",
		"jobs.go Run":                     "56b2ae5fec8127a3",
		"jobs.go lane":                    "914532dae63a9247",
	}
	for k, w := range want {
		file, name, _ := strings.Cut(k, " ")
		src, err := os.ReadFile(file)
		must(t, err)
		src = bytes.ReplaceAll(src, []byte("\r\n"), []byte("\n"))
		set := gotoken.NewFileSet()
		f, err := parser.ParseFile(set, file, src, 0)
		must(t, err)
		got := ""
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Name.Name == name && fn.Recv != nil {
				h := sha256.Sum256(src[set.Position(fn.Pos()).Offset:set.Position(fn.End()).Offset])
				got = hex.EncodeToString(h[:8])
			}
		}
		if got != w {
			t.Errorf("공통의 %s가 바뀌었다: %s", k, got)
		}
	}
}

// 접수대는 공통의 부탁을 하나도 빠짐없이 안다. 모르는 부탁은 안으로 들어가지 않는다.
func TestDeskKnowsEveryRoute(t *testing.T) {
	src, err := os.ReadFile("web.go")
	must(t, err)
	own, err := os.ReadFile("serve_windows.go")
	must(t, err)
	found := regexp.MustCompile(`\bon\("([A-Z]+ /api/[^"]+)"`).FindAllSubmatch(src, -1)
	if len(found) < 25 {
		t.Fatalf("공통의 부탁 목록을 찾지 못했다: %d", len(found))
	}
	for _, m := range found {
		r := string(m[1])
		special := bytes.Contains(own, []byte("case \""+r+"\"")) || bytes.Contains(own, []byte("\", \""+r+"\":"))
		if n := btoi(special) + btoi(slices.Contains(through, r)) + btoi(slices.Contains(noDB, r)) + btoi(slices.Contains(farRoutes, r)) + btoi(slices.Contains(noExercise, r)); n == 0 {
			t.Errorf("접수대가 모르는 부탁이다. 시스템 권한으로 해도 되는지 보고 정한다: %s", r)
		}
	}
	for _, route := range farRoutes {
		method, path, _ := strings.Cut(route, " ")
		req, err := http.NewRequest(method, path, nil)
		must(t, err)
		if _, err := (&desk{}).serve(req); err == nil {
			t.Errorf("사람을 확인하지 않음: %s", route)
		}
	}
	o := newOffice(t)
	evil := filepath.Join(t.TempDir(), "bin")
	for _, r := range []string{"POST /api/db", "POST /api/db/check", "POST /api/db/change", "POST /api/exercise/start", "POST /api/새것"} {
		m, p, _ := strings.Cut(r, " ")
		for _, by := range []func(string, string, any, any) error{o.web, func(m, p string, in, out any) error { return o.ask(o.pipe, "http://drc", m, p, in, out) }} {
			err := by(m, p, map[string]any{"host": "127.0.0.1", "port": 1, "user": "x", "bin": evil}, nil)
			if err == nil || !strings.Contains(err.Error(), "아직 하지 않습니다") && !strings.Contains(err.Error(), "모르는 부탁") {
				t.Errorf("%s를 막지 않았다: %v", r, err)
			}
		}
	}
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// 화면의 글에 리눅스에서만 맞는 말이 남아 있으면 안 된다. 바꿀 말이 공통에서 사라졌으면 그것도 알아야 한다.
func TestWindowsWords(t *testing.T) {
	js, err := web.Files.ReadFile("static/app.js")
	must(t, err)
	code := js
	for _, f := range []string{"web.go", "app.go", "../core/words.go", "../core/judge.go", "../manifest/manifest.go"} {
		b, err := os.ReadFile(f)
		must(t, err)
		code = append(slices.Clone(code), b...)
	}
	for _, w := range words {
		if !bytes.Contains(code, []byte(w[0])) {
			t.Errorf("공통에 이제 없는 말이다: %s", w[0])
		}
	}
	k := &kept{h: http.Header{}}
	_, _ = k.Write(js)
	inWindowsScript(k)
	for _, part := range []string{"farForm())", "old.insecure", "마지막 원격 복사", "/api/far/check", "/api/far/copy", "/api/far/locks", "/api/restore", "progressbar"} {
		if !bytes.Contains(k.b.Bytes(), []byte(part)) {
			t.Errorf("원격 화면에서 빠짐: %s", part)
		}
	}
	for _, bad := range []string{"/home/me", "/media/", "/srv/", "예: /", "dbPanel(), panel", "drc ui", "터미널", "sudo", "리눅스", "ssh ", "of bars)"} {
		if bytes.Contains(k.b.Bytes(), []byte(bad)) {
			t.Errorf("Windows 화면에 남았다: %s", bad)
		}
	}
	if page := forWindows(paperHTML); strings.Contains(page, "리눅스") || strings.Contains(page, "sha256sum") || strings.Contains(page, "~/noah") || !strings.Contains(page, "Get-FileHash") {
		t.Error("종이에 리눅스의 명령이 남았다")
	}
}

// office 는 화면을 연 사람처럼 통로와 화면의 문으로만 부탁한다.
type office struct {
	t    *testing.T
	a    *App
	dir  string
	page string // 화면의 주소
	eng  string
	key  string
	stop func()
	pipe *http.Client
}

func newOffice(t *testing.T) *office {
	if bin == "" {
		t.Skip("NOT RUN: DRC_TEST_KOPIA에 엔진의 경로를 적어야 한다")
	}
	o := &office{t: t, dir: filepath.Join(t.TempDir(), "state"), eng: os.Getenv("DRC_TEST_KOPIA")}
	o.open()
	return o
}

func (o *office) open() {
	o.t.Helper()
	a, err := openWindows(Options{Dir: o.dir, Engine: o.eng, Programs: bin})
	must(o.t, err)
	c, cancel := context.WithCancel(ctx)
	done := make(chan struct{}, 2)
	go func() { a.RunWindows(c, false); done <- struct{}{} }()
	go func() { _ = a.ServeWindows(c, true); done <- struct{}{} }()
	shut := false
	o.a, o.stop = a, func() {
		if !shut {
			shut = true
			cancel()
			<-done
			<-done
			_ = a.Close()
		}
	}
	o.t.Cleanup(o.stop)
	p := local.New("")
	o.pipe = &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return p.DialLocal(ctx, o.dir) }}}
	var u struct{ URL string }
	for range 100 {
		if err = o.ask(o.pipe, "http://drc", "POST", "/api/own/ticket", nil, &u); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	must(o.t, err)
	page, ticket, _ := strings.Cut(u.URL, "/#enter=")
	o.page = page
	var k struct{ Key string }
	must(o.t, o.ask(http.DefaultClient, page, "POST", "/api/enter", map[string]string{"ticket": ticket}, &k))
	o.key = k.Key
}

func (o *office) ask(c *http.Client, base, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	q, err := http.NewRequest(method, base+path, body)
	if err != nil {
		return err
	}
	q.Header.Set("X-DRC-Key", o.key)
	r, err := c.Do(q)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		var e struct{ Error, Detail string }
		_ = json.NewDecoder(r.Body).Decode(&e)
		return errors.New(e.Error + "\n" + e.Detail)
	}
	return json.NewDecoder(r.Body).Decode(out)
}

func (o *office) web(method, path string, in, out any) error {
	return o.ask(http.DefaultClient, o.page, method, path, in, out)
}

func (o *office) job(path string, in any) Job {
	o.t.Helper()
	var j struct{ Job string }
	must(o.t, o.web("POST", path, in, &j))
	for {
		var r Job
		must(o.t, o.web("GET", "/api/wait?job="+url.QueryEscape(j.Job), nil, &r))
		if !r.End.IsZero() {
			return r
		}
	}
}

func as[T any](t *testing.T, v any) (out T) {
	t.Helper()
	b, _ := json.Marshal(v)
	must(t, json.Unmarshal(b, &out))
	return
}

func sampleOf(r core.Run, code string) []string {
	for _, p := range r.Problems {
		if p.Code == code {
			s := slices.Clone(p.Sample)
			slices.Sort(s)
			return s
		}
	}
	return nil
}

func same(t *testing.T, what string, got, want []string) {
	t.Helper()
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("%s:\n  나온 것 %q\n  정답   %q", what, got, want)
	}
}

// 사람이 하는 순서 그대로: 폴더와 디스크를 고르고, 백업하고, 되살려 보고, 날짜를 골라 되살린다. 채점은 먼저 적어 둔 정답지로만 한다.
func TestOfficeByAnswerKey(t *testing.T) {
	o := newOffice(t)
	d := t.TempDir()
	src, dst, out := filepath.Join(d, "사무실 문서"), filepath.Join(d, "외장", "노아"), filepath.Join(d, "꺼낸 것")
	must(t, os.MkdirAll(filepath.Dir(dst), 0o755))
	must(t, os.MkdirAll(out, 0o755))
	exact := win.GetCurrentProcessToken().IsElevated()
	if os.Getenv("DRC_TEST_ADMIN") == "1" && !exact {
		t.Fatal("관리자 권한으로 돌려야 한다")
	}
	key := sheet.Make(31)
	unread, bad := []string{}, []string{}
	for i := range key.Items {
		it := &key.Items[i]
		if it.Kind == "locked" && !exact { // 한 순간을 붙잡지 못하는 자리에서는 잠긴 파일을 담지 못한다. 그렇다고 말해야 한다
			it.Want = sheet.Gone
		}
		switch {
		case it.Kind == "denied", it.Kind == "locked" && !exact:
			unread = append(unread, it.Path)
		case it.Kind == "badname":
			bad = append(bad, it.Path)
		}
	}
	must(t, key.Save(filepath.Join(d, "정답.json")))
	must(t, key.Plant(src))
	h, err := sheet.Lock(filepath.Join(src, "장부", "열어 둔 장부.xlsx"))
	must(t, err)
	defer win.CloseHandle(h)

	first := as[core.Run](t, o.job("/api/setup", map[string]string{"folder": src, "store": dst}).Result)
	if first.Result != core.ResPartial || first.Snapshot == "" {
		t.Fatalf("못 읽은 것이 있는데 %q라고 한다: %+v", first.Result, first.Problems)
	}
	same(t, "못 읽은 것", sampleOf(first, core.ProbUnreadable), unread)
	same(t, "담지 못하는 이름", sampleOf(first, core.ProbBadName), bad)
	same(t, "따라가지 않은 것", sampleOf(first, core.ProbSpecial), []string{"거래처/정션"})
	if len(first.Problems) != 3 {
		t.Errorf("넣지 않은 문제가 있다: %+v", first.Problems)
	}

	var s State
	must(t, o.web("GET", "/api/state", nil, &s))
	if c := s.Verdict.Cells[0]; c.State != core.Unknown || c.Color == "green" {
		t.Fatalf("되살려 보기 전인데 %s", c.State)
	}
	item, store := s.Target.Items[0].ID, s.Target.Stores[0].ID
	v := as[core.Drill](t, o.job("/api/drill", map[string]string{"item": item, "store": store}).Result)
	if v.Files == nil || v.Files.Mismatch+v.Files.Missing+v.Files.Extra != 0 || !v.Isolation.Proved || v.Isolation.Network != "none" {
		t.Fatalf("%+v %+v", v, v.Files)
	}
	must(t, o.web("GET", "/api/state", nil, &s))
	if c := s.Verdict.Cells[0]; c.State != core.Partial || c.Color == "green" {
		t.Fatalf("못 읽은 파일이 있는데 %s(%s)", c.State, c.Color)
	}

	take := func(snap, sub string) Restored {
		t.Helper()
		j := o.job("/api/restore", map[string]string{"item": item, "store": store, "snapshot": snap, "sub": sub, "parent": out})
		if j.Error != "" {
			t.Fatalf("되살리기: %s %s", j.Error, j.Detail)
		}
		return as[Restored](t, j.Result)
	}
	r := take(first.Snapshot, "")
	g := key.Mark(r.Path)
	t.Log("채점:", g)
	if l, err := os.ReadDir(out); err != nil || len(l) != 1 || filepath.Dir(r.Path) != filepath.Join(out, l[0].Name()) {
		t.Fatalf("고른 자리에 새 폴더 하나만 생겨야 한다: %v %v %s", l, err, r.Path)
	}
	if !g.Perfect() {
		t.Fatal("정답지와 다르다")
	}

	// 크기와 시각은 그대로 두고 내용만 바꾼다
	quietly := filepath.Join(src, "거래처", "송장 100.csv")
	st, err := os.Stat(quietly)
	must(t, err)
	was, err := os.ReadFile(quietly)
	must(t, err)
	now := bytes.Repeat([]byte("새"), len(was)/3+1)[:len(was)]
	must(t, os.WriteFile(quietly, now, 0o644))
	must(t, os.Chtimes(quietly, st.ModTime(), st.ModTime()))
	second := as[core.Run](t, o.job("/api/backup", map[string]string{"item": item}).Result)
	for _, c := range []struct {
		snap string
		want []byte
	}{{first.Snapshot, was}, {second.Snapshot, now}} { // 날짜를 골라 파일 하나만 꺼낸다
		r := take(c.snap, "거래처/송장 100.csv")
		if b, err := os.ReadFile(filepath.Join(r.Path, "송장 100.csv")); err != nil || !bytes.Equal(b, c.want) || !r.OK {
			t.Errorf("그날의 내용이 아니다: %v %s", err, r.Text)
		}
	}

	// 사본의 비트 하나를 뒤집는다
	big := ""
	var size int64
	for _, p := range packsOf(t, dst) {
		if i, err := os.Stat(p); err == nil && i.Size() > size {
			big, size = p, i.Size()
		}
	}
	b, err := os.ReadFile(big)
	must(t, err)
	b[len(b)/2] ^= 1
	must(t, os.Chmod(big, 0o600))
	must(t, os.WriteFile(big, b, 0o600))
	o.job("/api/drill", map[string]string{"item": item, "store": store})
	must(t, o.web("GET", "/api/state", nil, &s))
	if c := s.Verdict.Cells[0]; c.State != core.Fail || c.Color != "red" {
		t.Fatalf("비트를 뒤집었는데 %s(%s): %+v", c.State, c.Color, c.Reasons)
	}
}

// 화면으로 온 부탁은 아무 자리나 받지 않는다. 하나하나 모두 거절해야 한다.
func TestDeskRefuses(t *testing.T) {
	o := newOffice(t)
	d := t.TempDir()
	in := filepath.Join(d, "문서")
	must(t, os.MkdirAll(filepath.Join(in, "안"), 0o755))
	root, _ := win.GetSystemWindowsDirectory()
	drive := filepath.VolumeName(root) + `\`
	users, _ := win.KnownFolderPath(win.FOLDERID_UserProfiles, 0)
	low := !win.GetCurrentProcessToken().IsElevated()
	var ok map[string]any
	for _, p := range []string{"", ".", "문서", `C:문서`, `\\?\` + in, `\\.\C:\`, filepath.Join(d, "없음"), filepath.Join(o.dir), "/home/me"} {
		if err := o.web("POST", "/api/folder", map[string]string{"path": p}, &ok); err == nil {
			t.Errorf("지킬 폴더로 받았다: %q", p)
		}
	}
	if low {
		for _, p := range []string{drive, root, filepath.Join(root, "System32"), users} {
			if err := o.web("POST", "/api/folder", map[string]string{"path": p}, &ok); err == nil || !strings.Contains(err.Error(), "Windows나 프로그램의 폴더") {
				t.Errorf("보통 권한인데 받았다: %q %v", p, err)
			}
			if err := o.web("POST", "/api/office", map[string]string{"path": filepath.Join(p, "노아")}, &ok); err == nil {
				t.Errorf("보관할 곳으로 받았다: %q", p)
			}
		}
	}
	must(t, o.web("POST", "/api/folder", map[string]string{"path": strings.ToUpper(in)}, &ok)) // 큰 글자로 적어도 같은 폴더다
	if got := o.a.Target().Items[0].Scope.Path; got != in {
		t.Errorf("디스크에 적힌 이름이 아니다: %q", got)
	}
	if err := o.web("POST", "/api/folder", map[string]string{"path": in}, &ok); err == nil {
		t.Error("같은 폴더를 두 번 받았다")
	}
	for _, p := range []string{filepath.Join(in, "노아"), drive, "E:", filepath.Join(d, "없음", "노아")} {
		if err := o.web("POST", "/api/office", map[string]string{"path": p}, &ok); err == nil {
			t.Errorf("보관할 곳으로 받았다: %q", p)
		}
	}
	for _, p := range []string{`\\127.0.0.1\없는공유\폴더`, `//127.0.0.1/없는공유/폴더`} { // 울타리는 공유 폴더에 들어가지 못한다. 시작하기 전에 말한다
		if err := o.web("POST", "/api/restore", map[string]string{"item": o.a.Target().Items[0].ID, "parent": p}, &ok); err == nil || !strings.Contains(err.Error(), "공유 폴더에는 바로") {
			t.Errorf("공유 폴더로 되살리기: %v", err)
		}
	}
	for _, path := range []string{"/api/own/ticket", "/api/own/stop", "/api/own/share"} { // 통로로만 되는 일
		if err := o.web("POST", path, map[string]string{}, &ok); err == nil {
			t.Errorf("화면에서 됐다: %s", path)
		}
	}
	good := o.key
	for _, k := range []string{"", strings.Repeat("0", 64)} {
		o.key = k
		if err := o.web("GET", "/api/state", nil, &ok); err == nil {
			t.Errorf("열쇠 %q로 들어왔다", k)
		}
	}
	o.key = good
	if err := o.web("GET", "/api/dirs?path="+url.QueryEscape("//C:"), nil, &ok); err != nil || ok["at"] != `C:\` || ok["up"] != "/" {
		t.Errorf("드라이브를 열지 못했다: %v %v", ok, err)
	}
	r, err := http.Get(o.page + "/app.js")
	must(t, err)
	js, _ := io.ReadAll(r.Body)
	_ = r.Body.Close()
	if !bytes.Contains(js, []byte(`예: E:\\노아`)) || bytes.Contains(js, []byte("/home/me")) || r.Header.Get("Content-Security-Policy") == "" {
		t.Error("화면의 글이나 보호 머리글이 다르다")
	}
}

// 지킬 규칙. 아무 순서로나 하고, 한 걸음마다 모두 본다.
//  1. 못 읽은 파일이 있으면 "모두 백업함"이라고 하지 않는다
//  2. 견주지 않은 것은 초록이 아니다. 초록이면 그 사본은 정말로 되살려 봐서 모두 같았다
//  3. 원본 폴더에는 쓰지 않는다
//  4. 되살리기는 고른 자리에 새 폴더 하나만 만들고, 그 밖에는 쓰지 않는다
//  5. "같다"고 한 것은 그때의 원본과 정말 같다
func TestRulesInAnyOrder(t *testing.T) {
	if bin == "" {
		t.Skip("NOT RUN: DRC_TEST_KOPIA에 엔진의 경로를 적어야 한다")
	}
	seed, steps := uint64(time.Now().UnixNano()), 24
	if v, err := strconv.ParseUint(os.Getenv("DRC_TEST_SEED"), 10, 64); err == nil {
		seed = v
	}
	if v, err := strconv.Atoi(os.Getenv("DRC_TEST_STEPS")); err == nil {
		steps = v
	}
	t.Logf("다시 해 보려면 DRC_TEST_SEED=%d", seed)
	r := rand.New(rand.NewPCG(seed, 1))
	o := newOffice(t)
	d := t.TempDir()
	src, dst, out := filepath.Join(d, "문서"), filepath.Join(d, "디스크", "노아"), filepath.Join(d, "꺼냄")
	must(t, os.MkdirAll(filepath.Dir(dst), 0o755))
	must(t, os.MkdirAll(out, 0o755))
	truth, shut := map[string]string{}, map[string]bool{} // 지금 원본에 있어야 하는 것, 읽을 수 없게 해 둔 것
	write := func(n string) {
		b := make([]byte, r.IntN(5000))
		for i := range b {
			b[i] = byte(r.Uint32())
		}
		p := filepath.Join(src, filepath.FromSlash(n))
		must(t, os.MkdirAll(filepath.Dir(p), 0o755))
		must(t, os.WriteFile(p, b, 0o644))
		truth[n] = string(b)
	}
	for i := range 12 {
		write(fmt.Sprintf("폴더 %d/파일 %d.txt", i%3, i))
	}
	key := func() string {
		l := []string{}
		for n := range truth {
			if !shut[n] {
				l = append(l, n)
			}
		}
		slices.Sort(l)
		return l[r.IntN(len(l))]
	}
	var ok map[string]any
	must(t, o.web("POST", "/api/folder", map[string]string{"path": src}, &ok))
	must(t, o.web("POST", "/api/office", map[string]string{"path": dst}, &ok))
	item, store := o.a.Target().Items[0].ID, o.a.Target().Stores[0].ID
	type copyOf struct {
		id     string
		has    map[string]string
		unread int
		proven bool // 이 시험이 스스로 본 결과
	}
	var copies []*copyOf
	find := func(id string) *copyOf {
		i := slices.IndexFunc(copies, func(c *copyOf) bool { return c.id == id })
		if i < 0 {
			t.Fatalf("모르는 사본이다: %s", id)
		}
		return copies[i]
	}
	inSource := func() {
		t.Helper()
		seen := 0
		must(t, filepath.WalkDir(src, func(p string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() {
				return err
			}
			rel, _ := filepath.Rel(src, p)
			n := filepath.ToSlash(rel)
			if seen++; shut[n] {
				return nil
			}
			if b, err := os.ReadFile(p); err != nil || string(b) != truth[n] {
				t.Fatalf("규칙 3: 원본이 달라졌다: %s %v", n, err)
			}
			return nil
		}))
		if seen != len(truth) {
			t.Fatalf("규칙 3: 원본의 파일 수가 달라졌다: %d, %d", seen, len(truth))
		}
	}
	made, broken, did := 0, false, []string{}
	backup := func() {
		c := &copyOf{has: map[string]string{}, unread: len(shut)}
		for n, b := range truth {
			if !shut[n] {
				c.has[n] = b
			}
		}
		b := as[core.Run](t, o.job("/api/backup", map[string]string{"item": item}).Result)
		if b.Snapshot == "" {
			if !broken {
				t.Fatalf("백업이 안 됐다: %+v", b)
			}
			return
		}
		c.id = b.Snapshot
		if (b.Result == core.ResOK) != (c.unread == 0) {
			t.Fatalf("규칙 1: 못 읽은 파일이 %d개인데 %s라고 한다: %+v", c.unread, b.Result, b.Problems)
		}
		copies = append(copies, c)
	}
	backup()
	defer func() {
		if t.Failed() {
			t.Logf("여기까지 한 일: %v", did)
		}
	}()
	for step := range steps {
		do := []string{"쓰기", "쓰기", "말없이 바꾸기", "지우기", "권한 빼앗기", "권한 돌려주기", "백업", "백업", "되살려 보기", "되살려 보기", "되살리기", "다시 켜기", "비트 뒤집기"}[r.IntN(13)]
		did = append(did, do)
		switch do {
		case "쓰기":
			write(fmt.Sprintf("폴더 %d/새 파일 %d.txt", r.IntN(4), step))
		case "말없이 바꾸기":
			n := key()
			p := filepath.Join(src, filepath.FromSlash(n))
			st, err := os.Stat(p)
			must(t, err)
			b := []byte(truth[n])
			if len(b) > 0 {
				b[r.IntN(len(b))] ^= 0xff
			}
			must(t, os.WriteFile(p, b, 0o644))
			must(t, os.Chtimes(p, st.ModTime(), st.ModTime()))
			truth[n] = string(b)
		case "지우기":
			if n := key(); len(truth)-len(shut) > 5 {
				must(t, os.Remove(filepath.Join(src, filepath.FromSlash(n))))
				delete(truth, n)
			}
		case "권한 빼앗기":
			if len(truth)-len(shut) > 5 {
				n := key()
				must(t, sheet.Deny(filepath.Join(src, filepath.FromSlash(n))))
				shut[n] = true
			}
		case "권한 돌려주기":
			for n := range shut {
				must(t, openAgain(filepath.Join(src, filepath.FromSlash(n))))
				delete(shut, n)
				break
			}
		case "백업":
			backup()
		case "되살려 보기":
			v := as[core.Drill](t, o.job("/api/drill", map[string]string{"item": item, "store": store}).Result)
			if v.From.Snapshot != "" {
				find(v.From.Snapshot).proven = v.Result == core.ResOK
			}
			if v.Result == core.ResOK && (v.Files == nil || v.Files.HashEqual != int64(len(find(v.From.Snapshot).has))) {
				t.Fatalf("규칙 5: 견준 수가 다르다: %+v", v.Files)
			}
			if v.Result == core.ResOK && find(v.From.Snapshot).unread > 0 {
				t.Fatalf("규칙 1: 못 읽은 파일이 있는 사본이 모두 같다고 한다")
			}
		case "되살리기":
			before, _ := os.ReadDir(out)
			c := copies[r.IntN(len(copies))]
			j := o.job("/api/restore", map[string]string{"item": item, "store": store, "snapshot": c.id, "parent": out})
			after, _ := os.ReadDir(out)
			if len(after) > len(before)+1 {
				t.Fatalf("규칙 4: 새 폴더가 하나보다 많다")
			}
			made++
			x := as[Restored](t, j.Result)
			if j.Error == "" && x.OK != (c.unread == 0) {
				t.Fatalf("규칙 1: 못 읽은 파일 %d개, 답 %v %s", c.unread, x.OK, x.Text)
			}
			if j.Error != "" {
				if !broken {
					t.Fatalf("되살리지 못했다: %s %s", j.Error, j.Detail)
				}
				break
			}
			got := 0
			must(t, filepath.WalkDir(x.Path, func(p string, e fs.DirEntry, err error) error {
				if err != nil || e.IsDir() {
					return err
				}
				rel, _ := filepath.Rel(x.Path, p)
				got++
				if b, err := os.ReadFile(p); err != nil || string(b) != c.has[filepath.ToSlash(rel)] {
					t.Fatalf("규칙 5: 다르다: %s %v", rel, err)
				}
				return nil
			}))
			if got != len(c.has) {
				t.Fatalf("규칙 5: 수가 다르다: %d, %d", got, len(c.has))
			}
		case "다시 켜기":
			o.stop()
			o.open()
		case "비트 뒤집기":
			if step < steps*2/3 || broken { // 깨진 뒤에는 볼 수 있는 규칙이 줄어들므로 뒤쪽에서만 한다
				break
			}
			for _, p := range packsOf(t, dst) {
				b, err := os.ReadFile(p)
				must(t, err)
				b[len(b)/3] ^= 4
				must(t, os.Chmod(p, 0o600))
				must(t, os.WriteFile(p, b, 0o600))
			}
			broken = true
			v := as[core.Drill](t, o.job("/api/drill", map[string]string{"item": item, "store": store}).Result)
			if v.Result == core.ResOK {
				t.Fatal("규칙 2: 모든 묶음의 비트를 뒤집었는데 모두 같다고 한다")
			}
			for _, c := range copies {
				c.proven = false
			}
		}
		inSource()
		if l, _ := os.ReadDir(d); len(l) != 3 {
			t.Fatalf("규칙 4: 고른 자리 밖에 무엇이 생겼다: %v", l)
		}
		c := o.a.Verdict().Cells[0]
		if c.State == core.Proven && (c.Proven == nil || !find(c.Proven.Snapshot).proven) || c.Color == "green" && c.State != core.Proven {
			t.Fatalf("규칙 2: 근거 없는 초록이다: %+v", c)
		}
		if broken && c.Color == "green" {
			t.Fatal("규칙 2: 깨진 사본이 초록이다")
		}
	}
	t.Logf("걸음 %d, 사본 %d, 되살리기 %d: %v", steps, len(copies), made, did)
}

func openAgain(p string) error {
	sd, err := win.SecurityDescriptorFromString("D:AI")
	if err != nil {
		return err
	}
	acl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return win.SetNamedSecurityInfo(p, win.SE_FILE_OBJECT, win.DACL_SECURITY_INFORMATION|win.UNPROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil)
}

// packsOf 는 자료가 담긴 묶음 파일을 모두 찾는다.
func packsOf(t *testing.T, store string) (out []string) {
	t.Helper()
	must(t, filepath.WalkDir(filepath.Join(store, "p"), func(p string, e fs.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			out = append(out, p)
		}
		return err
	}))
	if len(out) == 0 {
		t.Fatal("묶음 파일이 없다")
	}
	return
}
