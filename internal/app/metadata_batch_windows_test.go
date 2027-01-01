package app

import (
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/manifest"
	"os"
	"path/filepath"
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
