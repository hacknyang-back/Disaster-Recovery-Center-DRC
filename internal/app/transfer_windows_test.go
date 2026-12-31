package app

import (
	"crypto/rand"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
)

// 자료를 다 받았을 때 색인을 보내는 연결만 끊는다. 두 번째는 같은
// 자리에서 용량 부족을 돌려주고, 세 번째에야 나머지를 받는다.
func TestWindowsTransferRetry(t *testing.T) {
	q := localMinio(t)
	o := newOffice(t)
	src := t.TempDir()
	data := make([]byte, 2<<20)
	rand.Read(data)
	must(t, os.WriteFile(filepath.Join(src, "sample"), data, 0600))
	j := o.job("/api/setup", map[string]string{"folder": src, "store": filepath.Join(t.TempDir(), "store")})
	run := as[core.Run](t, j.Result)
	if j.Error != "" || run.Snapshot == "" {
		t.Fatalf("setup: %+v", j)
	}
	x, office, err := o.a.open(t.Context(), run.Store)
	must(t, err)
	defer x.Close()
	backend, err := url.Parse("http://" + q.Endpoint)
	must(t, err)
	forward := httputil.NewSingleHostReverseProxy(backend)
	var stage, packs atomic.Int32
	var reset atomic.Bool
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PUT" {
			name := strings.TrimPrefix(r.URL.Path, "/"+q.Bucket+"/"+q.Prefix)
			if strings.HasPrefix(name, "p") {
				packs.Add(1)
			}
			if strings.HasPrefix(name, "x") {
				switch stage.Load() {
				case 0:
					panic(http.ErrAbortHandler)
				case 2:
					// 실제 TCP 재설정은 Windows 전송 코드가 새 목록을 본 뒤 한 번 복구한다.
					if reset.CompareAndSwap(false, true) {
						conn, _, e := w.(http.Hijacker).Hijack()
						if e != nil {
							t.Error(e)
							return
						}
						if e = conn.(*net.TCPConn).SetLinger(0); e != nil {
							t.Error(e)
						}
						_ = conn.Close()
						return
					}
				case 1:
					w.WriteHeader(507)
					_, _ = w.Write([]byte("<Error><Code>XMinioStorageFull</Code></Error>"))
					return
				}
			}
		}
		forward.ServeHTTP(w, r)
	}))
	defer proxy.Close()
	q.Endpoint = proxy.Listener.Addr().String()
	s, err := o.a.farStore(q)
	must(t, err)
	limits := engine.Limits{Seen: filepath.Join(t.TempDir(), "seen"), UploadBytesPerSec: 4 << 20}
	var sent int64
	copyNow := func() (engine.CopyStats, error) {
		return x.CopyTo(t.Context(), repoOf(s), q.Up.secrets(), limits, func(n, total int64) { sent = n })
	}
	start := time.Now()
	partial, err := copyNow()
	if !errors.Is(err, engine.ErrUnreachable) || partial.Blobs == 0 || sent == 0 {
		t.Fatalf("중단: %+v %v", partial, err)
	}
	if time.Since(start) < 400*time.Millisecond {
		t.Fatal("속도 제한을 넘겼다")
	}
	count := packs.Load()
	stage.Store(1)
	if _, err = copyNow(); !errors.Is(err, engine.ErrFull) {
		t.Fatalf("공간 부족: %v", err)
	}
	stage.Store(2)
	end, err := copyNow()
	must(t, err)
	if !reset.Load() || count == 0 || packs.Load() != count || end.Already < partial.Blobs || end.Blobs == 0 {
		t.Fatalf("이어 보내기: %d -> %d, %+v", count, packs.Load(), end)
	}
	sec, err := o.a.secrets(office)
	must(t, err)
	read := q.Read.secrets()
	read.Password = sec.Password
	y, err := o.a.eng.Open(t.Context(), repoOf(s), read, engine.OpenOpts{ReadOnly: true})
	must(t, err)
	defer y.Close()
	must(t, y.Whole(t.Context(), []string{run.Snapshot}))
}

func TestWindowsUploadRate(t *testing.T) {
	q := localMinio(t)
	o := newOffice(t)
	src := t.TempDir()
	data := make([]byte, 8<<20)
	rand.Read(data)
	must(t, os.WriteFile(filepath.Join(src, "전송"), data, 0600))
	run := as[core.Run](t, measuredJob(t, o, "setup", map[string]string{"folder": src, "store": filepath.Join(t.TempDir(), "store")}).Result)
	x, _, err := o.a.open(t.Context(), run.Store)
	must(t, err)
	defer x.Close()
	s, err := o.a.farStore(q)
	must(t, err)
	const limit = 4 << 20
	started := time.Now()
	stats, err := x.CopyTo(t.Context(), repoOf(s), q.Up.secrets(), engine.Limits{UploadBytesPerSec: limit}, nil)
	must(t, err)
	elapsed := time.Since(started)
	rate := float64(stats.Bytes) / elapsed.Seconds()
	t.Logf("limit=%d uploaded=%d elapsed_ms=%d bytes_per_sec=%.0f", limit, stats.Bytes, elapsed.Milliseconds(), rate)
	if stats.Bytes < int64(len(data)) || rate > limit*1.02 {
		t.Fatal("설정한 전송 한도를 지키지 않음")
	}
}
