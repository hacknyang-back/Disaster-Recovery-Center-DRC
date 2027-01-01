//go:build noahmeasure

package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestWindowsExecutable(t *testing.T) {
	base := os.Getenv("DRC_TEST_BROWSER_DIR")
	old := os.Getenv("DRC_TEST_OLD_EXE")
	if !filepath.IsAbs(base) || !filepath.IsAbs(old) {
		t.Skip("NOT RUN: 브라우저, 실행 파일과 v0.3.0 시험용 빌드가 필요함")
	}
	q := localMinio(t)
	cfg := struct {
		Dir, Old, Bin, Engine string
		Far                   FarSpec
	}{t.TempDir(), old, base, os.Getenv("DRC_TEST_KOPIA"), q}
	// 실제 화면에서 끊긴 원격 복사와 로컬 백업을 함께 조작한다.
	upstream, err := url.Parse("http://" + q.Endpoint)
	must(t, err)
	forward := httputil.NewSingleHostReverseProxy(upstream)
	pause := filepath.Join(cfg.Dir, "pause")
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, e := os.Stat(pause); e == nil {
			if err := os.WriteFile(filepath.Join(cfg.Dir, "paused"), nil, 0600); err != nil {
				t.Error(err)
			}
			limit := time.NewTimer(time.Minute)
			defer limit.Stop()
			for {
				select {
				case <-r.Context().Done():
					return
				case <-limit.C:
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				case <-time.After(100 * time.Millisecond):
					if _, e := os.Stat(pause); e != nil {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
				}
			}
		}
		forward.ServeHTTP(w, r)
	}))
	defer proxy.Close()
	cfg.Far.Endpoint = proxy.Listener.Addr().String()
	b, err := json.Marshal(cfg)
	must(t, err)
	cmd := exec.CommandContext(t.Context(), "node", filepath.Join("..", "..", "packaging", "windows", "screen", "remote.cjs"))
	cmd.Stdin = bytes.NewReader(b)
	timer := startMeter()
	out, err := cmd.Output()
	measured, _ := json.Marshal(timer(stopMeter))
	t.Logf("stage=%s metrics=%s", out, measured)
	if err != nil {
		t.Fatal("실행 파일과 화면 시험 실패")
	}
}
