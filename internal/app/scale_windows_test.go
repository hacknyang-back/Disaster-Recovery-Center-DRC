//go:build noahmeasure

package app

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/manifest"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform/windows"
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
		t.Run(fmt.Sprintf("%dMiB", size), func(t *testing.T) { measureScale(t, size, false, 0) })
	}
}

// NTFS 변경 시각을 조작하지 않고 다시 읽는 안전 시간 10분을 기다린다.
func TestWindowsSettledScale(t *testing.T) { measureScale(t, 1024, true, 0) }

func TestWindowsSmallScale(t *testing.T) {
	for _, files := range []int{1000, 10000, 50000} {
		t.Run(fmt.Sprint(files), func(t *testing.T) { measureScale(t, 0, false, files) })
	}
}

func measureScale(t *testing.T, size int64, settled bool, tiny int) {
	trialScale(t, size, settled, tiny, false, 0)
}

func TestWindowsFileMatrix(t *testing.T) {
	for _, count := range []int{1000, 10000, 50000, 100000} {
		t.Run(fmt.Sprint(count), func(t *testing.T) { trialScale(t, 0, false, count, true, 0) })
	}
}
func TestWindowsMetadataWorkers(t *testing.T) {
	for _, w := range []int{1, 2, 4} {
		t.Run(fmt.Sprint(w), func(t *testing.T) { trialScale(t, 0, false, 1000, false, w) })
	}
}

