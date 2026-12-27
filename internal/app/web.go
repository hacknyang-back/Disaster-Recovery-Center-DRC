package app

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/mysrc"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgsrc"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/manifest"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/web"
)

// web 은 화면이다. 127.0.0.1의 빈 포트에만 연다. 같은 컴퓨터의 다른 사용자도 닿을 수 있는 자리이므로,
// 유닉스 소켓(우리 계정만 열 수 있다)으로 받은 한 번 쓰는 표가 있어야 들어온다.
type webUI struct {
	addr string
	mu   sync.Mutex
	once map[string]time.Time // 한 번 쓰는 표의 해시와 끝나는 시각
	in   map[string]time.Time // 들어온 화면의 열쇠 해시와 끝나는 시각
}

const (
	ticketLife  = 2 * time.Minute
	sessionLife = 12 * time.Hour
	maxBody     = 1 << 20
)

func token() (string, string) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	t := hex.EncodeToString(b)
	return t, digest(t)
}

func digest(t string) string { h := sha256.Sum256([]byte(t)); return hex.EncodeToString(h[:]) }

// porch 는 부탁을 받는 문 앞에 서서 누가 부탁했는지 확인하는 것이다. 노아의 힘이 부탁한 사람보다 센 컴퓨터(Windows의 서비스)에서 쓴다.
// 리눅스에서는 비어 있다: 유닉스 소켓은 같은 계정만 열 수 있어서, 부탁한 사람과 노아의 힘이 같다.
type porch struct {
	conn   func(context.Context, net.Conn) context.Context // 통로에 연결될 때마다 한 번. 누구의 연결인지 적어 둔다
	pipe   func(http.Handler) http.Handler                 // 통로의 문 바깥
	web    func(http.Handler) http.Handler                 // 화면의 문 바깥. 열쇠를 보기 전이다
	inside func(http.Handler) http.Handler                 // 두 문 모두, 안으로 들어가기 바로 앞. 화면의 문에서는 열쇠를 본 다음이다
}

// doors 는 통로와 화면의 문을 만든다. w가 nil이면 화면의 문은 없다.
func (a *App) doors(d porch, w *webUI) (own, pages http.Handler) {
	wrap := func(f func(http.Handler) http.Handler, h http.Handler) http.Handler {
		if f == nil {
			return h
		}
		return f(h)
	}
	in := wrap(d.inside, a.api())
	own = wrap(d.pipe, in)
	if w != nil {
		pages = wrap(d.web, w.guard(in))
	}
	return
}

// Serve 는 유닉스 소켓과 화면의 문을 연다. ui가 거짓이면 소켓만 연다.
func (a *App) Serve(ctx context.Context, ui bool) error { return a.serve(ctx, ui, porch{}) }

func (a *App) serve(ctx context.Context, ui bool, d porch) error {
	var l net.Listener
	var w *webUI
	if ui {
		var err error
		if l, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
			return err
		}
		w = &webUI{addr: l.Addr().String(), once: map[string]time.Time{}, in: map[string]time.Time{}}
		a.mu.Lock()
		a.web = w
		a.mu.Unlock()
	}
	first, second := a.doors(d, w)
	own := server(first)
	own.ConnContext = d.conn
	errs := make(chan error, 2)
	go func() { errs <- own.Serve(a.lock) }()
	servers := []*http.Server{own}
	if ui {
		pages := server(second)
		servers = append(servers, pages)
		go func() { errs <- pages.Serve(l) }()
	}
	var err error
	select {
	case <-ctx.Done():
	case <-a.quit:
	case err = <-errs:
	}
	stop, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for _, s := range servers {
		_ = s.Shutdown(stop)
	}
	return err
}

// server 는 천천히 말하거나 열어 두기만 하는 연결이 쌓이지 않게 한다. 받는 글은 모두 작다.
func server(h http.Handler) *http.Server {
	return &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10}
}

func (w *webUI) take(m map[string]time.Time, t string, use bool) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for k, until := range m {
		if time.Now().After(until) {
			delete(m, k)
		}
	}
	h := digest(t)
	_, ok := m[h]
	if use {
		delete(m, h)
	}
	return ok
}

