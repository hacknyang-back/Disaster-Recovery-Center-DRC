package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform/windows"
)

// Windows의 서비스는 화면을 연 사람보다 힘이 세다. 그래서 공통의 부탁 목록(api) 앞에 접수대를 하나 둔다. 접수대는 누가 부탁했는지 알아내고,
// 사람이 고른 자리는 그 사람의 권한으로 먼저 열어 본 다음에만 안으로 넘긴다.

type desk struct {
	a   *App
	api http.Handler
	mu  sync.Mutex
	who map[string]*windows.Caller // 표나 화면 열쇠의 해시 → 그것을 받아 간 사람
}

// through 는 서비스가 그대로 해도 되는 부탁이다: 사람이 고른 자리나 프로그램이 들어 있지 않다. 여기에도 없고 serve가 따로 다루지도 않는 부탁은 거절한다.
// 공통에 새 부탁이 생기면 TestDeskKnowsEveryRoute가 떨어진다. 그때 사람이 보고 정한다. 0.2의 /api/db는 부탁한 사람이 적은 폴더의 프로그램을
// 켜는데, 그대로 넘기면 일반 사용자의 프로그램이 시스템 권한으로 돈다.
var through = []string{"POST /api/records/reset", "POST /api/item/remove", "POST /api/backup", "POST /api/drill", "POST /api/read", "GET /api/wait", "POST /api/cancel",
	"GET /api/copies", "GET /api/files", "POST /api/ack", "POST /api/paper/ask", "POST /api/paper/confirm", "POST /api/paper/open", "POST /api/own/stop"}

// 원격 설정과 전송은 통로 또는 화면에서 확인한 사용자만 부탁한다.
var farRoutes = []string{"POST /api/far", "POST /api/far/remove", "GET /api/far/policy", "GET /api/far/estimate", "POST /api/far/copy", "POST /api/far/locks", "POST /api/far/check"}

// noExercise 는 재해 훈련의 부탁이다(0.5). 훈련은 다른 장소의 사본으로 하고, 진짜 재해면 고른 폴더에 되살린다. 다른 장소를 열 때 함께 본다.
var noExercise = []string{"GET /api/plan", "POST /api/plan", "GET /api/exercises", "GET /api/exercise/report", "POST /api/exercise/start", "POST /api/exercise/open", "POST /api/exercise/choose",
	"POST /api/exercise/approve", "POST /api/exercise/step", "POST /api/exercise/stop"}

// noDB 는 알지만 Windows에서는 아직 하지 않는 부탁이다.
var noDB = []string{"GET /api/db/account", "POST /api/db/check", "POST /api/db/change", "POST /api/db"}

type connKey struct{}
type callerKey struct{}

// ServeWindows 는 통로와 화면의 문을 연다. ui가 거짓이면 통로만 연다. 문을 여는 순서는 공통의 것이고, 접수대만 그 앞에 세운다.
func (a *App) ServeWindows(ctx context.Context, ui bool) error {
	d := &desk{a: a, who: map[string]*windows.Caller{}}
	return a.serve(ctx, ui, porch{
		conn:   func(ctx context.Context, c net.Conn) context.Context { return context.WithValue(ctx, connKey{}, c) },
		inside: func(api http.Handler) http.Handler { d.api = api; return d },
		pipe:   func(http.Handler) http.Handler { return d.fromPipe() },
		web:    d.fromWeb,
	})
}

// kept 는 답을 바로 보내지 않고 들고 있는다.
type kept struct {
	h    http.Header
	code int
	b    bytes.Buffer
}

func (k *kept) Header() http.Header { return k.h }
func (k *kept) WriteHeader(c int) {
	if k.code == 0 {
		k.code = c
	}
}
func (k *kept) Write(b []byte) (int, error) { k.WriteHeader(http.StatusOK); return k.b.Write(b) }

func keep(h http.Handler, r *http.Request) *kept {
	k := &kept{h: http.Header{}}
	h.ServeHTTP(k, r)
	k.WriteHeader(http.StatusOK)
	return k
}

func (k *kept) send(w http.ResponseWriter) {
	for n, v := range k.h {
		w.Header()[n] = v
	}
	w.Header().Del("Content-Length")
	w.WriteHeader(k.code)
	_, _ = w.Write(k.b.Bytes())
}