func trialScale(t *testing.T, size int64, settled bool, tiny int, matrix bool, workers int) {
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
	if tiny == 0 {
		write(big, 0, size)
	} else {
		for i := range tiny {
			folder := filepath.Join(src, fmt.Sprintf("set-%03d", i/500))
			if i%500 == 0 {
				must(t, os.Mkdir(folder, 0700))
			}
			var b [512]byte
			rand.Read(b[:])
			must(t, os.WriteFile(filepath.Join(folder, fmt.Sprintf("file-%d", i)), b[:], 0600))
		}
	}
	if settled {
		time.Sleep(10*time.Minute + 3*time.Second)
	}
	q := localMinio(t)
	backend, err := url.Parse("http://" + q.Endpoint)
	must(t, err)
	forward := httputil.NewSingleHostReverseProxy(backend)
	var sent atomic.Int64
	var names sync.Map
	var obsMu sync.Mutex
	sums := map[string]int64{}
	record := func(k string, n int64) { obsMu.Lock(); sums[k] += n; obsMu.Unlock() }
	o.a.mu.Lock()
	o.a.loadMode.Measure = record
	o.a.loadMode.ProbeWorkers = workers
	o.a.mu.Unlock()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			if k, ok := strings.CutPrefix(r.URL.Path, "/"+q.Bucket+"/"+q.Prefix); ok && (strings.HasPrefix(k, "p") || strings.HasPrefix(k, "q") || strings.HasPrefix(k, "x")) {
				if _, dup := names.LoadOrStore(k, true); dup {
					t.Error("저장된 조각을 다시 보냈다")
				}
			}
			r.Body = byteMeter{r.Body, &sent}
		}
		started := time.Now()
		forward.ServeHTTP(w, r)
		record("proxy_ns", time.Since(started).Nanoseconds())
	}))
	defer proxy.Close()
	q.Endpoint = proxy.Listener.Addr().String()
	type version struct{ snap, sha string }
	var versions []version
	var item, far string
	var previous int64
	meter := startMeter()
	defer meter(stopMeter)
	expected := tiny
	var latest string
	measure := func(name string) {
		t.Helper()
		obsMu.Lock()
		clear(sums)
		obsMu.Unlock()
		done := sync.OnceValue(sampleScratch(o.dir))
		defer done()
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
		latest = r.Snapshot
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
		peak := done()
		obsMu.Lock()
		detail, _ := json.Marshal(sums)
		obsMu.Unlock()
		t.Logf("tiny=%d scale=%d mode=%s scratch=%d detail=%s", tiny, size, name, peak, detail)
		metrics, _ := json.Marshal([]map[string]counts{cpu, remote})
		t.Logf("scale=%d mode=%s files=%d bytes=%d delta=%d put=%d blobs=%d local_ms=%d far_ms=%d metrics=%s", size, name, r.Files, r.Bytes, stored-previous, sent.Load(), copyRun.Bytes, local.Milliseconds(), took.Milliseconds(), metrics)
		previous = stored
		if tiny > 0 {
			if name == "delete-many" && !r.SuddenChange {
				t.Fatal("mass deletion not reported")
			}
			if int(r.Files) != expected {
				t.Fatal("작은 파일 누락")
			}
			if name == "unchanged" && sent.Load() >= int64(tiny*512) {
				t.Fatal("전체 내용 재전송")
			}
			return
		}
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
	if matrix {
		// 한 집합을 누적해 바꾼다. 마지막 파일은 삭제 전까지 별도 검산에 쓴다.
		pathOf := func(i int) string {
			return filepath.Join(src, fmt.Sprintf("set-%03d", i/500), fmt.Sprintf("file-%d", i))
		}
		changed := map[string]string{}
		rewrite := func(p string, silent bool) {
			st, e := os.Stat(p)
			must(t, e)
			var b [512]byte
			rand.Read(b[:])
			must(t, os.WriteFile(p, b[:], 0600))
			if silent {
				must(t, os.Chtimes(p, st.ModTime(), st.ModTime()))
			}
			n, e := filepath.Rel(src, p)
			must(t, e)
			changed[filepath.ToSlash(n)] = fmt.Sprintf("%x", sha256.Sum256(b[:]))
		}
		check := func() {
			tb, e := manifest.Read(o.a.manifest(latest))
			must(t, e)
			for _, row := range tb.Entries {
				n := manifest.Name(row)
				if want, ok := changed[n]; ok {
					if row.Hash != want {
						t.Fatal("missed content change")
					}
					delete(changed, n)
				}
			}
			if len(changed) != 0 {
				t.Fatal("missing names")
			}
		}
		for i := 0; i < tiny; i += 100 {
			rewrite(pathOf(i), false)
		}
		measure("one-percent")
		check()
		must(t, os.Rename(pathOf(1), pathOf(1)+".new"))
		measure("rename-one")
		target := pathOf(tiny - 1)
		rewrite(target, true)
		measure("same-time")
		check()
		readCoverage := func() recordedCoverage {
			var rec recordedCoverage
			b, err := os.ReadFile(o.a.coveragePath(item))
			must(t, err)
			must(t, json.Unmarshal(b, &rec))
			if rec.Snapshot != latest || rec.Attributes.DACL == "" {
				t.Fatal("no metadata")
			}
			return rec
		}
		before := readCoverage()
		must(t, windows.Private(filepath.Dir(target)))
		must(t, os.WriteFile(target+":memo", []byte("synthetic"), 0600))
		measure("acl-stream")
		rec := readCoverage()
		if before.Attributes.DACL == rec.Attributes.DACL {
			t.Fatal("ACL unchanged")
		}
		if rec.Attributes.Streams != 1 {
			t.Fatal("stream not seen")
		}
		must(t, os.Mkdir(filepath.Join(src, "moved"), 0700))
		must(t, os.Rename(filepath.Dir(pathOf(0)), filepath.Join(src, "moved", "set-000")))
		measure("move-tree")
		for i := tiny / 2; i < tiny; i++ {
			must(t, os.Remove(pathOf(i)))
		}
		expected = tiny / 2
		measure("delete-many")
		return
	}
	if settled || tiny > 0 {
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

// 노아가 소유한 두 임시 폴더에서만 논리 크기를 표본 조사한다.
func sampleScratch(base string) func() int64 {
	stop := make(chan struct{})
	result := make(chan int64, 1)
	go func() {
		var peak int64
		tick := time.NewTicker(500 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				result <- peak
				return
			case <-tick.C:
				var n int64
				for _, dir := range []string{"tmp", "work"} {
					_ = filepath.WalkDir(filepath.Join(base, dir), func(path string, d os.DirEntry, e error) error {
						if e == nil && d.Type().IsRegular() {
							if i, err := d.Info(); err == nil {
								n += i.Size()
							}
						}
						return nil
					})
				}
				peak = max(n, peak)
			}
		}
	}()
	return func() int64 { close(stop); return <-result }
}
