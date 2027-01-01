package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/packaging/windows/c7/fixture"
	"golang.org/x/sys/windows"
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
func crossRestore(t *testing.T, p paper.Paper, data []byte, src string) {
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
	checkReply(t, exec.CommandContext(ctx, runner, port), p, data, "linux", src)
}

// 수신기가 실제 복구 종이만 받아 새 작업 폴더에서 파일을 여는지 확인한다.
// 이 결과가 다른 운영체제에서의 복원을 대신하지 않는다.
func localReceiver(t *testing.T, p paper.Paper, data []byte, src string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	bin := filepath.Join(t.TempDir(), "c7.exe")
	if err := exec.CommandContext(ctx, "go", "build", "-o", bin, "../../packaging/windows/c7").Run(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, bin)
	cmd.Env = append(os.Environ(), "DRC_TEST_C7_PORT=", "DRC_HOME="+t.TempDir())
	checkReply(t, cmd, p, data, "windows", src)
}

func checkReply(t *testing.T, cmd *exec.Cmd, p paper.Paper, data []byte, wantOS, src string) {
	t.Helper()
	cmd.Stdin = bytes.NewReader(p.JSON())
	reply, err := cmd.Output()
	if err != nil {
		t.Fatal(wantOS, "시험 장치 실행 실패")
	}
	var got struct {
		OS, Hash string
		Bytes    int
		Tree     []fixture.Entry
	}
	if json.Unmarshal(reply, &got) != nil || got.OS != wantOS || got.Hash != fmt.Sprintf("%x", sha256.Sum256(data)) || got.Bytes != len(data) {
		t.Fatal(wantOS, "복원한 내용이 다릅니다")
	}
	want, e := fixture.Tree(src)
	must(t, e)
	compareC7(t, want, got.Tree, wantOS)
}

func compareC7(t *testing.T, want, got []fixture.Entry, wantOS string) {
	t.Helper()
	if len(got) != len(want) || len(want) < 10 {
		t.Fatal("폴더 또는 파일 수")
	}
	var dirs, subTick int
	times, perm, modes, extra, unknown := 0, 0, 0, 0, 0
	for i, w := range want {
		v := got[i]
		if v.Modified != w.Modified {
			times++
			if v.Dir {
				dirs++
			} else if d := v.Modified - w.Modified; d > -100 && d < 100 {
				subTick++
			}
		}
		if v.ReadOnly != w.ReadOnly {
			perm++
		}
		if v.Mode != w.Mode {
			modes++
		}
		if w.Extra {
			if !v.StreamsKnown {
				unknown++
			} else if !v.Extra {
				extra++
			}
		}
		if wantOS == "windows" && (!v.StreamsKnown || v.Extra && !w.Extra) {
			t.Fatal("수신기 스트림 확인 누락")
		}
		v.Mode, v.Extra, v.StreamsKnown = w.Mode, w.Extra, w.StreamsKnown
		v.Modified = w.Modified
		v.ReadOnly = w.ReadOnly
		if v != w {
			t.Fatal("경로·크기·SHA-256 불일치")
		}
	}
	t.Logf("entries=%d modifiedDiff=%d readOnlyDiff=%d permBitsDiff=%d streamsMissing=%d streamsUnknown=%d dirTimeDiff=%d fileDiffUnder100ns=%d", len(want), times, perm, modes, extra, unknown, dirs, subTick)
}

func TestC7RejectJunction(t *testing.T) {
	root := t.TempDir()
	target := t.TempDir()
	link := filepath.Join(root, "link")
	junction(t, link, target)
	for _, start := range []string{root, link} {
		if _, err := fixture.Tree(start); err == nil {
			t.Fatal("정션을 정상 자료로 확인")
		}
	}
}
func TestC7RejectSymlink(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(t.TempDir(), "fixture")
	must(t, os.WriteFile(target, []byte("outside"), 0600))
	if err := os.Symlink(target, filepath.Join(root, "link")); errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) {
		t.Skip("NOT RUN: 합성 심볼릭 링크를 만들 권한 없음")
	} else {
		must(t, err)
	}
	if _, err := fixture.Tree(root); err == nil {
		t.Fatal("링크가 정규 파일로 확인됨")
	}
}