func (d *desk) remember(key string, c *windows.Caller) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.who) > 1000 { // 표를 끝없이 받아 가도 쌓이지 않는다. 잊힌 화면은 다시 열면 된다
		clear(d.who)
	}
	d.who[digest(key)] = c
}

func (d *desk) recall(key string) *windows.Caller {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.who[digest(key)]
}

// fromPipe 는 통로로 온 부탁이다. 누구인지는 Windows가 알려 준다.
func (d *desk) fromPipe() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, _ := r.Context().Value(connKey{}).(net.Conn)
		who, err := windows.CallerOf(c)
		if err != nil {
			say(w, http.StatusForbidden, err)
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), callerKey{}, who))
		switch r.Method + " " + r.URL.Path {
		case "POST /api/own/ticket":
			d.a.freshen(who)
			k := keep(d.api, r)
			var v struct{ URL string }
			if json.Unmarshal(k.b.Bytes(), &v) == nil {
				if _, t, ok := strings.Cut(v.URL, "#enter="); ok {
					d.remember(t, who)
				}
			}
			k.send(w)
		case "POST /api/own/stop":
			if windows.IsSystem() && !who.Admin {
				say(w, http.StatusForbidden, errors.New("서비스는 Windows의 \"서비스\"에서 관리자가 끕니다"))
				return
			}
			d.ServeHTTP(w, r)
		case "POST /api/own/share":
			d.share(w, r)
		default:
			d.ServeHTTP(w, r)
		}
	})
}

// fromWeb 은 화면에서 온 부탁이다. 표를 받아 간 사람이 곧 이 화면의 사람이다.
func (d *desk) fromWeb(in http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/enter" && r.Method == http.MethodPost {
			b, err := io.ReadAll(io.LimitReader(r.Body, 4096))
			if err != nil {
				say(w, http.StatusBadRequest, errors.New("부탁의 모양이 맞지 않습니다"))
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(b))
			k := keep(in, r)
			var q struct{ Ticket string }
			var v struct{ Key string }
			if k.code == http.StatusOK && json.Unmarshal(b, &q) == nil && json.Unmarshal(k.b.Bytes(), &v) == nil && v.Key != "" {
				d.remember(v.Key, d.recall(q.Ticket))
			}
			inWindowsWords(k)
			k.send(w)
			return
		}
		if c := d.recall(r.Header.Get("X-DRC-Key")); c != nil {
			r = r.WithContext(context.WithValue(r.Context(), callerKey{}, c))
		}
		if r.URL.Path == "/app.js" { // 화면의 글 가운데 리눅스에서만 맞는 말을 바꾼다
			r.Header.Del("Range")
			k := keep(in, r)
			inWindowsScript(k)
			k.send(w)
			return
		}
		in.ServeHTTP(w, r)
	})
}

// 화면 코드에만 적용한다. 파일 이름이나 오류 문구를 담은 JSON에는 넣지 않는다.
var scriptChanges = [][2]string{
	{`out.replaceChildren(...n);`, `out.replaceChildren(...n); if (page === 'stores') for (const b of shell.main.querySelectorAll('.drc-progress-box')) b.replaceChildren(progress() || '');`},
	{`old ? old.endpoint : CLOUD.aws[1]`, `old ? (old.insecure ? 'http://' : '') + old.endpoint : CLOUD.aws[1]`}, // 열쇠를 바꿀 때 시험 서버의 연결 방식도 유지한다
	{`if (!state.jobs.length) return null;`, `if (!state.jobs.length) {
    const far = page === 'stores' && state.target.stores.find(s => s.place === 'far');
    const last = far && [...state.done].reverse().find(j => j.kind === 'copy' && j.store === far.id);
    if (!last?.error || out.textContent.includes(plain(last.error))) return null;
    return HN.result({ status: 'failed', title: '마지막 원격 복사', reason: plain(last.error) });
  }`},
}

func inWindowsScript(k *kept) {
	inWindowsWords(k)
	replaceWords(k, scriptChanges)
}

