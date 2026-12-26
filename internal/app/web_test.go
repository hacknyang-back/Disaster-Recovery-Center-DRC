package app

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
)

// door 는 화면의 문이다. 실제 포트를 열지 않고 문지기만 세운다.
func door(a *App) (*webUI, http.Handler) {
	w := &webUI{addr: "127.0.0.1:9", once: map[string]time.Time{}, in: map[string]time.Time{}}
	a.web = w
	return w, w.guard(a.api())
}

func knock(h http.Handler, method, path, body string, head map[string]string) (int, string, http.Header) {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Host = "127.0.0.1:9"
	for k, v := range head {
		if k == "Host" {
			r.Host = v
		} else {
			r.Header.Set(k, v)
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	b, _ := io.ReadAll(w.Result().Body)
	return w.Code, string(b), w.Result().Header
}

func ticketOf(t *testing.T, a *App) string {
	t.Helper()
	_, b, _ := knock(a.api(), "POST", "/api/own/ticket", "", nil)
	var v struct{ URL string }
	must(t, json.Unmarshal([]byte(b), &v))
	_, x, ok := strings.Cut(v.URL, "/#enter=")
	if !ok || len(x) != 64 {
		t.Fatalf("표의 모양: %s", b)
	}
	return x
}

func TestDoorOfTheScreen(t *testing.T) {
	a, err := Open(Options{Dir: filepath.Join(t.TempDir(), "s"), Engine: "/bin/false", Programs: "/nowhere"})
	must(t, err)
	defer a.Close()
	w, h := door(a)

	// 모든 API는 열쇠 없이는 닫혀 있다
	for _, p := range []string{"GET /api/state", "GET /api/dirs", "GET /api/copies", "GET /api/files", "GET /api/wait", "POST /api/setup", "POST /api/folder", "POST /api/office", "POST /api/item", "POST /api/item/remove", "POST /api/backup", "POST /api/drill", "POST /api/restore", "POST /api/read", "POST /api/cancel", "POST /api/ack", "POST /api/paper", "POST /api/paper/ask", "POST /api/paper/confirm", "POST /api/paper/open", "POST /api/own/ticket", "GET /api/none"} {
		m, path, _ := strings.Cut(p, " ")
		for _, k := range []string{"", "0", strings.Repeat("0", 64)} {
			if c, b, _ := knock(h, m, path, "{}", map[string]string{"X-DRC-Key": k}); c != http.StatusUnauthorized {
				t.Errorf("열쇠 %q로 %s가 열렸다: %d %s", k, p, c, b)
			}
		}
	}
	tk := ticketOf(t, a)
	enter := func(x string) (int, string) {
		c, b, _ := knock(h, "POST", "/api/enter", `{"ticket":"`+x+`"}`, nil)
		var v struct{ Key string }
		_ = json.Unmarshal([]byte(b), &v)
		return c, v.Key
	}
	if c, _ := enter(strings.Repeat("a", 64)); c != 401 {
		t.Error("틀린 표로 들어왔다")
	}
	c, key := enter(tk)
	if c != 200 || len(key) != 64 {
		t.Fatalf("표로 들어가지 못한다: %d", c)
	}
	if c, _ := enter(tk); c != 401 {
		t.Error("한 번 쓴 표가 또 먹혔다")
	}
	old := ticketOf(t, a)
	w.mu.Lock()
	w.once[digest(old)] = time.Now().Add(-time.Second)
	w.mu.Unlock()
	if c, _ := enter(old); c != 401 {
		t.Error("시간이 지난 표가 먹혔다")
	}
	in := func(more ...string) map[string]string {
		m := map[string]string{"X-DRC-Key": key}
		for i := 0; i < len(more); i += 2 {
			m[more[i]] = more[i+1]
		}
		return m
	}
	if c, _, _ := knock(h, "GET", "/api/state", "", in("Origin", "http://127.0.0.1:9")); c != 200 {
		t.Errorf("열쇠가 있는데 안 열린다: %d", c)
	}
	if c, _, _ := knock(h, "POST", "/api/own/ticket", "", in()); c != 403 {
		t.Errorf("화면에서 새 표를 만들 수 있다: %d", c)
	}
	// 이름을 속인 요청, 다른 곳에서 온 요청
	for _, host := range []string{"evil.example:9", "127.0.0.1.evil.example", "", "169.254.169.254"} {
		if c, _, _ := knock(h, "GET", "/api/state", "", in("Host", host)); c != http.StatusMisdirectedRequest {
			t.Errorf("이름 %q로 열렸다: %d", host, c)
		}
	}
	for _, o := range []string{"http://evil.example", "http://127.0.0.1:10", "null", "http://localhost:9", "%zz"} {
		if c, _, _ := knock(h, "POST", "/api/backup", "{}", in("Origin", o)); c != http.StatusForbidden {
			t.Errorf("%q에서 온 요청이 통했다: %d", o, c)
		}
	}
	// 끝난 열쇠
	w.mu.Lock()
	w.in[digest(key)] = time.Now().Add(-time.Second)
	w.mu.Unlock()
	if c, _, _ := knock(h, "GET", "/api/state", "", in()); c != 401 {
		t.Error("끝난 열쇠가 먹혔다")
	}
	// 화면 파일과 머리글
	c, b, hd := knock(h, "GET", "/", "", nil)
	if c != 200 || !strings.Contains(b, "/app.js") {
		t.Errorf("화면이 안 나온다: %d", c)
	}
	if p := hd.Get("Content-Security-Policy"); !strings.Contains(p, "default-src 'none'") || !strings.Contains(p, "script-src 'self';") || hd.Get("Set-Cookie") != "" {
		t.Errorf("머리글: %v", hd)
	}
	for _, p := range []string{"/../web.go", "/..%2f..%2fgo.mod", "/%2e%2e/web.go", "//etc/passwd"} {
		if c, b, _ := knock(h, "GET", p, "", nil); c == 200 && !strings.Contains(b, "/app.js") {
			t.Errorf("화면 폴더 밖의 파일이 나왔다: %s", p)
		}
	}
	if c, _, _ := knock(h, "POST", "/", "", nil); c != 405 {
		t.Errorf("화면 파일에 POST: %d", c)
	}
}

// 화면이 받는 어떤 답에도 암호가 없다. 암호는 복구 종이를 만들 때 한 번만 나온다.
func TestStateHasNoSecrets(t *testing.T) {
	w := newWorld(t)
	w.backup()
	s, err := w.a.store("")
	must(t, err)
	sec, err := w.a.secrets(s)
	must(t, err)
	pw := sec.Password.Reveal()
	if len(pw) < 20 {
		t.Fatal("암호를 읽지 못했다")
	}
	hidden := []string{pw, strings.ReplaceAll(pw, "-", "")}
	api := w.a.api()
	for _, p := range []string{"/api/state", "/api/copies?item=" + w.item + "&store=" + s.ID} {
		c, b, _ := knock(api, "GET", p, "", nil)
		if c != 200 {
			t.Fatalf("%s: %d %s", p, c, b)
		}
		if slices.ContainsFunc(hidden, func(x string) bool { return strings.Contains(b, x) }) {
			t.Errorf("%s에 암호가 들어 있다", p)
		}
	}
	// 기록장과 설정과 임시 폴더에도 없다
	must(t, filepath.WalkDir(w.dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() || strings.Contains(p, "/secrets/") {
			return err
		}
		b, err := os.ReadFile(p)
		if err == nil && slices.ContainsFunc(hidden, func(x string) bool { return strings.Contains(string(b), x) }) {
			t.Errorf("비밀 자리가 아닌 곳에 암호가 있다: %s", strings.TrimPrefix(p, w.dir))
		}
		return err
	}))
}

func TestSudden(t *testing.T) {
	at := time.Date(2026, 12, 20, 2, 0, 0, 0, time.UTC)
	run := func(day, files, changed int64) core.Run {
		return core.Run{ID: "r", Snapshot: "k", Start: at.AddDate(0, 0, int(day)), Files: files, Changed: changed}
	}
	calm := []core.Run{run(0, 1000, 1000), run(1, 1000, 10), run(2, 1000, 12), run(3, 1000, 9)}
	busy := []core.Run{run(0, 1000, 1000), run(1, 1000, 300), run(2, 1000, 320), run(3, 1000, 280)}
	for _, x := range []struct {
		name string
		past []core.Run
		now  core.Run
		want bool
	}{
		{"첫 백업", nil, run(0, 1000, 1000), false},
		{"보통 날", calm, run(4, 1000, 20), false},
		{"모두 암호로 잠긴 날", calm, run(4, 1000, 1000), true},
		{"20%를 막 넘음", calm, run(4, 1000, 201), true},
		{"20%를 못 넘음", calm, run(4, 1000, 200), false},
		{"원래 많이 바뀌는 곳", busy, run(4, 1000, 500), false},
		{"절반 밑으로 줄어듦", calm, run(4, 499, 0), true},
		{"하나도 없음", calm, run(4, 0, 0), true},
		{"두 번째 백업에서 모두 바뀜", calm[:1], run(1, 1000, 1000), true},
	} {
		if got := sudden(x.past, x.now); got != x.want {
			t.Errorf("%s: %v", x.name, got)
		}
	}
}
