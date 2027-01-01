package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/drill"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine/kopia"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/rescue"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/s3"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestWindowsEmptyRecovery(t *testing.T) {
	q := localMinio(t)
	o := newOffice(t)
	src := t.TempDir()
	repo := filepath.Join(t.TempDir(), "repo")
	data := make([]byte, 1<<20)
	rand.Read(data)
	save := func(b []byte) { must(t, os.WriteFile(filepath.Join(src, "처음.bin"), b, 0600)) }
	save(data)
	job := func(path string, v any) Job {
		j := o.job("/api/"+path, v)
		if j.Error != "" {
			t.Fatal(path)
		}
		return j
	}
	run := as[core.Run](t, job("setup", map[string]string{"folder": src, "store": repo}).Result)
	spec := map[string]any{"endpoint": "http://" + q.Endpoint, "region": q.Region, "bucket": q.Bucket, "prefix": q.Prefix, "up": q.Up, "read": q.Read, "lock": q.Lock}
	var fit struct{ ID string }
	must(t, o.web("POST", "/api/far", spec, &fit))
	job("far/copy", nil)
	save([]byte("later"))
	job("backup", map[string]string{"item": run.Item})
	job("far/copy", nil)
	printed, _, err := o.a.MakePaperWindows()
	must(t, err)
	_, sheet, err := o.a.MakePaper("")
	must(t, err)
	o.stop()
	for _, path := range []string{src, repo, o.dir} {
		must(t, os.Rename(path, filepath.Join(t.TempDir(), "offline")))
	}
	t.Setenv("DRC_HOME", t.TempDir())
	t.Run("KopiaOnly", func(t *testing.T) { checkPaperKopia(t, printed, sheet, o.eng, run.Snapshot, data) })
	fresh := func() rescue.Options {
		return rescue.Options{Engine: kopia.Engine{Path: o.eng, TempDir: t.TempDir()}, Paper: sheet, Snapshot: run.Snapshot, Into: filepath.Join(t.TempDir(), "new")}
	}
	ctx := t.Context()
	bad := fresh()
	bad.Paper.Password = ""
	if _, err := rescue.Run(ctx, bad); err == nil {
		t.Fatal("empty paper")
	}
	bad = fresh()
	bad.Paper.Password = rand.Text()
	if _, err := rescue.Catalog(ctx, bad); err == nil {
		t.Fatal("wrong password")
	}
	bad = fresh()
	bad.Snapshot = "missing"
	if _, err := rescue.Run(ctx, bad); err == nil {
		t.Fatal("fell back to another snapshot")
	}
	bad = fresh()
	bad.Paper.Target = "other"
	if _, err := rescue.Run(ctx, bad); err == nil {
		t.Fatal("wrong target")
	}
	bad = fresh()
	bad.Free = func(string) (int64, error) { return 0, nil }
	if _, err := rescue.Run(ctx, bad); err == nil || !strings.Contains(err.Error(), "공간") {
		t.Fatal("no space")
	}
	bad = fresh()
	stop, cancel := context.WithCancel(ctx)
	defer cancel()
	bad.Say = func(s string) {
		if strings.Contains(s, "되살립") {
			cancel()
		}
	}
	if _, err := rescue.Run(stop, bad); !errors.Is(err, context.Canceled) {
		t.Fatal("cancel")
	}
	opts := fresh()
	list, err := rescue.Catalog(ctx, opts)
	if err != nil || len(list) != 2 {
		t.Fatal("catalog", len(list))
	}
	result, err := rescue.Run(ctx, opts)
	if err != nil || len(result) != 1 || !result[0].OK || result[0].Snapshot != run.Snapshot || result[0].Files.HashEqual != 1 {
		t.Fatal("selected restore")
	}
	got, err := os.ReadFile(filepath.Join(result[0].Path, "처음.bin"))
	if err != nil || !bytes.Equal(data, got) {
		t.Fatal("earlier version")
	}
	t.Run("damaged-manifest", func(t *testing.T) {
		v := fresh()
		v.Engine = spoiledRecovery{v.Engine}
		rs, e := rescue.Run(ctx, v)
		if e != nil || len(rs) != 1 || rs[0].OK || !strings.Contains(rs[0].Text, "기록표") {
			t.Fatal("damaged manifest not distinguished")
		}
	})
	t.Run("disconnect", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			if c, _, err := w.(http.Hijacker).Hijack(); err == nil {
				c.Close()
			}
		}))
		defer srv.Close()
		v := fresh()
		v.Paper.Store.Endpoint = srv.Listener.Addr().String()
		timeout, stop := context.WithTimeout(ctx, 20*time.Second)
		defer stop()
		if rs, err := rescue.Run(timeout, v); err == nil || len(rs) != 0 || calls.Load() == 0 {
			t.Fatal("disconnected recovery")
		}
	})
	t.Run("CLI", func(t *testing.T) {
		exe := filepath.Join(t.TempDir(), "drc.exe")
		if err := exec.CommandContext(ctx, "go", "build", "-o", exe, "../../cmd/drc").Run(); err != nil {
			t.Fatal(err)
		}
		call := func(args ...string) string {
			c := exec.CommandContext(ctx, exe, append([]string{"rescue", "--paper", "-", "--engine", o.eng}, args...)...)
			c.Stdin = bytes.NewReader(sheet.JSON())
			c.Env = append(os.Environ(), "DRC_HOME="+t.TempDir())
			out, e := c.CombinedOutput()
			for _, v := range []string{sheet.AccessKey, sheet.SecretKey, sheet.Password} {
				if v != "" && bytes.Contains(out, []byte(v)) {
					t.Fatal("disclosed recovery data")
				}
			}
			if e != nil {
				t.Fatal("recovery command failed", e)
			}
			return string(out)
		}
		if !strings.Contains(call("--list"), run.Snapshot) {
			t.Fatal("missing candidate")
		}
		into := fresh().Into
		call("--snapshot", run.Snapshot, "--into", into)
		// 같은 출력에 다시 시도해 이미 복원된 자료를 덮지 않는지 확인한다.
		marker := filepath.Join(into, "기존")
		must(t, os.WriteFile(marker, []byte("preserve"), 0600))
		cmd := exec.CommandContext(ctx, exe, "rescue", "--engine", o.eng, "--paper", "-", "--snapshot", run.Snapshot, "--into", into)
		cmd.Stdin = bytes.NewReader(sheet.JSON())
		if cmd.Run() == nil {
			t.Fatal("existing destination accepted")
		}
		untouched, e := os.ReadFile(marker)
		if e != nil || string(untouched) != "preserve" {
			t.Fatal("changed existing destination")
		}
		var matches int
		must(t, filepath.WalkDir(into, func(p string, d os.DirEntry, e error) error {
			if e != nil || d.Name() != "처음.bin" {
				return e
			}
			b, e := os.ReadFile(p)
			if e == nil && bytes.Equal(b, data) {
				matches++
			}
			return e
		}))
		if matches != 1 {
			t.Fatal("missing CLI recovery")
		}
	})
	t.Run("lost-object", func(t *testing.T) {
		c := s3.New(sheet.Store.Repo(), sheet.Secrets())
		defer c.Close()
		var pack string
		must(t, c.List(ctx, "", func(obj s3.Object) error {
			if strings.HasPrefix(obj.Name, "p") && obj.Size > 1<<19 {
				pack = obj.Name
			}
			return nil
		}))
		if pack == "" {
			t.Fatal("no test object")
		}
		hideTestObject(t, q, q.Clean, pack, 204)
		rs, e := rescue.Run(ctx, fresh())
		if e == nil && (len(rs) != 1 || rs[0].OK) {
			t.Fatal("missing pack accepted")
		}
	})
}

type spoiledRecovery struct{ engine.Engine }

func (v spoiledRecovery) Open(ctx context.Context, r engine.Repo, s engine.Secrets, o engine.OpenOpts) (engine.Session, error) {
	x, e := v.Engine.Open(ctx, r, s, o)
	if e != nil {
		return nil, e
	}
	return spoiledSession{x}, nil
}

type spoiledSession struct{ engine.Session }

func (v spoiledSession) Restore(ctx context.Context, id, sub string, d engine.EmptyDir, p engine.Progress) (engine.RestoreStats, error) {
	stats, e := v.Session.Restore(ctx, id, sub, d, p)
	if e == nil {
		m := filepath.Join(d.Path(), drill.ManifestName)
		if st, err := os.Lstat(m); err == nil && st.Mode().IsRegular() {
			e = os.WriteFile(m, []byte("broken"), 0600)
		}
	}
	return stats, e
}
