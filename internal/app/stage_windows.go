package app

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/drill"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine/kopia"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/proc"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/s3"
)

// AppContainer는 네트워크를 허용해도 같은 PC의 S3에 닿지 못한다.
// 이때만 별도의 빈 곳에 받아서 읽기 전용으로 붙인다. 사무실 저장소는 계속 가린다.
type windowsDrill struct {
	platform.Platform
	engine kopia.Engine
}

func (w windowsDrill) Sandbox(ctx context.Context, s platform.SandboxSpec) (out proc.Result, failure error) {
	if !s.Network || filepath.Base(s.Program) != "drc-fetch" {
		return w.Platform.Sandbox(ctx, s)
	}
	var j drill.FetchJob
	if err := json.Unmarshal(s.Stdin, &j); err != nil {
		return proc.Result{}, err
	}
	if !needsStage(j.Repo) {
		return w.Platform.Sandbox(ctx, s)
	}
	tmp, err := os.MkdirTemp(w.engine.TempDir, "remote-"+w.engine.TempTag)
	if err != nil {
		return proc.Result{}, err
	}
	defer func() {
		if err := removeAll(tmp); err != nil && failure == nil {
			failure = fmt.Errorf("임시 사본을 정리하지 못했습니다. 노아를 다시 시작하세요")
		}
	}()
	into, err := engine.NewEmptyDir(filepath.Join(tmp, "repo"))
	if err != nil {
		return proc.Result{}, err
	}
	sec := engine.Secrets{Password: engine.NewSecret(j.Password), AccessKey: j.AccessKey, SecretKey: engine.NewSecret(j.SecretKey)}
	if err := w.engine.StageS3(ctx, j.Repo, sec, j.At, into); err != nil {
		return proc.Result{}, err
	}
	door, visits, closeDoor, err := platform.OpenDoor()
	if err != nil {
		return proc.Result{}, fmt.Errorf("%w: %v", platform.ErrNoIsolation, err)
	}
	defer closeDoor()
	j.Repo = engine.Repo{Path: drill.InStore}
	j.AccessKey, j.SecretKey, j.At = "", "", time.Time{}
	j.NoNetwork, j.Probe.Door = true, door
	j.Probe.DenyWrite = append(j.Probe.DenyWrite, drill.InStore)
	s.Probe, s.Network = j.Probe, false
	s.ReadOnly = append(s.ReadOnly, platform.Bind{Host: into.Path(), In: drill.InStore})
	s.Stdin, err = json.Marshal(j)
	if err != nil {
		return proc.Result{}, err
	}
	result, err := w.Platform.Sandbox(ctx, s)
	if visits() > 0 {
		return proc.Result{}, platform.ErrNoIsolation
	}
	return result, err
}

func needsStage(r engine.Repo) bool {
	host, _, err := net.SplitHostPort(r.Endpoint)
	if err != nil {
		host = r.Endpoint
	}
	return r.S3() && (host == "localhost" || net.ParseIP(host).IsLoopback())
}

// 원본 기록과 원격 객체의 크기는 외부 입력이다. 더하다 넘치면 거절한다.
// 작은 파일, 색인과 캐시에 쓸 여유도 남긴다.
func estimateSpace(restore, stage, free int64) (string, error) {
	full := problem(core.ProbNoSpace)
	if min(restore, stage, free) < 0 || restore > math.MaxInt64-stage {
		return "", full
	}
	total := restore + stage
	reserve := total/10 + 256<<20
	if total > math.MaxInt64-reserve {
		return "", full
	}
	const mib = 1 << 20
	mb := func(n int64) float64 { return float64(n) / mib }
	text := fmt.Sprintf("복원 %.1f MiB · 임시 사본 %.1f MiB · 여유분 포함 %.1f MiB 필요 · 남은 공간 %.1f MiB", mb(restore), mb(stage), mb(total+reserve), mb(free))
	if free < total+reserve {
		return text, fmt.Errorf("%w. %s. 빈 공간을 확보하거나 더 큰 디스크를 선택하세요", full, text)
	}
	return text, nil
}
func (w windowsDrill) RestoreSpace(parent string, size int64) (string, error) {
	free, err := w.FreeBytes(parent)
	if err != nil {
		return "", fmt.Errorf("복원할 곳의 빈 공간을 확인하지 못했습니다. 폴더와 권한을 확인하세요")
	}
	return estimateSpace(size, 0, free)
}
func (w windowsDrill) DrillSpace(ctx context.Context, r engine.Repo, sec engine.Secrets, at time.Time, size int64) (string, error) {
	if !needsStage(r) {
		return "", nil
	}
	c := s3.New(r, sec)
	defer c.Close()
	var stage int64
	list := c.List
	if !at.IsZero() {
		list = c.Versions
	}
	err := list(ctx, "", func(o s3.Object) error {
		// 과거 시점은 현재 목록에 없는 조각도 필요하다. 해당 시각까지의 합으로 넉넉히 잡는다.
		if o.Hidden || !at.IsZero() && o.Mod.After(at) {
			return nil
		}
		if o.Size < 0 || stage > math.MaxInt64-o.Size {
			return problem(core.ProbNoSpace)
		}
		stage += o.Size
		return nil
	})
	if err != nil {
		return "", err
	}
	free, err := w.FreeBytes(w.engine.TempDir)
	if err != nil {
		return "", fmt.Errorf("시험용 임시 폴더의 빈 공간을 확인하지 못했습니다")
	}
	return estimateSpace(size, stage, free)
}
