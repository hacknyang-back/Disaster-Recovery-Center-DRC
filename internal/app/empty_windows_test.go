package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine/kopia"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/rescue"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	_, sheet, err := o.a.MakePaper("")
	must(t, err)
	o.stop()
	for _, path := range []string{src, repo, o.dir} {
		must(t, os.Rename(path, filepath.Join(t.TempDir(), "offline")))
	}
	t.Setenv("DRC_HOME", t.TempDir())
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
}