// words 는 공통의 글 가운데 Windows에서는 거짓 안내가 되는 것이다. 공통이 바뀌어 없어지면 TestWindowsWords가 떨어진다.
var words = [][2]string{
	{`dbPanel(), panel('폴더 더하기'`, `panel('폴더 더하기'`},                                // PostgreSQL은 아직이다. 안 되는 단추를 보이지 않는다
	{`, { id: 'exercise', label: '재해 훈련', icon: 'list', href: '#/exercise' }`, ``}, // 눌러도 되지 않는 자리를 보이지 않는다
	{`예: /home/me/문서`, `예: C:\\회사\\문서`},
	{`예: /srv/shop/uploads`, `예: D:\\거래처`},
	{`예: /media/me/외장디스크/노아`, `예: E:\\노아`},
	{`예: /media/me/새디스크/노아`, `예: F:\\노아`},
	{`이름의 글자가 깨져 있어 그대로 되살릴 수 없는 파일`, `이름을 Windows가 다르게 읽어(CON, 끝의 점, 크기만 다른 같은 이름) 담지 않은 것`},
	{`소켓이나 장치라 백업할 내용이 없는 파일`, `다른 곳을 가리키는 링크나 정션이라 담지 않은 것`},
	{`시험 칸이 운영 자료와 떨어져 있었는지 확인하지 못했습니다`, `시험 칸이 운영 자료와 떨어져 있었는지 확인하지 못했습니다. 지키는 폴더나 보관하는 곳이 exFAT나 FAT32 디스크에 있으면 늘 그렇습니다(그 디스크에는 권한이 없습니다). NTFS 디스크를 쓰세요`},
	{`특수 파일`, `링크나 정션`},
	{`이름의 글자가 깨짐`, `담지 않은 이름`},
	{`터미널에서 drc ui를 치고, 나온 주소로 여세요.`, `시작 메뉴에서 노아를 여세요.`},
	{`이 화면은 끝났습니다. 터미널에서 drc ui를 다시 치세요`, `이 화면은 끝났습니다. 시작 메뉴에서 노아를 다시 여세요`},
	{`쓴 표이거나 시간이 지났습니다. drc ui를 다시 치세요`, `이미 쓴 주소이거나 시간이 지났습니다. 시작 메뉴에서 노아를 다시 여세요`},
	{`전체 경로(/로 시작하는 경로)를 적어 주세요`, `전체 경로(C:\\회사\\문서처럼)를 적어 주세요`},
}

func inWindowsWords(k *kept) { replaceWords(k, words) }

func replaceWords(k *kept, changes [][2]string) {
	b := k.b.Bytes()
	for _, w := range changes {
		b = bytes.ReplaceAll(b, []byte(w[0]), []byte(w[1]))
	}
	k.b = *bytes.NewBuffer(b)
}

func decode(r *http.Request, into any) error {
	d := json.NewDecoder(io.LimitReader(r.Body, maxBody))
	d.DisallowUnknownFields()
	if d.Decode(into) != nil {
		return errors.New("부탁의 모양이 맞지 않습니다")
	}
	return nil
}

func (d *desk) pass(r *http.Request, body any) *kept {
	b, _ := json.Marshal(body)
	r = r.Clone(r.Context())
	r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(b)), int64(len(b))
	return keep(d.api, r)
}

func (d *desk) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	k, err := d.serve(r)
	switch {
	case err != nil:
		k = keep(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { say(w, http.StatusBadRequest, err) }), r)
	case k == nil:
		k = keep(d.api, r)
	}
	if k.code >= 400 || r.URL.Path == "/api/state" || r.URL.Path == "/api/wait" {
		inWindowsWords(k)
	}
	k.send(w)
}

