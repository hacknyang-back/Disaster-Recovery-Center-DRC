package app

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine/kopia"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/rescue"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/s3"
)

func TestWindowsRemote(t *testing.T) {
	q := localMinio(t)
	o := newOffice(t)
	src := filepath.Join(t.TempDir(), "src")
	must(t, os.Mkdir(src, 0700))
	dst := filepath.Join(t.TempDir(), "repo")
	data := make([]byte, 1<<20)
	rand.Read(data)
	const name = "장부.bin"
	must(t, os.WriteFile(filepath.Join(src, name), data, 0600))
	must(t, os.WriteFile(filepath.Join(src, name)+":synthetic", []byte("extra"), 0600))
	deep := filepath.Join(src, "English", "한글 & 기호", strings.Repeat("길", 85), strings.Repeat("길", 19), strings.Repeat("a", 120))
	must(t, os.MkdirAll(filepath.Join(deep, "empty"), 0700))
	for _, n := range []int{0, 17, 8191, 131073} {
		must(t, os.WriteFile(filepath.Join(deep, fmt.Sprintf("문서[%d].bin", n)), data[:n], 0600))
	}
	first := o.job("/api/setup", map[string]string{"folder": src, "store": dst})
	run := as[core.Run](t, first.Result)
	if first.Error != "" || run.Snapshot == "" {
		t.Fatalf("setup: %+v", first)
	}
	var fit struct {
		ID    string
		Check core.CheckValue
	}
	spec := map[string]any{"endpoint": "http://" + q.Endpoint, "region": q.Region, "bucket": q.Bucket, "prefix": q.Prefix, "up": KeyPair{q.Up.Access, rand.Text()}, "read": q.Read, "lock": q.Lock, "kbps": 2048}
	if err := o.web("POST", "/api/far", spec, &fit); err == nil {
		t.Fatal("잘못된 인증이 통과했다")
	}
	if _, ok := o.a.Far(); ok {
		t.Fatal("잘못된 설정을 저장했다")
	}
	spec["up"] = q.Up
	must(t, o.web("POST", "/api/far", spec, &fit))
	if fit.Check.Lock != "indirect" {
		t.Fatalf("잠금: %+v", fit.Check)
	}
	s, ok := o.a.Far()
	if !ok || s.ID != fit.ID || s.UploadKBps != 2048 {
		t.Fatal("설정이 저장되지 않았다")
	}
	good := func(t *testing.T, path string, body any) Job {
		t.Helper()
		j := o.job(path, body)
		if j.Error != "" {
			t.Fatalf("%s: %s %s", path, j.Error, j.Detail)
		}
		return j
	}
	good(t, "/api/far/copy", nil)
	good(t, "/api/far/check", nil)
	good(t, "/api/far/locks", nil)
	_, sheet, err := o.a.MakePaper("")
	must(t, err)
	if sheet.Store.Kind != "s3" {
		t.Fatal("복구 종이에 원격 주소 없음")
	}
	must(t, filepath.WalkDir(o.dir, func(p string, e os.DirEntry, err error) error {
		if err != nil || !e.Type().IsRegular() {
			return err
		}
		b, err := os.ReadFile(p)
		for _, k := range []KeyPair{q.Up, q.Read, q.Lock} {
			if bytes.Contains(b, []byte(k.Secret)) {
				t.Errorf("평문 열쇠: %s", p)
			}
		}
		return err
	}))
	o.stop()
	o.open()
	verify := func(t *testing.T, dir string) {
		t.Helper()
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || !bytes.Equal(data, got) {
			t.Fatalf("내용 불일치: %v", err)
		}
	}
	restore := map[string]string{"item": run.Item, "store": s.ID, "snapshot": run.Snapshot, "parent": t.TempDir()}
	t.Run("C7_Windows", func(t *testing.T) {
		j := good(t, "/api/restore", restore)
		r := as[Restored](t, j.Result)
		if !r.OK {
			t.Fatal(r.Text)
		}
		verify(t, r.Path)
	})
	t.Run("C7_receiver_Windows", func(t *testing.T) { localReceiver(t, sheet, data, src) })
	t.Run("C7_other_OS", func(t *testing.T) { crossRestore(t, sheet, data, src) })
	t.Run("RemoteDrill", func(t *testing.T) {
		j := good(t, "/api/drill", map[string]string{"store": s.ID, "item": run.Item})
		d := as[core.Drill](t, j.Result)
		if !d.Isolation.Proved || !d.From.OfficeHidden || d.Result != core.ResOK {
			t.Fatalf("원격 시험: %+v", d)
		}
	})
	t.Run("C8", func(t *testing.T) {
		hideTestObject(t, q, q.Up, "kopia.repository", 403)
		x, _, err := o.a.open(t.Context(), run.Store)
		must(t, err)
		defer x.Close()
		var pack string
		must(t, filepath.WalkDir(filepath.Join(dst, "p"), func(path string, d os.DirEntry, err error) error {
			if err == nil && strings.HasSuffix(path, ".f") {
				pack = path
			}
			return err
		}))
		original, err := os.ReadFile(pack)
		must(t, err)
		if bytes.Contains(original, data[:64]) {
			t.Fatal("평문 자료 조각")
		}
		must(t, os.WriteFile(pack, []byte("broken"), 0600))
		defer func() { must(t, os.WriteFile(pack, original, 0600)) }()
		_, err = x.CopyTo(t.Context(), repoOf(s), q.Up.secrets(), engine.Limits{}, nil)
		if !errors.Is(err, engine.ErrConflict) {
			t.Fatal("충돌을 찾지 못했다", err)
		}
		verify(t, as[Restored](t, good(t, "/api/restore", restore).Result).Path)
	})
	t.Run("C9", func(t *testing.T) {
		before := time.Now().UTC()
		time.Sleep(1200 * time.Millisecond)
		c := s3.New(repoOf(s), q.Clean.secrets())
		defer c.Close()
		var names []string
		must(t, c.List(t.Context(), "", func(obj s3.Object) error { names = append(names, obj.Name); return nil }))
		if len(names) == 0 {
			t.Fatal("비어 있는 시험 저장소")
		}
		for _, n := range names {
			hideTestObject(t, q, q.Clean, n, 204)
		}
		if j := o.job("/api/restore", restore); j.Error == "" {
			t.Fatal("숨긴 사본이 복구됨")
		}
		o.stop()
		for _, p := range []string{src, dst, o.dir} {
			must(t, os.Rename(p, p+"-offline"))
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Fatal("이전 경로가 열림", p)
			}
		}
		e := kopia.Engine{Path: o.eng, TempDir: t.TempDir()}
		results, err := rescue.Run(t.Context(), rescue.Options{Paper: sheet, Engine: e, Before: before, Into: filepath.Join(t.TempDir(), "restored")})
		must(t, err)
		if len(results) != 1 || !results[0].OK {
			t.Fatalf("지난 판: %+v", results)
		}
		verify(t, results[0].Path)
	})
}
