package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/rescue"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/s3"
)

// 첫 본문 조각을 MinIO로 쓴 뒤 다음 조각을 읽기 전에 기다린다.
type pausedBody struct {
	io.ReadCloser
	sent  bool
	pause func()
}

func (p *pausedBody) Read(b []byte) (int, error) {
	if p.sent {
		p.pause()
	}
	n, err := p.ReadCloser.Read(b[:min(len(b), 4096)])
	if n > 0 {
		p.sent = true
	}
	return n, err
}

func TestWindowsRestartTransfer(t *testing.T) {
	q, restart, _ := controlledMinio(t, true)
	o := newOffice(t)
	src := t.TempDir()
	data := make([]byte, 4<<20)
	rand.Read(data)
	must(t, os.WriteFile(filepath.Join(src, "자료"), data, 0600))
	first := as[core.Run](t, measuredJob(t, o, "setup", map[string]string{"folder": src, "store": filepath.Join(t.TempDir(), "repo")}).Result)
	backend, err := url.Parse("http://" + q.Endpoint)
	must(t, err)
	proxy := httputil.NewSingleHostReverseProxy(backend)
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) { w.WriteHeader(http.StatusBadGateway) }
	var phase atomic.Int32
	var sent sync.Map
	var again atomic.Int32
	prefix := "/" + q.Bucket + "/" + q.Prefix
	proxy.ModifyResponse = func(r *http.Response) error {
		if r.Request.Method == "PUT" && r.StatusCode/100 == 2 && strings.HasPrefix(r.Request.URL.Path, prefix+"p") {
			sent.Store(r.Request.URL.Path, true)
		}
		return nil
	}
	started, release, index := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var signal, atIndex sync.Once
	resumed := make(chan struct{})
	blocked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PUT" && strings.HasPrefix(r.URL.Path, prefix) {
			name := strings.TrimPrefix(r.URL.Path, prefix)
			if strings.HasPrefix(name, "p") {
				if _, dup := sent.Load(r.URL.Path); dup {
					again.Add(1)
				}
				if phase.Load() == 0 && r.ContentLength > 4096 {
					r.Body = &pausedBody{ReadCloser: r.Body, pause: func() {
						signal.Do(func() { close(started) })
						select {
						case <-release:
						case <-r.Context().Done():
						case <-time.After(90 * time.Second):
						}
					}}
				}
			}
			if strings.HasPrefix(name, "x") {
				switch phase.Load() {
				case 1, 2:
					panic(http.ErrAbortHandler)
				case 3:
					atIndex.Do(func() { close(index) })
					select {
					case <-r.Context().Done():
					case <-resumed:
					case <-time.After(30 * time.Second):
					}
					return
				}
			}
		}
		proxy.ServeHTTP(w, r)
	}))
	defer blocked.Close()
	q.Endpoint = blocked.Listener.Addr().String()
	far := measureFar(t, o, q, 0)
	select {
	case <-started:
	case <-time.After(time.Minute):
		t.Fatal("전송 시작 시간 초과")
	}
	before := time.Now()
	var state State
	must(t, o.web("GET", "/api/state", nil, &state))
	latency := time.Since(before)
	if latency > 5*time.Second {
		t.Fatal("화면 응답 지연", latency)
	}
	var firstJob string
	for _, j := range state.Jobs {
		if j.Kind == "copy" {
			firstJob = j.ID
		}
	}
	if firstJob == "" {
		t.Fatal("전송 작업이 없음")
	}
	put(t, src, map[string]string{"새 문서": "두 번째"})
	next := as[core.Run](t, measuredJob(t, o, "backup", map[string]string{"item": first.Item}).Result)
	if next.Result != core.ResOK || next.Snapshot == first.Snapshot {
		t.Fatal("로컬 백업이 멈췄다")
	}
	// 서버가 살아나도 색인 연결은 계속 끊어 한 번의 빠른 재시도로 끝나지 않게 한다.
	phase.Store(1)
	restart()
	close(release)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	waitFail := func(id string) {
		j, err := o.a.Wait(ctx, id)
		must(t, err)
		if j.Error == "" || j.End.IsZero() {
			t.Fatal("전송 장애를 놓침")
		}
	}
	waitFail(firstJob)
	for i := int32(1); i <= 2; i++ {
		phase.Store(i)
		waitFail(o.a.Copy(far).ID)
	}
	phase.Store(3)
	copyJob := o.a.Copy(far)
	select {
	case <-index:
	case <-ctx.Done():
		t.Fatal("색인 전송이 시작되지 않았다")
	}
	must(t, o.a.Cancel(copyJob.ID))
	waitFail(copyJob.ID)
	o.stop()
	close(resumed)
	phase.Store(4)
	o.open()
	measuredJob(t, o, "far/copy", nil)
	packs := 0
	sent.Range(func(k, v any) bool { packs++; return true })
	if packs == 0 || again.Load() > 0 {
		t.Fatal("조각 재전송", packs, again.Load())
	}
	j := measuredJob(t, o, "restore", map[string]string{"item": first.Item, "snapshot": next.Snapshot, "store": far, "parent": t.TempDir()})
	r := as[Restored](t, j.Result)
	got, err := os.ReadFile(filepath.Join(r.Path, "자료"))
	must(t, err)
	if !r.OK || !bytes.Equal(data, got) || r.Files.HashEqual != 2 {
		t.Fatal("재개한 뒤 복원 실패")
	}
	t.Logf("state_ms=%.1f packs=%d repeated=%d", float64(latency.Microseconds())/1000, packs, again.Load())
}