// local 은 이 컴퓨터를 가리키는 이름인지 본다. 다른 이름이면 남의 웹 페이지가 이름을 속여 들어온 것일 수 있다(DNS rebinding).
func localHost(hostport string) bool {
	h, _, err := net.SplitHostPort(hostport)
	if err != nil {
		h = hostport
	}
	return h == "127.0.0.1" || h == "localhost"
}

// guard 는 화면으로 온 요청을 거른다. 열쇠는 쿠키가 아니라 머리글로 받는다:
// 쿠키는 같은 주소의 다른 포트에도 가지만, 화면이 가진 열쇠는 그 화면의 자리에만 있다. 남의 페이지가 대신 보낼 수도 없다.
func (w *webUI) guard(api http.Handler) http.Handler {
	files, _ := fs.Sub(web.Files, "static")
	static := http.FileServerFS(files)
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		h := rw.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; connect-src 'self'; frame-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		if !localHost(r.Host) {
			http.Error(rw, "이 이름으로는 열 수 없습니다", http.StatusMisdirectedRequest)
			return
		}
		if o := r.Header.Get("Origin"); o != "" {
			if u, err := url.Parse(o); err != nil || u.Host != r.Host {
				http.Error(rw, "다른 곳에서 온 요청입니다", http.StatusForbidden)
				return
			}
		}
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				http.Error(rw, "", http.StatusMethodNotAllowed)
				return
			}
			h.Set("Cache-Control", "no-cache")
			static.ServeHTTP(rw, r)
			return
		}
		if r.URL.Path == "/api/enter" && r.Method == http.MethodPost {
			var q struct{ Ticket string }
			if json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&q) != nil || !w.take(w.once, q.Ticket, true) {
				say(rw, http.StatusUnauthorized, errors.New("쓴 표이거나 시간이 지났습니다. drc ui를 다시 치세요"))
				return
			}
			t, d := token()
			w.mu.Lock()
			w.in[d] = time.Now().Add(sessionLife)
			w.mu.Unlock()
			answer(rw, map[string]string{"key": t})
			return
		}
		if !w.take(w.in, r.Header.Get("X-DRC-Key"), false) {
			say(rw, http.StatusUnauthorized, errors.New("이 화면은 끝났습니다. 터미널에서 drc ui를 다시 치세요"))
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/own/") {
			say(rw, http.StatusForbidden, errors.New("화면에서는 할 수 없습니다"))
			return
		}
		api.ServeHTTP(rw, r)
	})
}

