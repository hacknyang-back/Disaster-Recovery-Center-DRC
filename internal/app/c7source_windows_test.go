package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine/kopia"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/paper"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/rescue"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/packaging/windows/c7/fixture"
)

// Linux가 새 저장소를 만들어 전송한다. Linux를 닫은 뒤에야 Windows에서 연다.
func TestC7LinuxSource(t *testing.T) {
	runner := os.Getenv("DRC_TEST_C7_SOURCE")
	if runner == "" {
		t.Skip("NOT RUN: 전용 Linux 송신기 필요")
	}
	q := localMinio(t)
	host, port, err := net.SplitHostPort(q.Endpoint)
	if !filepath.IsAbs(runner) || err != nil || host != "127.0.0.1" || q.Bucket != "noah-test" || q.Prefix != "noah/test/" {
		t.Fatal("전용 시험 저장소가 아님")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 7*time.Minute)
	defer cancel()
	place := paper.Place{Kind: "s3", Endpoint: q.Endpoint, Region: q.Region, Bucket: q.Bucket, Prefix: q.Prefix, Insecure: true}
	job := exec.CommandContext(ctx, runner, port, "send")
	request := paper.Paper{Store: place, AccessKey: q.Up.Access, SecretKey: q.Up.Secret}
	job.Stdin = bytes.NewReader(request.JSON())
	raw, err := job.Output()
	if err != nil {
		t.Fatal("Linux 합성 사본 생성 실패")
	}
	var reply struct {
		OS    string
		Sheet paper.Paper
		Tree  []fixture.Entry
	}
	if json.Unmarshal(raw, &reply) != nil || reply.OS != "linux" || len(reply.Tree) != 11 || reply.Sheet.Password == "" || reply.Sheet.AccessKey != "" || reply.Sheet.SecretKey != "" {
		t.Fatal("Linux 송신기 응답 오류")
	}
	p := reply.Sheet
	p.Store, p.AccessKey, p.SecretKey = place, q.Read.Access, q.Read.Secret
	e := kopia.Engine{Path: os.Getenv("DRC_TEST_KOPIA"), TempDir: t.TempDir()}
	results, err := rescue.Run(ctx, rescue.Options{Paper: p, Engine: e, Into: filepath.Join(t.TempDir(), "restore")})
	if err != nil || len(results) != 1 || !results[0].OK || results[0].Files.Total != 5 || results[0].Files.HashEqual != 5 {
		t.Fatal("Windows에서 Linux 사본을 검산하지 못했습니다")
	}
	got, err := fixture.Tree(results[0].Path)
	must(t, err)
	compareC7(t, reply.Tree, got, "windows")
}