func (d *desk) serve(r *http.Request) (*kept, error) {
	who, _ := r.Context().Value(callerKey{}).(*windows.Caller)
	give := func(v any) (*kept, error) {
		return keep(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { answer(w, v) }), r), nil
	}
	route := r.Method + " " + r.URL.Path
	if who == nil && (route == "POST /api/windows/load" || slices.Contains(farRoutes, route) || slices.Contains([]string{"GET /api/state", "GET /api/dirs", "POST /api/folder", "POST /api/setup", "POST /api/office", "POST /api/office/move", "POST /api/restore", "POST /api/item"}, route)) {
		return nil, errors.New("누가 부탁했는지 알 수 없습니다. 시작 메뉴에서 노아를 다시 여세요")
	}
	switch route {
	case "POST /api/windows/load":
		var q struct{ Action string }
		if err := decode(r, &q); err != nil {
			return nil, err
		}
		v, err := d.a.setLoad(q.Action)
		if err != nil {
			return nil, err
		}
		return give(v)
	case "GET /api/state":
		s := d.a.State()
		s.Home = who.Home() // 서비스 계정의 폴더가 아니라 화면을 연 사람의 폴더다
		return give(struct {
			State
			Load       loadStatus               `json:"load"`
			Protection map[string]*folderStatus `json:"protection"`
		}{s, d.a.windowsLoad(), d.a.coverageOf(s)})
	case "GET /api/dirs":
		v, err := dirsFor(who, r.URL.Query().Get("path"))
		if err != nil {
			return nil, err
		}
		return give(v)
	case "POST /api/folder":
		var q struct{ Path, Name string }
		if err := decode(r, &q); err != nil {
			return nil, err
		}
		at, err := d.readable(who, q.Path)
		if err != nil {
			return nil, err
		}
		if err := d.a.enter(at, who); err != nil {
			return nil, err
		}
		if share := windows.ShareOf(at); q.Name == "" && share != "" && strings.EqualFold(share, strings.TrimRight(at, `\`)) { // 맨 위에는 폴더 이름이 없어서 이름이 "\"가 된다
			q.Name = filepath.Base(strings.TrimLeft(share, `\`))
		}
		q.Path = at
		return d.pass(r, q), nil
	case "POST /api/setup":
		var q struct{ Folder, Store string }
		if err := decode(r, &q); err != nil {
			return nil, err
		}
		at, err := d.readable(who, q.Folder)
		if err != nil {
			return nil, err
		}
		if err := d.a.enter(at, who); err != nil {
			return nil, err
		}
		q.Folder = at
		return d.store(r, who, &q.Store, func() any { return q })
	case "POST /api/office", "POST /api/office/move":
		var q struct{ Path string }
		if err := decode(r, &q); err != nil {
			return nil, err
		}
		return d.store(r, who, &q.Path, func() any { return q })
	case "POST /api/restore":
		var q struct {
			Item, Store, Snapshot, Sub, Parent string
			At                                 time.Time
		}
		if err := decode(r, &q); err != nil {
			return nil, err
		}
		if !q.At.IsZero() {
			return nil, errNoDB
		}
		if q.Parent == "" {
			q.Parent = who.Home()
		}
		if windows.ShareOf(filepath.Clean(q.Parent)) != "" { // 되살리는 엔진은 울타리 안에서 돌고, 울타리는 공유 폴더에 들어가지 못한다. 시작해 놓고 실패하지 않는다
			return nil, errors.New("공유 폴더에는 바로 되살리지 못합니다. 이 PC나 외장 디스크의 폴더를 고르세요. 되살린 다음 옮기면 됩니다")
		}
		g, err := who.Writable(q.Parent)
		if err != nil {
			return nil, err
		}
		if q.Parent = g.Path; windows.ShareOf(q.Parent) != "" {
			_ = g.Close()
			return nil, errors.New("이 폴더는 공유 폴더를 가리킵니다. 이 PC나 외장 디스크의 폴더를 고르세요")
		}
		if ok, err := windows.HasRights(g.Path); err != nil {
			_ = g.Close()
			return nil, err
		} else if ok {
			in, err := d.a.nest(g)
			if err != nil {
				_ = g.Close()
				return nil, err
			}
			q.Parent = in.Path
		}
		j := d.a.Restore(q.Item, q.Store, q.Snapshot, q.Sub, q.Parent)
		go func() { // 되살리기가 끝날 때까지 쥐고 있는다. 그사이 다른 곳을 가리키는 링크로 바꿔칠 수 없다
			defer g.Close()
			defer leaveNest(q.Parent)
			_, _ = d.a.Wait(context.Background(), j.ID)
		}()
		return give(map[string]string{"job": j.ID})
	case "POST /api/paper":
		html, id, err := d.a.MakePaperWindows()
		if err != nil {
			return nil, err
		}
		return give(map[string]string{"html": html, "id": id})
	case "POST /api/item":
		b, err := io.ReadAll(io.LimitReader(r.Body, maxBody))
		if err != nil {
			return nil, err
		}
		r.Body = io.NopCloser(bytes.NewReader(b))
		return nil, d.a.rulesStay(b, who)
	}
	switch {
	case slices.Contains(through, route):
		return nil, nil
	case slices.Contains(noDB, route):
		return nil, errNoDB
	case slices.Contains(farRoutes, route):
		return nil, nil
	case slices.Contains(noExercise, route):
		return nil, ErrNoExercise
	}
	return nil, errors.New("Windows의 노아가 모르는 부탁입니다")
}

// ErrNoExercise 는 재해 훈련의 부탁에 하는 답이다.
var ErrNoExercise = errors.New("재해 훈련은 Windows에서 아직 하지 않습니다. 되살려 보기와 복구 종이의 확인은 됩니다")

var errNoDB = errors.New("DB를 지키는 일은 Windows에서 아직 하지 않습니다. 리눅스의 노아를 쓰세요")

// readable 은 지킬 폴더로 고른 곳을 그 사람이 열어 볼 수 있는지다. 공유 폴더는 그 사람이 맡긴 계정으로 본다.
func (d *desk) readable(who *windows.Caller, p string) (string, error) {
	if windows.ShareOf(filepath.Clean(p)) == "" || !windows.IsSystem() {
		return who.Readable(p)
	}
	if err := d.a.joinSource(p); err != nil {
		return "", err
	}
	if err := d.a.lentBy(p, who.SID, who.Admin); err != nil {
		return "", err
	}
	return windows.ShareReadable(p)
}

// store 는 보관할 곳을 정하는 부탁이다.
func (d *desk) store(r *http.Request, who *windows.Caller, p *string, body func() any) (*kept, error) {
	at := filepath.Clean(*p)
	if *p == "" || filepath.Dir(at) == at {
		return nil, errors.New(`드라이브 맨 위가 아니라 폴더 이름까지 적어 주세요. 노아가 새로 만듭니다. 예: E:\노아`)
	}
	writable := who.Writable
	if windows.ShareOf(at) != "" {
		if err := d.a.joinStore(at); err != nil {
			return nil, err
		}
		if err := d.a.lentBy(at, who.SID, who.Admin); err != nil {
			return nil, err
		}
		if windows.IsSystem() { // 계정을 맡지 않은 공유 폴더는 위에서 이미 거절했다
			writable = windows.ShareWritable
		}
	}
	g, err := writable(filepath.Dir(at))
	if err != nil {
		return nil, err
	}
	defer g.Close()
	at = filepath.Join(g.Path, filepath.Base(at))
	if st, err := os.Lstat(at); err == nil {
		if !st.IsDir() {
			return nil, fmt.Errorf("폴더가 아닙니다: %s", at)
		}
		own, err := writable(at) // 이미 있는 폴더면 그 안에도 쓸 수 있는 사람이어야 한다
		if err != nil {
			return nil, err
		}
		at = own.Path
		_ = own.Close()
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	*p = at
	return d.pass(r, body()), nil // 권한은 이 저장소에 하는 첫 일이 정한다(guardStore)
}

// dirsFor 는 폴더 고르기다. 그 사람이 볼 수 있는 폴더만 나온다. 드라이브 맨 위에서 한 번 더 올라가면 드라이브들이 나온다.
func dirsFor(who *windows.Caller, p string) (map[string]any, error) {
	if q := strings.TrimLeft(p, `/\`); len(q) == 2 && q[1] == ':' {
		p = q + `\`
	}
	if p == "/" {
		return map[string]any{"at": "/", "up": "/", "dirs": windows.Drives()}, nil
	}
	if p == "" {
		p = who.Home()
	}
	var at string
	var l []string
	if err := who.Do(func() (err error) { at, l, err = Dirs(p); return }); err != nil {
		return nil, err
	}
	l = slices.DeleteFunc(l, func(n string) bool { return strings.HasPrefix(n, "$") || n == "System Volume Information" })
	up := filepath.Dir(at)
	if up == at && windows.ShareOf(at) == "" {
		up = "/"
	}
	return map[string]any{"at": at, "up": up, "dirs": l}, nil
}

// 공유 폴더(NAS)의 계정. 서비스는 사람이 Windows에 저장해 둔 계정을 쓸 수 없어서 따로 받아 DPAPI로 잠가 둔다.
type shareKey struct {
	User, Password string
	By             string // 맡긴 사람의 SID
}

// lentBy 는 공유 폴더를 쓰려는 사람이 그 계정을 맡긴 사람인지 본다. 서비스는 맡긴 계정의 권한으로 읽고 쓴다.
// 관리자가 맡긴 센 계정으로, 관리자가 아닌 주인이 자기는 못 보는 폴더를 백업했다가 되살려 볼 수 있으면 안 된다.
func (a *App) lentBy(p, sid string, admin bool) error {
	share := windows.ShareOf(p)
	if share == "" || admin || !windows.IsSystem() {
		return nil
	}
	var k shareKey
	b, err := a.plat.LoadSecret(shareName(share))
	if err == nil {
		err = json.Unmarshal(b, &k)
	}
	if err != nil {
		return errors.New("공유 폴더의 계정을 읽지 못했습니다. drc share로 다시 넣어 주세요")
	}
	if k.By == "" || k.By != sid {
		return errors.New("이 공유 폴더의 계정은 다른 사람이 맡겼습니다. 내 계정을 직접 맡겨 주세요. PowerShell에서 drc share " + share + " 계정이름")
	}
	return nil
}

func shareName(share string) string {
	h := sha256.Sum256([]byte(strings.ToLower(share)))
	return "share." + hex.EncodeToString(h[:12])
}

// joinStore 는 보관하는 곳이 공유 폴더면 맡긴 계정으로 잇는다. joinSource 는 지킬 폴더가 그럴 때다. 못 들어간 곳이 어디인지 바르게 말하려고 나눈다.
func (a *App) joinStore(p string) error  { return a.joinShare(p, engine.ErrUnreachable) }
func (a *App) joinSource(p string) error { return a.joinShare(p, noSource{}) }

// noSource 는 지킬 폴더가 없을 때와 같은 갈래(os.ErrNotExist)다. 보관하는 곳은 멀쩡할 수 있다.
type noSource struct{}

func (noSource) Error() string {
	return "지킬 폴더가 있는 공유 폴더에 들어가지 못했습니다"
}
func (noSource) Is(target error) bool { return target == fs.ErrNotExist }

// because 는 Windows가 말한 까닭을 글로만 붙인다. 꺼진 서버(오류 53)를 Go는 "파일이 없다"로도 여겨서, 오류째로 묶으면
// 보관하는 NAS가 꺼졌을 뿐인데 기록에는 "꼭 있어야 하는 것이 없다"고 남는다.
func because(what, err error) error { return fmt.Errorf("%w\n%v", what, err) }

func (a *App) joinShare(p string, what error) error {
	share := windows.ShareOf(p)
	if share == "" {
		return nil
	}
	b, err := a.plat.LoadSecret(shareName(share))
	if errors.Is(err, fs.ErrNotExist) {
		if windows.IsSystem() { // 계정 없이 열면 시스템의 이름으로 들어간다. 이 PC 자신의 공유 폴더라면 부탁한 사람이 못 보는 것까지 보게 된다
			return errors.New("이 공유 폴더의 계정을 먼저 맡겨 주세요. PowerShell에서 drc share " + share + " 계정이름")
		}
		return nil // 계정 없이도 열리는 공유 폴더일 수 있다. 안 열리면 여는 쪽이 말한다
	}
	var k shareKey
	if err == nil {
		err = json.Unmarshal(b, &k)
	}
	if err != nil {
		return errors.New("공유 폴더의 계정을 읽지 못했습니다. drc share로 다시 넣어 주세요")
	}
	if err := windows.JoinShare(share, k.User, k.Password); err != nil {
		return because(what, err)
	}
	// 공유가 없어졌는데도 Windows는 이었다고 할 때가 있다(전의 연결이 남아 있으면). 맨 위가 정말 있는지 본다. 맨 위만 막고 안쪽을 열어 둔 공유도 있으므로 권한은 묻지 않는다
	if _, err := os.Stat(share + `\`); err != nil && !errors.Is(err, fs.ErrPermission) {
		return because(what, err)
	}
	return nil
}

func (d *desk) share(w http.ResponseWriter, r *http.Request) {
	var q struct{ Share, User, Password string }
	if err := decode(r, &q); err != nil {
		say(w, http.StatusBadRequest, err)
		return
	}
	at := windows.ShareOf(q.Share)
	if at == "" || q.User == "" {
		say(w, http.StatusBadRequest, errors.New(`공유 폴더(\\서버\이름)와 계정 이름을 적어 주세요`))
		return
	}
	who, _ := r.Context().Value(callerKey{}).(*windows.Caller)
	if who == nil {
		say(w, http.StatusBadRequest, errors.New("누가 부탁했는지 알 수 없습니다"))
		return
	}
	windows.LeaveShare(at)
	if err := windows.JoinShare(at, q.User, q.Password); err != nil {
		say(w, http.StatusBadRequest, err)
		return
	}
	b, _ := json.Marshal(shareKey{q.User, q.Password, who.SID})
	if err := d.a.plat.SaveSecret(shareName(at), b); err != nil {
		say(w, http.StatusBadRequest, err)
		return
	}
	answer(w, map[string]bool{"ok": true})
}
