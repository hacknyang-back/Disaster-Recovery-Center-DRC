//go:build noahmeasure

package app

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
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
)

func digestFile(t *testing.T, p string) string {
	t.Helper()
	f, err := os.Open(p)
	must(t, err)
	defer f.Close()
	h := sha256.New()
	_, err = io.Copy(h, f)
	must(t, err)
	return fmt.Sprintf("%x", h.Sum(nil))
}

type byteMeter struct {
	io.ReadCloser
	sum *atomic.Int64
}

func (r byteMeter) Read(b []byte) (int, error) {
	n, e := r.ReadCloser.Read(b)
	r.sum.Add(int64(n))
	return n, e
}

func TestWindowsScale(t *testing.T) {
	for _, size := range []int64{100, 1024, 2048} {
		t.Run(fmt.Sprintf("%dMiB", size), func(t *testing.T) { measureScale(t, size, false) })
	}
}

// NTFS 변경 시각을 조작하지 않고 다시 읽는 안전 시간 10분을 기다린다.
func TestWindowsSettledScale(t *testing.T) { measureScale(t, 1024, true) }

func measureScale(t *testing.T, size int64, settled bool) {
	o := newOffice(t)
	free, err := o.a.plat.FreeBytes(o.dir)
	must(t, err)
	if free < (12*size+4096)<<20 {
		t.Skip("NOT RUN: 합성 자료와 사본을 보관할 자리 부족")
	}
	src, repo := t.TempDir(), filepath.Join(t.TempDir(), "repo")
	big := filepath.Join(src, "sample.bin")
	write := func(path string, off, n int64) {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0600)
		must(t, err)
		_, err = f.Seek(off<<20, 0)
		must(t, err)
		_, err = io.CopyN(f, rand.Reader, n<<20)
		must(t, err)
		must(t, f.Close())
	}
	write(big, 0, size)
	if settled {
		time.Sleep(10*time.Minute + 3*time.Second)
	}
	q := localMinio(t)
	backend, err := url.Parse("http://" + q.Endpoint)
	must(t, err)
	forward := httputil.NewSingleHostReverseProxy(backend)
	var sent atomic.Int64
	var names sync.Map
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			if k, ok := strings.CutPrefix(r.URL.Path, "/"+q.Bucket+"/"+q.Prefix); ok && (strings.HasPrefix(k, "p") || strings.HasPrefix(k, "q") || strings.HasPrefix(k, "x")) {
				if _, dup := names.LoadOrStore(k, true); dup {
					t.Error("저장된 조각을 다시 보냈다")
				}
			}
			r.Body = byteMeter{r.Body, &sent}
		}
		forward.ServeHTTP(w, r)
	}))
	defer proxy.Close()
	q.Endpoint = proxy.Listener.Addr().String()
	type version struct{ snap, sha string }
	var versions []version
	var item, far string
	var previous int64
	meter := startMeter()
	defer meter(stopMeter)
	measure := func(name string) {
		t.Helper()
		meter(active)
		start := time.Now()
		var r core.Run
		if item == "" {
			r = as[core.Run](t, measuredJob(t, o, "setup", map[string]string{"folder": src, "store": repo}).Result)
			item = r.Item
		} else {
			r = as[core.Run](t, measuredJob(t, o, "backup", map[string]string{"item": item}).Result)
		}
		if r.Result != "ok" || r.Snapshot == "" {
			t.Fatal(name, r.Result)
		}
		local := time.Since(start)
		cpu := meter(active)
		var stored int64
		must(t, filepath.WalkDir(repo, func(p string, d os.DirEntry, e error) error {
			if e != nil {
				return e
			}
			if !d.IsDir() {
				f, err := d.Info()
				if err != nil {
					return err
				}
				stored += f.Size()
			}
			return nil
		}))
		sent.Store(0)
		meter(active)
		start = time.Now()
		var copyRun core.Run
		if far == "" {
			// 연결 검사와 함께 시작한 첫 전송까지 센다. 두 번째 복사를 넣지 않는다.
			far = measureFar(t, o, q, 0)
			st := o.a.State()
			var id string
			for _, j := range append(st.Done, st.Jobs...) {
				if j.Kind == "copy" && j.Store == far {
					id = j.ID
				}
			}
			first, e := o.a.Wait(t.Context(), id)
			must(t, e)
			if first.Error != "" {
				t.Fatal("첫 전송 실패")
			}
			copyRun = as[core.Run](t, first.Result)
		} else {
			copyRun = as[core.Run](t, measuredJob(t, o, "far/copy", nil).Result)
		}
		if copyRun.Bytes == 0 || copyRun.Bytes > sent.Load() {
			t.Fatal("전송 집계 불일치")
		}
		took := time.Since(start)
		remote := meter(active)
		metrics, _ := json.Marshal([]map[string]counts{cpu, remote})
		t.Logf("scale=%d mode=%s files=%d bytes=%d delta=%d put=%d blobs=%d local_ms=%d far_ms=%d metrics=%s", size, name, r.Files, r.Bytes, stored-previous, sent.Load(), copyRun.Bytes, local.Milliseconds(), took.Milliseconds(), metrics)
		previous = stored
		if name == "unchanged" || name == "rename" || name == "move" || name == "duplicate" || name == "patch" {
			if sent.Load() >= size<<19 {
				t.Error("일부 변경에 절반 이상을 보냄", name)
			}
		}
		if name == "first" || name == "patch" || name == "replace" {
			versions = append(versions, version{r.Snapshot, digestFile(t, big)})
		}
	}
	measure("first")
	measure("unchanged")
	if settled {
		return
	}
	write(big, size/2, 1)
	measure("patch")
	if size < 2048 {
		write(big, 0, size)
		measure("replace")
		must(t, os.Mkdir(filepath.Join(src, "A"), 0700))
		renamed := filepath.Join(src, "renamed.bin")
		must(t, os.Rename(big, renamed))
		measure("rename")
		must(t, os.Rename(renamed, filepath.Join(src, "A", "renamed.bin")))
		measure("into-folder")
		must(t, os.Mkdir(filepath.Join(src, "B"), 0700))
		must(t, os.Rename(filepath.Join(src, "A"), filepath.Join(src, "B", "A")))
		measure("move")
		moved := filepath.Join(src, "B", "A", "renamed.bin")
		must(t, copyFile(moved, big))
		measure("duplicate")
		for i := 0; i < 3000; i++ {
			b := make([]byte, 512)
			rand.Read(b)
			must(t, os.WriteFile(filepath.Join(src, fmt.Sprintf("작은-%04d.dat", i)), b, 0600))
		}
		measure("small")
		must(t, os.Remove(moved))
	}
	must(t, os.Remove(big))
	if size < 2048 {
		measure("delete")
	}
	for _, v := range versions {
		r := as[Restored](t, measuredJob(t, o, "restore", map[string]string{"item": item, "store": far, "snapshot": v.snap, "parent": t.TempDir()}).Result)
		if !r.OK || digestFile(t, filepath.Join(r.Path, filepath.Base(big))) != v.sha {
			t.Fatal("과거 사본의 SHA-256이 다름")
		}
	}
	t.Logf("scale=%d restored=%d", size, len(versions))
}
