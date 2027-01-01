package app

import (
	"context"
	"fmt"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/manifest"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/workload"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestLateReplacementDuringMetadata(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "자료")
	at := time.Now().Add(-time.Hour)
	putFile := func(data string) { must(t, os.WriteFile(p, []byte(data), 0600)); must(t, os.Chtimes(p, at, at)) }
	putFile("abc")
	tb, _, e := manifest.Build(t.Context(), root, core.ManifestHead{Scope: core.Scope{Path: root}, AsOf: time.Now()}, manifest.Options{})
	must(t, e)
	must(t, tb.Settle(t.Context(), root, nil))
	if len(tb.Entries) != 1 || tb.Entries[0].Chg == 0 || tb.Entries[0].Hash == "" {
		t.Fatal("NTFS fixture")
	}
	time.Sleep(25 * time.Millisecond)
	must(t, os.Remove(p))
	putFile("xyz")
	trueSizes(tb, root, root)
	if tb.Entries[0].Why != manifest.WhyChanging || tb.Entries[0].Hash != "" {
		t.Fatal("same-size replacement passed final file check")
	}
}

func TestParallelAttributesStayInOrder(t *testing.T) {
	root := t.TempDir()
	// 두 묶음의 경계에서 스트림이 하나뿐인 동일 권한 파일들을 섞는다.
	for i := 0; i < 259; i++ {
		p := filepath.Join(root, fmt.Sprintf("doc-%03d", i))
		must(t, os.WriteFile(p, []byte("data"), 0600))
		if i == 255 {
			must(t, os.WriteFile(p+":note", []byte("fixture"), 0600))
		}
	}
	tb, _, err := manifest.Build(t.Context(), root, core.ManifestHead{Scope: core.Scope{Path: root}, AsOf: time.Now()}, manifest.Options{})
	must(t, err)
	serial := workload.With(t.Context(), workload.Settings{Gentle: true})
	want := inspectAttributes(serial, root, tb)
	if want.Streams != 1 || want.Digest == "" || len(tb.Entries) != 259 {
		t.Fatal("합성 자료 속성")
	}
	for _, n := range []int{2, 4} {
		c := workload.With(t.Context(), workload.Settings{ProbeWorkers: n})
		if got := inspectAttributes(c, root, tb); !reflect.DeepEqual(got, want) {
			t.Fatal("작업자 수에 따라 속성 또는 순서가 달라짐", n)
		}
	}
	ctx, stop := context.WithCancel(t.Context())
	stop()
	if got := inspectAttributes(ctx, root, tb); got.Digest != "" {
		t.Fatal("취소한 속성 확인이 완료됨")
	}
}