func answer(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

func say(w http.ResponseWriter, status int, err error) {
	text, detail := explain(err)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": text, "detail": detail})
}

// State 는 화면이 그리는 모든 것이다. 비밀은 들어 있지 않다.
type State struct {
	Version  string              `json:"version"`
	Now      time.Time           `json:"now"`
	Target   core.Target         `json:"target"`
	Verdict  core.Verdict        `json:"verdict"`
	Jobs     []Job               `json:"jobs"`
	Done     []Job               `json:"done"`
	Runs     []core.Run          `json:"runs"`
	Drills   []core.Drill        `json:"drills"`
	Checks   []core.Check        `json:"checks"`
	Suggest  map[string][]string `json:"suggest"` // 늘 바뀌는 파일의 후보. 저절로 정하지 않는다
	Next     map[string]string   `json:"next"`
	SameDisk map[string]string   `json:"same_disk"`
	Free     map[string]int64    `json:"free"`
	Home     string              `json:"home"`
	Broken   bool                `json:"broken,omitempty"`   // 기록장이 깨져 새로 시작해야 한다
	Exercise *core.Exercise      `json:"exercise,omitempty"` // 하고 있는 훈련
	Opened   bool                `json:"opened,omitempty"`   // 종이의 값을 아직 갖고 있다. 노아가 꺼졌다 켜지면 다시 쳐야 한다
	Approve  string              `json:"approve,omitempty"`  // 승인하면 묶일 해시
}

func tail[T any](s []T, n int) []T { return slices.Clone(s[max(0, len(s)-n):]) }

func (a *App) State() State {
	t := a.Target()
	s := State{Version: Version, Now: a.now().UTC(), Target: t, Verdict: a.Verdict(), Jobs: []Job{}, Done: []Job{}, Runs: []core.Run{}, Drills: []core.Drill{}, Checks: []core.Check{},
		Suggest: map[string][]string{}, Next: map[string]string{}, SameDisk: map[string]string{}, Free: map[string]int64{}}
	if s.Exercise, s.Opened = a.Exercise(); s.Exercise != nil {
		s.Approve = s.Exercise.Hash()
	}
	a.mu.Lock()
	s.Broken = a.broken()
	a.mu.Unlock()
	s.Home, _ = os.UserHomeDir()
	by := map[string][]core.Run{}
	for _, e := range a.Evidence() {
		switch {
		case e.Run != nil:
			s.Runs = append(s.Runs, *e.Run)
			if e.Run.Job == "backup" {
				by[e.Run.Item] = append(by[e.Run.Item], *e.Run)
			}
		case e.Drill != nil:
			s.Drills = append(s.Drills, *e.Drill)
		case e.Check != nil:
			s.Checks = append(s.Checks, *e.Check)
		}
	}
	for _, it := range t.Items {
		if c := manifest.Candidates(tail(by[it.ID], 10), it.Scope); len(c) > 0 {
			s.Suggest[it.ID] = c
		}
		last := time.Time{}
		if rs := by[it.ID]; len(rs) > 0 {
			last = rs[len(rs)-1].Start
		}
		if n := it.Schedule.NextFull(last); !last.IsZero() && n.Year() < 9999 {
			s.Next[it.ID] = n.UTC().Format(time.RFC3339)
		}
		for _, o := range t.Stores {
			p := it.Scope.Path
			if it.DB != nil {
				p = it.DB.DataDir
			}
			if o.Kind == "folder" && p != "" && a.plat.SameDisk(p, o.Path) == "yes" {
				s.SameDisk[o.ID] = "yes"
			}
		}
	}
	for _, o := range t.Stores {
		if o.Kind == "folder" {
			if n, err := a.plat.FreeBytes(o.Path); err == nil {
				s.Free[o.ID] = n
			}
		}
	}
	s.Runs, s.Drills, s.Checks = tail(s.Runs, 200), tail(s.Drills, 60), tail(s.Checks, 100)
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, j := range a.jobs {
		s.Jobs = append(s.Jobs, *j)
	}
	for _, j := range tail(a.done, 10) {
		s.Done = append(s.Done, *j)
	}
	return s
}

// Dirs 는 폴더 고르기에 쓴다. 폴더의 이름만 준다.
func Dirs(p string) (at string, out []string, err error) {
	if p == "" {
		if p, err = os.UserHomeDir(); err != nil {
			return
		}
	}
	if !filepath.IsAbs(p) {
		return "", nil, errors.New("전체 경로(/로 시작하는 경로)를 적어 주세요")
	}
	at = filepath.Clean(p)
	ents, err := os.ReadDir(at)
	if err != nil {
		return at, nil, errors.New("이 폴더를 열 수 없습니다")
	}
	out = []string{}
	for _, e := range ents {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") && len(out) < 1000 {
			out = append(out, e.Name())
		}
	}
	return
}

type handler func(r *http.Request) (any, error)

