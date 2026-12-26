//go:build linux

// Package s3test 는 시험마다 이 컴퓨터 안(127.0.0.1)에만 열리는 잠긴 저장소(versitygw)를 켠다. 끝나면 끄고 지운다.
package s3test

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/s3"
)

type Key struct{ Access, Secret string }

type Server struct {
	t        testing.TB
	Endpoint string
	Bucket   string
	Dir      string
	Root     Key // 관리자
	Up       Key // 올리는 열쇠
	Read     Key // 읽기 열쇠
	Lock     Key // 잠금 지기
	Clean    Key // 정리 열쇠
}

func random() string { b := make([]byte, 12); _, _ = rand.Read(b); return hex.EncodeToString(b) }

// New 는 잠긴 통 하나와 열쇠 넷을 만든다. days가 0이면 잠그지 않은 통이다.
func New(t testing.TB, days int, prefix string) *Server {
	t.Helper()
	bin := os.Getenv("DRC_TEST_VGW")
	if bin == "" {
		t.Skip("NOT RUN: DRC_TEST_VGW에 versitygw의 경로를 적어야 한다")
	}
	s, stop, err := Start(bin, t.TempDir(), days, prefix)
	if err != nil {
		t.Fatal(err)
	}
	s.t = t
	t.Cleanup(stop)
	return s
}

// Start 는 시험 밖(시연과 연습)에서도 쓴다.
func Start(bin, d string, days int, prefix string) (s *Server, stop func(), err error) {
	s = &Server{Dir: d, Bucket: "noah-test", Root: Key{"admin" + random()[:6], random()}}
	for _, n := range []string{"data", "old", "iam"} {
		if err = os.Mkdir(filepath.Join(d, n), 0o700); err != nil {
			return
		}
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return
	}
	s.Endpoint = l.Addr().String()
	_ = l.Close()
	x := exec.Command(bin, "--port", s.Endpoint, "--iam-dir", filepath.Join(d, "iam"), "posix", "--versioning-dir", filepath.Join(d, "old"), filepath.Join(d, "data"))
	x.Env = []string{"ROOT_ACCESS_KEY=" + s.Root.Access, "ROOT_SECRET_KEY=" + s.Root.Secret, "PATH=/usr/bin:/bin", "HOME=" + d}
	x.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	log, err := os.Create(filepath.Join(d, "log"))
	if err != nil {
		return
	}
	x.Stdout, x.Stderr = log, log
	up, down := make(chan error, 1), make(chan struct{})
	go func() { // 부모가 죽으면 함께 죽는 설정은 스레드에 묶인다. 끌 때까지 스레드를 놓지 않는다
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(down)
		err := x.Start()
		if up <- err; err == nil {
			_ = x.Wait()
		}
	}()
	if err = <-up; err != nil {
		return
	}
	stop = func() { _ = x.Process.Kill(); <-down; _ = log.Close() }
	defer func() {
		if err != nil {
			stop()
		}
	}()
	for i := 0; ; i++ {
		if c, err := net.Dial("tcp", s.Endpoint); err == nil {
			_ = c.Close()
			break
		} else if i > 100 {
			b, _ := os.ReadFile(filepath.Join(d, "log"))
			return s, stop, fmt.Errorf("versitygw가 켜지지 않는다: %s", b)
		}
		time.Sleep(50 * time.Millisecond)
	}
	h := map[string]string{}
	if days > 0 {
		h["x-amz-bucket-object-lock-enabled"] = "true"
	}
	if err = s.admin("PUT", "/"+s.Bucket, "", h, ""); err != nil {
		return
	}
	if days > 0 {
		if err = s.admin("PUT", "/"+s.Bucket, "object-lock=", nil, fmt.Sprintf(`<ObjectLockConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><ObjectLockEnabled>Enabled</ObjectLockEnabled><Rule><DefaultRetention><Mode>COMPLIANCE</Mode><Days>%d</Days></DefaultRetention></Rule></ObjectLockConfiguration>`, days)); err != nil {
			return
		}
	}
	for name, k := range map[string]*Key{"up": &s.Up, "read": &s.Read, "lock": &s.Lock, "clean": &s.Clean} {
		*k = Key{name + random()[:6], random()}
		out, e := exec.Command(bin, "admin", "--access", s.Root.Access, "--secret", s.Root.Secret, "--endpoint-url", "http://"+s.Endpoint, "create-user", "--access", k.Access, "--secret", k.Secret, "--role", "user").CombinedOutput()
		if e != nil {
			return s, stop, fmt.Errorf("%w: %s", e, out)
		}
	}
	err = s.admin("PUT", "/"+s.Bucket, "policy=", nil, s3.Policy(s.Bucket, prefix, map[string]string{"up": s.Up.Access, "read": s.Read.Access, "lock": s.Lock.Access, "clean": s.Clean.Access}))
	return
}

