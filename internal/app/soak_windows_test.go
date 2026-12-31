//go:build noahmeasure

package app

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func soakScreen(t *testing.T, o *office) func() {
	var u struct{ URL string }
	must(t, o.ask(o.pipe, "http://drc", "POST", "/api/own/ticket", nil, &u))
	base := os.Getenv("DRC_TEST_BROWSER_DIR")
	c := exec.Command("node", "-e", `
 const pw=require('playwright-core');
 
 (async()=>{const b=await pw.chromium.launch({executablePath:require('path').resolve('chrome-headless-shell-win64/chrome-headless-shell.exe'),args:['--disable-background-networking','--disable-component-update']});
 try {
 const p=await b.newPage();
 await p.route('**/*',r=>new URL(r.request().url()).hostname==='127.0.0.1'?r.continue():r.abort());
 const rl=require('node:readline').createInterface({input:process.stdin});let ready;
 for await(const u of rl){if(ready)break;await p.goto(u);await p.locator('.drc-answer').waitFor();ready=true;process.stdout.write('1');}
 if(!ready)process.exitCode=2;
 } finally {await b.close()}
 })().catch(()=>process.exit(3))`)
	c.Dir = base
	w, err := c.StdinPipe()
	must(t, err)
	out, err := c.StdoutPipe()
	must(t, err)
	must(t, c.Start())
	_, err = fmt.Fprintln(w, u.URL)
	must(t, err)
	var ack [1]byte
	_, err = io.ReadFull(out, ack[:])
	must(t, err)
	return func() {
		w.Close()
		if c.Wait() != nil {
			t.Error("화면을 열지 못함")
		}
	}
}
func TestWindowsHour(t *testing.T) {
	if os.Getenv("DRC_TEST_BROWSER_DIR") == "" {
		t.Skip("NOT RUN: 격리 브라우저 필요")
	}
	q, restart, _ := controlledMinio(t, true)
	o := newOffice(t)
	src := t.TempDir()
	f := filepath.Join(src, "자료.bin")
	data := make([]byte, 2<<20)
	rand.Read(data)
	must(t, os.WriteFile(f, data, 0600))
	run := as[core.Run](t, measuredJob(t, o, "setup", map[string]string{"folder": src, "store": filepath.Join(t.TempDir(), "repo")}).Result)
	far := measureFar(t, o, q, 512)
	screen := soakScreen(t, o)
	defer func() { screen() }()
	timer := startMeter()
	defer timer(stopMeter)
	start := time.Now()
	for i := 0; ; i++ {
		if i > 0 && i%15 == 0 {
			screen()
			screen = func() {}
			o.stop()
			o.open()
			screen = soakScreen(t, o)
		}
		if i%3 != 1 {
			rand.Read(data[:256<<10])
			must(t, os.WriteFile(f, data, 0600))
		}
		run = as[core.Run](t, measuredJob(t, o, "backup", map[string]string{"item": run.Item}).Result)
		if run.Result != "ok" {
			t.Fatal("backup", run.Result)
		}
		if i%6 == 0 {
			copyJob := o.a.Copy(far)
			time.Sleep(350 * time.Millisecond)
			must(t, o.a.Cancel(copyJob.ID))
			j, err := o.a.Wait(t.Context(), copyJob.ID)
			must(t, err)
			if j.Error == "" {
				t.Fatal("취소 안 됨")
			}
		}
		// 시험 저장소가 도중에 꺼져도 같은 자료에서 재시도한다. 실패를 횟수에 남긴다.
		for attempt := 0; ; attempt++ {
			j := o.job("/api/far/copy", nil)
			if j.Error == "" {
				break
			}
			r := as[core.Run](t, j.Result)
			t.Logf("cycle %d copy failure %d kind=%s", i, attempt+1, core.ProblemText(r.Problems))
			if attempt >= 2 || len(r.Problems) == 0 || r.Problems[0].Code != core.ProbUnreachable {
				t.Fatal("원격 전송을 복구하지 못함")
			}
			if attempt == 1 {
				restart()
			}
			time.Sleep(2 * time.Second)
		}
		if i%3 == 0 {
			r := as[Restored](t, measuredJob(t, o, "restore", map[string]string{"item": run.Item, "store": far, "snapshot": run.Snapshot, "parent": t.TempDir()}).Result)
			content, err := os.ReadFile(filepath.Join(r.Path, filepath.Base(f)))
			must(t, err)
			if !r.OK || !bytes.Equal(data, content) {
				t.Fatal("복원 결과 불일치")
			}
		}
		elapsed := time.Since(start)
		delay := time.Until(start.Add(time.Duration(i+1) * time.Minute))
		files, err := os.ReadDir(filepath.Join(o.dir, "tmp"))
		must(t, err)
		mode := active
		if delay > 0 {
			mode = idlePeriod
		}
		work, e := os.ReadDir(filepath.Join(o.dir, "work"))
		must(t, e)
		report, _ := json.Marshal(timer(mode))
		t.Logf("cycle=%d activeAt=%.1f goroutines=%d tmp=%d work=%d metrics=%s", i, elapsed.Seconds(), runtime.NumGoroutine(), len(files), len(work), report)
		if elapsed >= time.Hour {
			break
		}
		if delay > 0 {
			time.Sleep(delay)
			idle, _ := json.Marshal(timer(active))
			t.Logf("idle=%.1f elapsed=%.1f goroutines=%d metrics=%s", delay.Seconds(), time.Since(start).Seconds(), runtime.NumGoroutine(), strings.TrimSpace(string(idle)))
		}
	}
}
