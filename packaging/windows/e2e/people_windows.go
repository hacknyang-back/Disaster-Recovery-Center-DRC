package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"time"
	"unsafe"

	win "golang.org/x/sys/windows"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/app"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform/windows"
)

var (
	advapi    = win.NewLazySystemDLL("advapi32.dll")
	logonUser = advapi.NewProc("LogonUserW")
	wear      = advapi.NewProc("ImpersonateLoggedOnUser")
)

// powershell 은 Windows에 든 PowerShell 5.1이다. 실행기의 7판이 물려준 모듈 자리를 떼지 않으면 기본 명령도 찾지 못한다.
func powershell(args ...string) *exec.Cmd {
	c := exec.Command("powershell", append([]string{"-NoProfile"}, args...)...)
	c.Env = slices.DeleteFunc(os.Environ(), func(s string) bool { return strings.HasPrefix(strings.ToUpper(s), "PSMODULEPATH=") })
	return c
}

// person 은 이 PC의 일반 사용자다. 관리자가 아니다.
type person struct {
	name, pass, sid string
	tok             win.Token
	key, page       string
}

func newPerson(name string) *person {
	var b [12]byte
	_, _ = rand.Read(b[:])
	p := &person{name: name, pass: "Aa1!" + hex.EncodeToString(b[:])}
	// 암호를 명령줄에 적지 않는다
	c := powershell("-Command", "$p = [Console]::In.ReadLine() | ConvertTo-SecureString -AsPlainText -Force; New-LocalUser -Name '"+name+"' -Password $p -PasswordNeverExpires | Out-Null; Add-LocalGroupMember -SID S-1-5-32-545 -Member '"+name+"'")
	c.Stdin = strings.NewReader(p.pass + "\n")
	out, err := c.CombinedOutput()
	need(err, string(out))
	s, _, _, err := win.LookupSID("", name)
	need(err)
	p.sid = s.String()
	u, _ := win.UTF16PtrFromString(name)
	dot, _ := win.UTF16PtrFromString(".")
	pw, _ := win.UTF16PtrFromString(p.pass)
	if r, _, err := logonUser.Call(uintptr(unsafe.Pointer(u)), uintptr(unsafe.Pointer(dot)), uintptr(unsafe.Pointer(pw)), 2, 0, uintptr(unsafe.Pointer(&p.tok))); r == 0 {
		need(err, "로그인")
	}
	return p
}

// do 는 이 사람의 권한으로 한다.
func (p *person) do(f func() error) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if r, _, err := wear.Call(uintptr(p.tok)); r == 0 {
		return err
	}
	defer func() { need(win.RevertToSelf()) }()
	return f()
}

const stateDir = `C:\ProgramData\Noah`

func (p *person) pipe() *http.Client {
	return &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (c net.Conn, err error) {
		err = errors.Join(p.do(func() error { c, err = windows.Windows{}.DialLocal(ctx, stateDir); return err }))
		return
	}}}
}

func ask(c *http.Client, key, method, at string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	q, err := http.NewRequest(method, at, body)
	if err != nil {
		return err
	}
	q.Header.Set("X-DRC-Key", key)
	r, err := c.Do(q)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		var e struct{ Error, Detail string }
		_ = json.NewDecoder(r.Body).Decode(&e)
		return fmt.Errorf("%d %s | %s", r.StatusCode, e.Error, e.Detail)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(r.Body).Decode(out)
}

// enter 는 시작 메뉴의 "노아"가 하는 일이다: 통로로 표를 받아 화면에 들어간다.
func (p *person) enter() error {
	var err error
	for range 150 {
		var u struct{ URL string }
		if err = ask(p.pipe(), "", "POST", "http://drc/api/own/ticket", nil, &u); err == nil {
			page, ticket, _ := strings.Cut(u.URL, "/#enter=")
			var k struct{ Key string }
			if err = ask(http.DefaultClient, "", "POST", page+"/api/enter", map[string]string{"ticket": ticket}, &k); err == nil {
				p.page, p.key = page, k.Key
				return nil
			}
		}
		if errors.Is(err, win.ERROR_ACCESS_DENIED) {
			return err
		}
		time.Sleep(200 * time.Millisecond)
	}
	return err
}

func (p *person) web(method, path string, in, out any) error {
	return ask(http.DefaultClient, p.key, method, p.page+path, in, out)
}

func (p *person) begin(path string, in any) string {
	var j struct{ Job string }
	need(p.web("POST", path, in, &j), path)
	return j.Job
}

func (p *person) wait(id string) (r app.Job) {
	for end := time.Now().Add(12 * time.Minute); time.Now().Before(end); {
		need(p.web("GET", "/api/wait?job="+url.QueryEscape(id), nil, &r), "기다리기")
		if !r.End.IsZero() {
			if r.Error != "" {
				fmt.Printf("  (%s: %s | %.700s)\n", r.Kind, r.Error, r.Detail)
			}
			return
		}
	}
	need(errors.New("일이 12분 안에 끝나지 않았다: " + r.Kind + " " + r.Step))
	return
}

func (p *person) job(path string, in any) app.Job { return p.wait(p.begin(path, in)) }

func (p *person) state() (s app.State) { need(p.web("GET", "/api/state", nil, &s), "현황"); return }

func as[T any](v any) (out T) {
	b, _ := json.Marshal(v)
	need(json.Unmarshal(b, &out))
	return
}
