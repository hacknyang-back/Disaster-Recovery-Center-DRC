//go:build noahmeasure

package app

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestWindowsModes(t *testing.T)        { measureModes(t, []int{0}) }
func TestWindowsUploadLimits(t *testing.T) { measureModes(t, []int{2048, 4096, 8192}) }

func measureModes(t *testing.T, rates []int) {
	if os.Getenv("DRC_TEST_BROWSER_DIR") == "" {
		t.Skip("NOT RUN: browser")
	}

	b := make([]byte, 64<<20)
	rand.Read(b)

	for _, kbps := range rates {
		modes := []string{"normal", "gentle"}
		if kbps > 0 {
			modes = []string{fmt.Sprintf("rate-%d", kbps)}
		}
		for _, mode := range modes {
			t.Run(mode, func(t *testing.T) {
				q := localMinio(t)
				o := newOffice(t)
				action := mode
				if kbps > 0 {
					action = "normal"
				}
				_, err := o.a.setLoad(action)
				must(t, err)
				src := t.TempDir()
				must(t, os.WriteFile(filepath.Join(src, "data.bin"), []byte("start"), 0600))
				seed := as[core.Run](t, measuredJob(t, o, "setup", map[string]string{"folder": src, "store": filepath.Join(t.TempDir(), "repo")}).Result)
				must(t, os.WriteFile(filepath.Join(src, "data.bin"), b, 0600))
				for i := 0; i < 1000; i++ {
					must(t, os.WriteFile(filepath.Join(src, fmt.Sprint(i)), b[i:i+512], 0600))
				}
				screen := soakScreen(t, o, true)
				defer screen()
				probe := startProbe(t)
				defer probe()
				meter := startMeter()
				defer meter(stopMeter)
				start := time.Now()
				r := as[core.Run](t, measuredJob(t, o, "backup", map[string]string{"item": seed.Item}).Result)
				far := measureFar(t, o, q, kbps)
				state := o.a.State()
				var id string
				for _, j := range append(state.Done, state.Jobs...) {
					if j.Kind == "copy" && j.Store == far {
						id = j.ID
					}
				}
				first, err := o.a.Wait(t.Context(), id)
				must(t, err)
				if first.Error != "" {
					t.Fatal("copy")
				}
				copied := time.Since(start)
				sent := as[core.Run](t, first.Result)
				rate := float64(sent.Bytes) / sent.End.Sub(sent.Start).Seconds() / 1024
				t.Logf("mode=%s sent=%d kbps=%.1f", mode, sent.Bytes, rate)
				if kbps > 0 && rate > float64(kbps)*1.15 {
					t.Error("rate exceeded")
				}
				result := as[Restored](t, measuredJob(t, o, "restore", map[string]string{"item": r.Item, "store": far, "snapshot": r.Snapshot, "parent": t.TempDir()}).Result)
				if !result.OK || result.Files.HashEqual != 1001 {
					t.Fatal("verification")
				}
				report, _ := json.Marshal(meter(active))
				t.Logf("mode=%s copied_ms=%d elapsed_ms=%d metrics=%s", mode, copied.Milliseconds(), time.Since(start).Milliseconds(), report)
			})
		}
	}
}

// 별도 프로세스가 정해진 시간마다 합성 문서를 열어 읽고 해시한다. 화면의
// 상태 요청 지연과 분리한다. 다른 앱의 경로·내용·우선순위에 접근하지 않는다.
func startProbe(t *testing.T) func() {
	exe, err := os.Executable()
	must(t, err)
	c := exec.CommandContext(t.Context(), exe, "-test.run=^TestNoahSyntheticReader$")
	c.Dir = t.TempDir()
	// TestMain은 DRC_TEST_KOPIA가 있으면 상대 경로로 보조 프로그램을
	// 빌드한다. 독립 읽기 작업에는 빌드와 원격 시험 설정을 전달하지 않는다.
	c.Env = []string{"SystemRoot=" + os.Getenv("SystemRoot"), "TEMP=" + os.TempDir(), "TMP=" + os.TempDir(), "GOMAXPROCS=1", "NOAH_SYNTHETIC_READER=" + c.Dir}
	input, err := c.StdinPipe()
	must(t, err)
	out, err := c.StdoutPipe()
	must(t, err)
	must(t, c.Start())
	var b [1]byte
	_, err = io.ReadFull(out, b[:])
	must(t, err)
	if b[0] != '!' {
		t.Fatal("reader not ready")
	}
	return func() {
		input.Close()
		data, err := io.ReadAll(out)
		must(t, err)
		must(t, c.Wait())
		line, _, _ := bytes.Cut(data, []byte("\n"))
		if !bytes.HasPrefix(line, []byte("reader_samples=")) {
			t.Fatal("reader result")
		}
		t.Log(string(line))
	}
}
func TestNoahSyntheticReader(t *testing.T) {
	dir := os.Getenv("NOAH_SYNTHETIC_READER")
	if dir == "" {
		t.Skip("child of TestWindowsModes")
	}
	here, e := os.Getwd()
	must(t, e)
	rel, e := filepath.Rel(os.TempDir(), dir)
	if dir != here || e != nil || !filepath.IsLocal(rel) || rel == "." {
		t.Fatal("reader directory")
	}
	b := make([]byte, 256<<10)
	rand.Read(b)
	want := sha256.Sum256(b)
	f, e := os.CreateTemp(dir, "reader-")
	must(t, e)
	_, e = f.Write(b)
	must(t, e)
	must(t, f.Close())
	defer os.Remove(f.Name())
	end := make(chan struct{})
	go func() { io.Copy(io.Discard, os.Stdin); close(end) }()
	tick := time.NewTicker(150 * time.Millisecond)
	defer tick.Stop()
	var delays []float64
	fmt.Print("!")
	for {
		select {
		case <-end:
			if len(delays) < 5 {
				t.Fatal("short run")
			}
			slices.Sort(delays)
			fmt.Printf("reader_samples=%d reader_p95_ms=%.2f\n", len(delays), delays[(len(delays)*95+99)/100-1])
			return
		case at := <-tick.C:
			got, e := os.ReadFile(f.Name())
			must(t, e)
			if sha256.Sum256(got) != want {
				t.Fatal("synthetic fixture")
			}
			delays = append(delays, float64(time.Since(at))/1e6)
		}
	}
}
