// C7 시험을 받는 쪽이다. 격리 호스트의 이미 준비된 시험 통로만 사용한다.
// 결과에는 운영체제, 합성 자료의 목록과 SHA-256, 크기, 수정 시각과 읽기 전용 여부만 담는다.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/packaging/windows/c7/fixture"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine/kopia"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/paper"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/rescue"
)

func main() {
	if !receive() {
		fmt.Fprintln(os.Stderr, "C7 복원 시험 실패")
		os.Exit(1)
	}
}
func receive() bool {
	var p paper.Paper
	if json.NewDecoder(io.LimitReader(os.Stdin, 64<<10)).Decode(&p) != nil {
		return false
	}
	host, port, err := net.SplitHostPort(p.Store.Endpoint)
	n, e := strconv.Atoi(port)
	bin := os.Getenv("DRC_TEST_KOPIA")
	if err != nil || e != nil || n < 1024 || n > 65535 || host != "127.0.0.1" || p.Store.Kind != "s3" || p.Store.Bucket != "noah-test" || p.Store.Prefix != "noah/test/" || p.Store.Path != "" || !p.Store.Insecure || p.Password == "" || p.AccessKey == "" || p.SecretKey == "" || !filepath.IsAbs(bin) {
		return false
	}
	if local := os.Getenv("DRC_TEST_C7_PORT"); local != "" {
		v, e := strconv.Atoi(local)
		if e != nil || v < 1024 || v > 65535 {
			return false
		}
		p.Store.Endpoint = net.JoinHostPort(host, strconv.Itoa(v))
	}
	tmp, err := os.MkdirTemp("", "noah-c7-")
	if err != nil {
		return false
	}
	defer os.RemoveAll(tmp)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	results, err := rescue.Run(ctx, rescue.Options{Paper: p, Engine: kopia.Engine{Path: bin, TempDir: tmp}, Into: filepath.Join(tmp, "restored")})
	if err != nil || len(results) != 1 || !results[0].OK || results[0].Files.HashEqual != results[0].Files.Total || results[0].Files.Total < 1 {
		return false
	}
	file := filepath.Join(results[0].Path, "장부.bin")
	info, err := os.Lstat(file)
	if err != nil || !info.Mode().IsRegular() || info.Size() != 1<<20 {
		return false
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return false
	}
	tree, err := fixture.Tree(results[0].Path)
	if err != nil {
		return false
	}
	return json.NewEncoder(os.Stdout).Encode(struct {
		OS, Hash string
		Bytes    int
		Tree     []fixture.Entry
	}{runtime.GOOS, fmt.Sprintf("%x", sha256.Sum256(b)), len(b), tree}) == nil
}
