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
	"os"
	"os/exec"
	"path/filepath"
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
	d := t.TempDir()
	s := &Server{t: t, Dir: d, Bucket: "noah-test", Root: Key{"admin" + random()[:6], random()}}
	for _, n := range []string{"data", "old", "iam"} {
		if err := os.Mkdir(filepath.Join(d, n), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s.Endpoint = l.Addr().String()
	_ = l.Close()
	x := exec.Command(bin, "--port", s.Endpoint, "--iam-dir", filepath.Join(d, "iam"), "posix", "--versioning-dir", filepath.Join(d, "old"), filepath.Join(d, "data"))
	x.Env = []string{"ROOT_ACCESS_KEY=" + s.Root.Access, "ROOT_SECRET_KEY=" + s.Root.Secret, "PATH=/usr/bin:/bin", "HOME=" + d}
	x.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	log, _ := os.Create(filepath.Join(d, "log"))
	x.Stdout, x.Stderr = log, log
	if err := x.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = x.Process.Kill(); _ = x.Wait(); _ = log.Close() })
	for i := 0; ; i++ {
		if c, err := net.Dial("tcp", s.Endpoint); err == nil {
			_ = c.Close()
			break
		} else if i > 100 {
			b, _ := os.ReadFile(filepath.Join(d, "log"))
			t.Fatalf("versitygw가 켜지지 않는다: %s", b)
		}
		time.Sleep(50 * time.Millisecond)
	}
	h := map[string]string{}
	if days > 0 {
		h["x-amz-bucket-object-lock-enabled"] = "true"
	}
	s.Admin("PUT", "/"+s.Bucket, "", h, "")
	if days > 0 {
		s.Admin("PUT", "/"+s.Bucket, "object-lock=", nil, fmt.Sprintf(`<ObjectLockConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><ObjectLockEnabled>Enabled</ObjectLockEnabled><Rule><DefaultRetention><Mode>COMPLIANCE</Mode><Days>%d</Days></DefaultRetention></Rule></ObjectLockConfiguration>`, days))
	}
	for name, k := range map[string]*Key{"up": &s.Up, "read": &s.Read, "lock": &s.Lock, "clean": &s.Clean} {
		*k = Key{name + random()[:6], random()}
		out, err := exec.Command(bin, "admin", "--access", s.Root.Access, "--secret", s.Root.Secret, "--endpoint-url", "http://"+s.Endpoint, "create-user", "--access", k.Access, "--secret", k.Secret, "--role", "user").CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %s", err, out)
		}
	}
	s.Admin("PUT", "/"+s.Bucket, "policy=", nil, s3.Policy(s.Bucket, prefix, map[string]string{"up": s.Up.Access, "read": s.Read.Access, "lock": s.Lock.Access, "clean": s.Clean.Access}))
	return s
}

// Repo 는 이 저장소 안의 자리다.
func (s *Server) Repo(prefix string) engine.Repo {
	return engine.Repo{Endpoint: s.Endpoint, Bucket: s.Bucket, Prefix: prefix, Region: "us-east-1", Insecure: true}
}

func (k Key) Secrets(password string) engine.Secrets {
	return engine.Secrets{Password: engine.NewSecret(password), AccessKey: k.Access, SecretKey: engine.NewSecret(k.Secret)}
}

// Admin 은 관리자 열쇠로 보내는 요청이다.
func (s *Server) Admin(method, path, query string, h map[string]string, body string) string {
	s.t.Helper()
	code, b := s.Raw(s.Root, method, path, query, h, body)
	if code/100 != 2 {
		s.t.Fatalf("%s %s?%s: %d %s", method, path, query, code, b)
	}
	return b
}

// Raw 는 아무 열쇠로나 아무 요청이나 보낸다. 공격하는 쪽의 시험에 쓴다.
func (s *Server) Raw(k Key, method, path, query string, h map[string]string, body string) (int, string) {
	s.t.Helper()
	q, err := http.NewRequestWithContext(context.Background(), method, "http://"+s.Endpoint+path+"?"+query, strings.NewReader(body))
	if err != nil {
		s.t.Fatal(err)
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
		s.t.Fatal(err)
	}
	defer r.Body.Close()
	var b bytes.Buffer
	_, _ = io.Copy(&b, r.Body)
	return r.StatusCode, b.String()
}

// Wreck 은 올리는 열쇠와 정리 열쇠를 모두 훔친 사람이 하는 일이다. 절반은 쓰레기로 덮고 절반은 숨긴다. 지난 판은 잠겨 있어 못 지운다.
func (s *Server) Wreck(prefix string) (n int) {
	s.t.Helper()
	c := s3.New(s.Repo(prefix), s.Read.Secrets(""))
	defer c.Close()
	var names []string
	if err := c.List(context.Background(), "", func(o s3.Object) error { names = append(names, o.Name); return nil }); err != nil {
		s.t.Fatal(err)
	}
	for i, x := range names {
		path := "/" + s.Bucket + "/" + prefix + x
		if i%2 == 0 {
			s.Raw(s.Up, "PUT", path, "", nil, "쓰레기")
		} else {
			s.Raw(s.Clean, "DELETE", path, "", nil, "")
		}
	}
	return len(names)
}