func TestWindowsRemoteDamage(t *testing.T) {
	q, _, damage := controlledMinio(t, true)
	o := newOffice(t)
	src := t.TempDir()
	data := make([]byte, 3<<20)
	rand.Read(data)
	must(t, os.WriteFile(filepath.Join(src, "자료"), data, 0600))
	first := as[core.Run](t, measuredJob(t, o, "setup", map[string]string{"folder": src, "store": filepath.Join(t.TempDir(), "repo")}).Result)
	far := measureFar(t, o, q, 0)
	measuredJob(t, o, "far/copy", nil)
	store, _ := o.a.Far()
	c := s3.New(repoOf(store), q.Read.secrets())
	defer c.Close()
	var pack string
	var indexes []string
	must(t, c.List(t.Context(), "", func(obj s3.Object) error {
		if strings.HasPrefix(obj.Name, "p") && obj.Size > 1<<20 {
			pack = obj.Name
		}
		if strings.HasPrefix(obj.Name, "x") {
			indexes = append(indexes, obj.Name)
		}
		return nil
	}))
	if pack == "" || len(indexes) == 0 {
		t.Fatal("시험 조각이 없다")
	}
	parent := t.TempDir()
	put(t, parent, map[string]string{"기존": "보존"})
	body := map[string]string{"item": first.Item, "snapshot": first.Snapshot, "store": far, "parent": parent}
	failed := func(what string) {
		j := o.job("/api/restore", body)
		r := as[Restored](t, j.Result)
		if j.Error == "" || r.OK {
			t.Error(what, "손상 판정 누락")
		}
		b, err := os.ReadFile(filepath.Join(parent, "기존"))
		must(t, err)
		if string(b) != "보존" {
			t.Fatal("기존 자료 훼손")
		}
	}
	damage(pack)
	failed("자료")
	// 자료 손상은 그대로 둔 채 색인만 비교하면 두 고장을 구분할 수 없다.
	for _, n := range indexes {
		damage(n)
	}
	x, _, err := o.a.open(t.Context(), far)
	if err == nil {
		defer x.Close()
		all, e := x.List(t.Context())
		if e == nil && len(whole(all, first.Item)) != 0 {
			t.Fatal("손상된 색인에서 온전한 목록을 받음")
		}
	}
	failed("색인")
	if _, err := rescue.Run(t.Context(), rescue.Options{Engine: o.a.eng, Into: filepath.Join(parent, "empty")}); err == nil {
		t.Fatal("복구 정보 없이 성공")
	}
	if _, err := os.Stat(filepath.Join(parent, "empty")); !os.IsNotExist(err) {
		t.Fatal("복구 정보가 없는데 출력 경로를 만들었다")
	}
}
func TestWindowsNoLock(t *testing.T) {
	q, _, _ := controlledMinio(t, false)
	r := engine.Repo{Endpoint: q.Endpoint, Region: q.Region, Bucket: q.Bucket, Prefix: q.Prefix, Insecure: true}
	fit, err := s3.Check(t.Context(), r, s3.Keys{Up: q.Up.secrets(), Read: q.Read.secrets(), Lock: q.Lock.secrets()})
	must(t, err)
	if fit.Lock != "none" {
		t.Fatalf("잠금이 없는데 판정 %s", fit.Lock)
	}
}
func TestWindowsExpiredKey(t *testing.T) {
	secret := rand.Text()
	test := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		code := "ExpiredToken"
		if strings.HasSuffix(r.URL.Path, "/echo") {
			code = secret
		}
		fmt.Fprintf(w, "<Error><Code>%s</Code><Message>%s</Message></Error>", code, secret)
	}))
	defer test.Close()
	c := s3.New(engine.Repo{Endpoint: test.Listener.Addr().String(), Bucket: "test", Insecure: true}, engine.Secrets{AccessKey: rand.Text(), SecretKey: engine.NewSecret(secret)})
	defer c.Close()
	err := c.Put(t.Context(), "test", strings.NewReader("abc"))
	b, _ := json.Marshal(err)
	if !errors.Is(err, s3.ErrKey) || strings.Contains(err.Error(), secret) || bytes.Contains(b, []byte(secret)) {
		t.Fatal("만료 판정 또는 오류 가림 실패")
	}
	err = c.Put(t.Context(), "echo", strings.NewReader("abc"))
	b, marshalErr := json.Marshal(err)
	if err == nil || marshalErr != nil || strings.Contains(err.Error(), secret) || bytes.Contains(b, []byte(secret)) {
		t.Fatal("서버가 오류 코드에 넣은 열쇠가 노출됨")
	}
}