// api 는 화면과 명령이 함께 쓰는 부탁의 목록이다. 여기에 없는 일은 시킬 수 없다.
func (a *App) api() http.Handler {
	m := http.NewServeMux()
	on := func(pattern string, h handler) {
		m.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, maxBody)
			v, err := h(r)
			if err != nil {
				say(w, http.StatusBadRequest, err)
				return
			}
			answer(w, v)
		})
	}
	ok := map[string]bool{"ok": true}
	body := func(r *http.Request, into any) error {
		d := json.NewDecoder(r.Body)
		d.DisallowUnknownFields()
		if d.Decode(into) != nil {
			return errors.New("부탁의 모양이 맞지 않습니다")
		}
		return nil
	}
	job := func(j *Job) (any, error) { return map[string]string{"job": j.ID}, nil }

	on("GET /api/state", func(*http.Request) (any, error) { return a.State(), nil })
	on("GET /api/dirs", func(r *http.Request) (any, error) {
		at, l, err := Dirs(r.URL.Query().Get("path"))
		return map[string]any{"at": at, "up": filepath.Dir(at), "dirs": l}, err
	})
	on("POST /api/setup", func(r *http.Request) (any, error) { // 처음 시작: 무엇을, 어디에
		var q struct{ Folder, Store string }
		if err := body(r, &q); err != nil {
			return nil, err
		}
		src, err := a.AddFolder(q.Folder, "")
		if err != nil {
			return nil, err
		}
		if _, err := a.AddOffice(r.Context(), q.Store); err != nil {
			_ = a.RemoveItem(src)
			return nil, err
		}
		return job(a.Backup(src))
	})
	on("POST /api/folder", func(r *http.Request) (any, error) {
		var q struct{ Path, Name string }
		if err := body(r, &q); err != nil {
			return nil, err
		}
		id, err := a.AddFolder(q.Path, q.Name)
		return map[string]string{"id": id}, err
	})
	on("POST /api/office", func(r *http.Request) (any, error) {
		var q struct{ Path string }
		if err := body(r, &q); err != nil {
			return nil, err
		}
		id, err := a.AddOffice(r.Context(), q.Path)
		return map[string]string{"id": id}, err
	})
	on("POST /api/office/move", func(r *http.Request) (any, error) {
		var q struct{ Path string }
		if err := body(r, &q); err != nil {
			return nil, err
		}
		id, note, err := a.MoveOffice(r.Context(), q.Path)
		return map[string]string{"id": id, "note": note}, err
	})
	type farq struct {
		Endpoint, Bucket, Prefix, Region string
		Insecure                         bool
		KBps                             int64
		Up, Read, Lock, Clean            KeyPair
	}
	on("POST /api/far", func(r *http.Request) (any, error) { // 실제로 올리고 지워 보느라 몇 초 걸린다
		var q farq
		if err := body(r, &q); err != nil {
			return nil, err
		}
		id, v, err := a.SetFar(r.Context(), FarSpec{Endpoint: q.Endpoint, Bucket: q.Bucket, Prefix: q.Prefix, Region: q.Region, Insecure: q.Insecure, UploadKBps: q.KBps, Up: q.Up, Read: q.Read, Lock: q.Lock, Clean: q.Clean})
		return map[string]any{"id": id, "check": v}, err
	})
	on("POST /api/far/remove", func(*http.Request) (any, error) { return ok, a.RemoveFar() })
	on("GET /api/far/policy", func(r *http.Request) (any, error) {
		return a.Policies(r.URL.Query().Get("bucket"), r.URL.Query().Get("prefix"))
	})
	on("GET /api/far/estimate", func(r *http.Request) (any, error) {
		m, err1 := strconv.ParseFloat(r.URL.Query().Get("mbps"), 64)
		p, err2 := strconv.ParseFloat(r.URL.Query().Get("price"), 64)
		if errors.Join(err1, err2) != nil {
			return nil, errors.New("회선 속도와 요금을 숫자로 넣으세요")
		}
		return a.EstimateFar(m, p)
	})
	farJob := func(f func(string) *Job) func(*http.Request) (any, error) {
		return func(*http.Request) (any, error) {
			s, yes := a.Far()
			if !yes {
				return nil, errors.New("다른 장소를 아직 정하지 않았습니다")
			}
			return job(f(s.ID))
		}
	}
	on("POST /api/far/copy", farJob(a.Copy)) // 이름을 이어 붙여 만들지 않는다. Windows의 시험이 이 글에서 부탁의 목록을 읽는다
	on("POST /api/far/locks", farJob(a.KeepLocks))
	on("POST /api/far/check", farJob(a.FitAgain))
	on("POST /api/records/reset", func(*http.Request) (any, error) {
		at, err := a.ResetRecords()
		return map[string]string{"moved": at}, err
	})
	on("POST /api/item", func(r *http.Request) (any, error) {
		var q struct {
			ID, Name string
			Scope    core.Scope
			Goal     core.Goal
			Schedule core.Schedule
		}
		if err := body(r, &q); err != nil {
			return nil, err
		}
		return ok, a.SetItem(q.ID, q.Name, q.Scope, q.Goal, q.Schedule)
	})
	on("POST /api/item/remove", func(r *http.Request) (any, error) {
		var q struct{ ID string }
		if err := body(r, &q); err != nil {
			return nil, err
		}
		return ok, a.RemoveItem(q.ID)
	})
	type pick struct {
		Item, Store, Snapshot, Sub, Parent string
		At                                 time.Time // 되살리기: DB를 이 시각까지. 되살려 보기: 다른 장소를 이 시각의 모습으로
	}
	type dbq struct {
		Host, User, Password, Name string
		Port                       int
		Bin, Tool, Kind            string // Kind를 안 적으면 postgres
	}
	on("GET /api/db/account", func(r *http.Request) (any, error) { // 관리자가 한 번 칠 명령. 비밀번호는 사람이 정해 넣는다
		if k := r.URL.Query().Get("kind"); k == "mariadb" || k == "mysql" {
			return map[string]string{"sql": mysrc.Account(k, "여기에-긴-비밀번호")}, nil
		}
		return map[string]string{"sql": pgsrc.Account("여기에-긴-비밀번호", 10)}, nil
	})
	on("POST /api/db/check", func(r *http.Request) (any, error) { // 아무것도 바꾸지 않는다
		var q dbq
		if err := body(r, &q); err != nil {
			return nil, err
		}
		return a.CheckDB(r.Context(), cmp.Or(q.Kind, "postgres"), core.DBConn{Host: q.Host, Port: q.Port, User: q.User, BinDir: q.Bin, ToolDir: q.Tool}, q.Password)
	})
	on("POST /api/db/change", func(r *http.Request) (any, error) {
		var q struct{ Item, User, Password, Bin, Tool string }
		if err := body(r, &q); err != nil {
			return nil, err
		}
		return a.ChangeDB(r.Context(), q.Item, q.User, q.Password, q.Bin, q.Tool)
	})
	on("POST /api/db", func(r *http.Request) (any, error) {
		var q dbq
		if err := body(r, &q); err != nil {
			return nil, err
		}
		id, c, err := a.AddDB(r.Context(), cmp.Or(q.Kind, "postgres"), core.DBConn{Host: q.Host, Port: q.Port, User: q.User, BinDir: q.Bin, ToolDir: q.Tool}, q.Password, q.Name)
		return map[string]any{"id": id, "check": c}, err
	})
	on("POST /api/backup", func(r *http.Request) (any, error) {
		var q pick
		if err := body(r, &q); err != nil {
			return nil, err
		}
		if _, err := a.item(q.Item); err != nil {
			return nil, err
		}
		return job(a.Backup(q.Item))
	})
	on("POST /api/drill", func(r *http.Request) (any, error) {
		var q pick
		if err := body(r, &q); err != nil {
			return nil, err
		}
		s, err := a.store(q.Store)
		if err != nil {
			return nil, err
		}
		if _, err := a.item(q.Item); err != nil {
			return nil, err
		}
		if !q.At.IsZero() && s.Place != core.PlaceFar {
			return nil, errors.New("지난 시각의 모습으로 여는 것은 다른 장소에서만 됩니다")
		}
		return job(a.DrillAt(q.Item, s.ID, q.Snapshot, q.At))
	})
	on("POST /api/restore", func(r *http.Request) (any, error) {
		var q pick
		if err := body(r, &q); err != nil {
			return nil, err
		}
		return job(a.RestoreAt(q.Item, q.Store, q.Snapshot, q.Sub, q.Parent, q.At))
	})
	on("POST /api/read", func(r *http.Request) (any, error) {
		var q pick
		if err := body(r, &q); err != nil {
			return nil, err
		}
		s, err := a.store(q.Store)
		if err != nil {
			return nil, err
		}
		return job(a.ReadPart(s.ID))
	})
	on("GET /api/wait", func(r *http.Request) (any, error) {
		c, cancel := context.WithTimeout(r.Context(), 25*time.Second)
		defer cancel()
		return a.Wait(c, r.URL.Query().Get("job"))
	})
	on("POST /api/cancel", func(r *http.Request) (any, error) {
		var q struct{ Job string }
		if err := body(r, &q); err != nil {
			return nil, err
		}
		return ok, a.Cancel(q.Job)
	})
	on("GET /api/copies", func(r *http.Request) (any, error) {
		q := r.URL.Query()
		l, err := a.Copies(r.Context(), q.Get("item"), q.Get("store"))
		if l == nil {
			l = []Copy{}
		}
		return l, err
	})
	on("GET /api/files", func(r *http.Request) (any, error) {
		q := r.URL.Query()
		l, more, err := a.Files(r.Context(), q.Get("item"), q.Get("store"), q.Get("snapshot"), q.Get("dir"))
		if l == nil {
			l = []File{}
		}
		return map[string]any{"files": l, "more": more}, err
	})
	on("POST /api/ack", func(r *http.Request) (any, error) {
		var q struct{ Run, Reason string }
		if err := body(r, &q); err != nil {
			return nil, err
		}
		return ok, a.Ack(q.Run, q.Reason)
	})
	on("POST /api/paper", func(r *http.Request) (any, error) {
		html, p, err := a.MakePaper("")
		if err != nil {
			return nil, err
		}
		return map[string]string{"html": html, "id": p.ID}, nil
	})
	on("POST /api/paper/ask", func(*http.Request) (any, error) { return a.AskPaper() })
	on("POST /api/paper/confirm", func(r *http.Request) (any, error) {
		var q struct{ First, Second, ID string }
		if err := body(r, &q); err != nil {
			return nil, err
		}
		return ok, a.ConfirmPaper(q.First, q.Second, q.ID)
	})
	on("POST /api/paper/open", func(r *http.Request) (any, error) {
		var q struct{ ID, Password, Access, Secret string }
		if err := body(r, &q); err != nil {
			return nil, err
		}
		n, err := a.OpenByPaper(r.Context(), q.ID, q.Password, q.Access, q.Secret)
		return map[string]int{"copies": n}, err
	})
	on("GET /api/plan", func(*http.Request) (any, error) {
		p, lacks := a.Plan()
		return map[string]any{"plan": p, "lacks": lacks, "basic": core.DefaultPlan(a.Target())}, nil
	})
	on("POST /api/plan", func(r *http.Request) (any, error) {
		var q struct{ Steps []core.Step }
		if err := body(r, &q); err != nil {
			return nil, err
		}
		return ok, a.SetPlan(core.Plan{Steps: q.Steps})
	})
	on("GET /api/exercises", func(*http.Request) (any, error) { return a.Exercises(), nil })
	on("GET /api/exercise/report", func(r *http.Request) (any, error) {
		html, csv, err := a.Report(r.URL.Query().Get("id"))
		return map[string]string{"html": html, "csv": csv}, err
	})
	on("POST /api/exercise/start", func(r *http.Request) (any, error) {
		var q struct {
			Real  bool
			Since time.Time
		}
		if err := body(r, &q); err != nil {
			return nil, err
		}
		e, err := a.StartExercise(q.Real, q.Since)
		return map[string]string{"id": e.ID}, err
	})
	on("POST /api/exercise/open", func(r *http.Request) (any, error) {
		var q struct{ ID, Password, Access, Secret string }
		if err := body(r, &q); err != nil {
			return nil, err
		}
		return ok, a.OpenExercise(r.Context(), q.ID, q.Password, q.Access, q.Secret)
	})
	on("POST /api/exercise/choose", func(r *http.Request) (any, error) {
		var q struct {
			At, DBAt time.Time
			Into     string
		}
		if err := body(r, &q); err != nil {
			return nil, err
		}
		h, err := a.ChooseExercise(core.Choice{At: q.At, DBAt: q.DBAt, Into: q.Into})
		return map[string]string{"hash": h}, err
	})
	on("POST /api/exercise/approve", func(r *http.Request) (any, error) {
		var q struct{ Hash string }
		if err := body(r, &q); err != nil {
			return nil, err
		}
		return ok, a.ApproveExercise(q.Hash)
	})
	on("POST /api/exercise/step", func(r *http.Request) (any, error) {
		var q struct{ Step, Do, Note string }
		if err := body(r, &q); err != nil {
			return nil, err
		}
		return ok, a.StepExercise(q.Step, q.Do, q.Note)
	})
	on("POST /api/exercise/stop", func(r *http.Request) (any, error) {
		var q struct{ Note string }
		if err := body(r, &q); err != nil {
			return nil, err
		}
		return ok, a.StopExercise(q.Note)
	})
	on("POST /api/own/ticket", func(*http.Request) (any, error) { // 유닉스 소켓으로만 된다
		a.mu.Lock()
		w := a.web
		a.mu.Unlock()
		if w == nil {
			return nil, errors.New("화면이 켜져 있지 않습니다")
		}
		t, d := token()
		w.mu.Lock()
		defer w.mu.Unlock()
		w.once[d] = time.Now().Add(ticketLife)
		return map[string]string{"url": "http://" + w.addr + "/#enter=" + t}, nil
	})
	on("POST /api/own/stop", func(*http.Request) (any, error) {
		select {
		case a.quit <- struct{}{}:
		default:
		}
		return ok, nil
	})
	return m
}
