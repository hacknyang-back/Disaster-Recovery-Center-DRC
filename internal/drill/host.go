package drill

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform"
)

// 칸 안에서 부르는 이름. 바깥의 경로는 칸 안에 나타나지 않는다.
const (
	InRoom   = "/drc/room"
	InStore  = "/drc/store"
	InEngine = "/drc/engine"
	inPG     = "/drc/pg"
	inTools  = "/drc/tool"
)

// Host 는 칸 밖에서 시험 프로그램을 켜는 쪽이다.
type Host struct {
	Plat     platform.Platform
	Programs string // drc-fetch와 drc-drill이 있는 폴더
}

// Run 은 시험 칸에서 프로그램 하나를 켜고 답을 읽는다. 문을 하나 띄워 네트워크가 정말 끊겼는지도 보게 한다.
func (h Host) Run(ctx context.Context, program, room string, ro []platform.Bind, network bool, p *platform.Probe, job func() any, out any) error {
	visits := func() int { return 0 }
	if !network {
		door, v, shut, err := platform.OpenDoor()
		if err != nil {
			return fmt.Errorf("%w: %v", platform.ErrNoIsolation, err)
		}
		defer shut()
		p.Door, visits = door, v
	}
	in, err := json.Marshal(job())
	if err != nil {
		return err
	}
	r, err := h.Plat.Sandbox(ctx, platform.SandboxSpec{Program: filepath.Join(h.Programs, program), Stdin: in, ReadOnly: ro, Writable: []platform.Bind{{Host: room, In: InRoom}}, Network: network, Probe: *p})
	if err != nil {
		return err
	}
	if visits() > 0 { // 안에서 한 말과 상관없이, 밖에서 띄운 문에 누가 왔으면 네트워크가 끊기지 않은 것이다
		return fmt.Errorf("%w: 시험 칸에서 네트워크에 닿았습니다", platform.ErrNoIsolation)
	}
	if r.Code != 0 || r.Over || json.Unmarshal(r.Stdout, out) != nil {
		return engine.Detail(engine.ErrUnknown, "시험 프로그램의 답을 읽지 못했습니다\n"+r.Stderr)
	}
	return nil
}

// BindDB 는 DB 프로그램과 백업 도구를 칸 안에 붙이는 방법이다. 배포판이 깐 것(/usr 아래)은 칸에 이미 보인다. tool은 비어 있을 수 있다.
func BindDB(bin, tool string) (inBin, inTool string, ro []platform.Bind, err error) {
	one := func(dir, at string) (string, error) {
		real, err := filepath.EvalSymlinks(dir)
		if err != nil {
			return "", errors.New("DB 프로그램 폴더가 없습니다: " + dir)
		}
		if strings.HasPrefix(real, "/usr/") {
			return real, nil
		}
		up := filepath.Dir(real)
		home, err := os.UserHomeDir()
		if err == nil {
			home, err = filepath.EvalSymlinks(home)
		}
		if err == nil && (home == up || strings.HasPrefix(home, strings.TrimSuffix(up, "/")+"/")) { // 옆의 lib까지 보여야 하므로 한 층 위를 붙인다. 그것이 집이면 집이 통째로 보인다
			return "", errors.New("DB 프로그램 폴더의 바로 위가 집 폴더입니다. 새 폴더를 만들어 그 안에 풀어 주세요: " + dir)
		}
		ro = append(ro, platform.Bind{Host: up, In: at})
		return filepath.Join(at, filepath.Base(real)), nil
	}
	if inBin, err = one(bin, inPG); err != nil || tool == "" {
		return
	}
	inTool, err = one(tool, inTools)
	return
}