// Repo 는 이 저장소 안의 자리다.
func (s *Server) Repo(prefix string) engine.Repo {
	return engine.Repo{Endpoint: s.Endpoint, Bucket: s.Bucket, Prefix: prefix, Region: "us-east-1", Insecure: true}
}

func (k Key) Secrets(password string) engine.Secrets {
	return engine.Secrets{Password: engine.NewSecret(password), AccessKey: k.Access, SecretKey: engine.NewSecret(k.Secret)}
}

func (s *Server) admin(method, path, query string, h map[string]string, body string) error {
	code, b, err := s.Do(s.Root, method, path, query, h, body)
	if err == nil && code/100 != 2 {
		err = fmt.Errorf("%s %s?%s: %d %s", method, path, query, code, b)
	}
	return err
}

// Raw 는 아무 열쇠로나 아무 요청이나 보낸다. 공격하는 쪽의 시험에 쓴다.
func (s *Server) Raw(k Key, method, path, query string, h map[string]string, body string) (int, string) {
	s.t.Helper()
	code, b, err := s.Do(k, method, path, query, h, body)
	if err != nil {
		s.t.Fatal(err)
	}
	return code, b
}

func (s *Server) Do(k Key, method, path, query string, h map[string]string, body string) (int, string, error) {
	q, err := http.NewRequestWithContext(context.Background(), method, "http://"+s.Endpoint+path+"?"+query, strings.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	for a, b := range h {
		q.Header.Set(a, b)
	}
	m := md5.Sum([]byte(body))
	if body != "" {
		q.Header.Set("content-md5", base64.StdEncoding.EncodeToString(m[:]))
	}
	x := sha256.Sum256([]byte(body))
	s3.Sign(q, "us-east-1", k.Access, k.Secret, hex.EncodeToString(x[:]), time.Now().UTC())
	r, err := http.DefaultClient.Do(q)
	if err != nil {
		return 0, "", err
	}
	defer r.Body.Close()
	var b bytes.Buffer
	_, err = io.Copy(&b, r.Body)
	return r.StatusCode, b.String(), err
}

// Wreck 은 올리는 열쇠와 정리 열쇠를 모두 훔친 사람이 하는 일이다. 절반은 쓰레기로 덮고 절반은 숨긴다. 지난 판은 잠겨 있어 못 지운다.
func (s *Server) Wreck(prefix string) int {
	s.t.Helper()
	n, err := s.Attack(prefix)
	if err != nil {
		s.t.Fatal(err)
	}
	return n
}

func (s *Server) Attack(prefix string) (int, error) {
	c := s3.New(s.Repo(prefix), s.Read.Secrets(""))
	defer c.Close()
	var names []string
	if err := c.List(context.Background(), "", func(o s3.Object) error { names = append(names, o.Name); return nil }); err != nil {
		return 0, err
	}
	for i, x := range names {
		path := "/" + s.Bucket + "/" + prefix + x
		k, how, body := s.Up, "PUT", "쓰레기"
		if i%2 == 1 {
			k, how, body = s.Clean, "DELETE", ""
		}
		if code, b, err := s.Do(k, how, path, "", nil, body); err != nil || code/100 != 2 {
			return i, fmt.Errorf("%s %s: %d %s %w", how, x, code, b, err)
		}
	}
	return len(names), nil
}

// Erase 는 관리자 열쇠까지 훔친 사람이 하는 일이다. 모든 판을 하나씩 완전히 지우려 든다. 지워진 수와 거절된 수를 돌려준다.
func (s *Server) Erase(prefix string) (gone, refused int, err error) {
	c := s3.New(s.Repo(prefix), s.Root.Secrets(""))
	defer c.Close()
	var all []s3.Object
	if err = c.Versions(context.Background(), "", func(o s3.Object) error { all = append(all, o); return nil }); err != nil {
		return
	}
	for _, o := range all {
		if o.Hidden {
			continue
		}
		code, _, e := s.Do(s.Root, "DELETE", "/"+s.Bucket+"/"+prefix+o.Name, "versionId="+url.QueryEscape(o.Version), map[string]string{"x-amz-bypass-governance-retention": "true"}, "")
		if e != nil {
			return gone, refused, e
		}
		if code/100 == 2 {
			gone++
		} else {
			refused++
		}
	}
	return
}
