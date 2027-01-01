//go:build noahmeasure

package app

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWindowsModes(t *testing.T) {
	if os.Getenv("DRC_TEST_BROWSER_DIR") == "" {
		t.Skip("NOT RUN: browser")
	}

	b := make([]byte, 64<<20)
	rand.Read(b)

	for _, mode := range []string{"normal", "gentle"} {
		t.Run(mode, func(t *testing.T) {
			q := localMinio(t)
			o := newOffice(t)
			_, err := o.a.setLoad(mode)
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
			meter := startMeter()
			defer meter(stopMeter)
			start := time.Now()
			r := as[core.Run](t, measuredJob(t, o, "backup", map[string]string{"item": seed.Item}).Result)
			far := measureFar(t, o, q, 0)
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
			result := as[Restored](t, measuredJob(t, o, "restore", map[string]string{"item": r.Item, "store": far, "snapshot": r.Snapshot, "parent": t.TempDir()}).Result)
			if !result.OK || result.Files.HashEqual != 1001 {
				t.Fatal("verification")
			}
			report, _ := json.Marshal(meter(active))
			t.Logf("mode=%s copied_ms=%d elapsed_ms=%d metrics=%s", mode, copied.Milliseconds(), time.Since(start).Milliseconds(), report)
		})
	}
}
