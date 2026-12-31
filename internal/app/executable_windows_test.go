//go:build noahmeasure

package app

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestWindowsExecutable(t *testing.T) {
	base := os.Getenv("DRC_TEST_BROWSER_DIR")
	old := os.Getenv("DRC_TEST_OLD_EXE")
	if !filepath.IsAbs(base) || !filepath.IsAbs(old) {
		t.Skip("NOT RUN: 브라우저, 실행 파일과 v0.3.0 시험용 빌드가 필요함")
	}
	q := localMinio(t)
	cfg := struct {
		Dir, Old, Bin, Engine string
		Far                   FarSpec
	}{t.TempDir(), old, base, os.Getenv("DRC_TEST_KOPIA"), q}
	b, err := json.Marshal(cfg)
	must(t, err)
	cmd := exec.CommandContext(t.Context(), "node", filepath.Join("..", "..", "packaging", "windows", "screen", "remote.cjs"))
	cmd.Stdin = bytes.NewReader(b)
	timer := startMeter()
	out, err := cmd.Output()
	measured, _ := json.Marshal(timer(stopMeter))
	t.Logf("stage=%s metrics=%s", out, measured)
	if err != nil {
		t.Fatal("실행 파일과 화면 시험 실패")
	}
}
