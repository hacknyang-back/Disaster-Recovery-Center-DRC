package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/drill"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine/kopia"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/proc"
)

// AppContainer는 네트워크를 허용해도 같은 PC의 S3에 닿지 못한다.
// 이때만 별도의 빈 곳에 받아서 읽기 전용으로 붙인다. 사무실 저장소는 계속 가린다.
type windowsDrill struct {
	platform.Platform
	engine kopia.Engine
}

func (w windowsDrill) Sandbox(ctx context.Context, s platform.SandboxSpec) (proc.Result, error) {
	if !s.Network || filepath.Base(s.Program) != "drc-fetch" {
		return w.Platform.Sandbox(ctx, s)
	}
	var j drill.FetchJob
	if err := json.Unmarshal(s.Stdin, &j); err != nil {
		return proc.Result{}, err
	}
	host, _, err := net.SplitHostPort(j.Repo.Endpoint)
	if err != nil {
		host = j.Repo.Endpoint
	}
	if !j.Repo.S3() || (host != "localhost" && !net.ParseIP(host).IsLoopback()) {
		return w.Platform.Sandbox(ctx, s)
	}
	tmp, err := os.MkdirTemp(w.engine.TempDir, "remote-")
	if err != nil {
		return proc.Result{}, err
	}
	defer removeAll(tmp)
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
