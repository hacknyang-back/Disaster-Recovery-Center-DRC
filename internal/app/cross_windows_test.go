package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/paper"
)

// 이미 연결해 둔 격리 시험 장치에만 맡긴다. 실행 인수에는 시험용 포트만 보낸다.
// 복구 종이는 표준 입력 한 번으로만 보내고 이쪽의 정답은 건네지 않는다.
func crossRestore(t *testing.T, p paper.Paper, data []byte) {
	t.Helper()
	runner := os.Getenv("DRC_TEST_C7_RUNNER")
	if runner == "" {
		t.Skip("NOT RUN: 승인된 Linux 복구 호스트가 필요합니다")
	}
	host, port, err := net.SplitHostPort(p.Store.Endpoint)
	if !filepath.IsAbs(runner) || err != nil || host != "127.0.0.1" || p.Store.Bucket != "noah-test" || p.Store.Prefix != "noah/test/" {
		t.Fatal("격리 시험 설정을 확인하세요")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, runner, port)
	cmd.Stdin = bytes.NewReader(p.JSON())
	reply, err := cmd.Output()
	if err != nil {
		t.Fatal("Linux 시험 장치 실행 실패")
	}
	var got struct {
		OS, Hash string
		Bytes    int
	}
	if json.Unmarshal(reply, &got) != nil || got.OS != "linux" || got.Hash != fmt.Sprintf("%x", sha256.Sum256(data)) || got.Bytes != len(data) {
		t.Fatal("Linux에서 복원한 내용이 다릅니다")
	}
}
