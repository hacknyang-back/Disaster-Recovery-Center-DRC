// Package contracts 는 두 자리(리눅스와 Windows)가 함께 지키는 약속이다: 자료 모양, 좋은 예와 나쁜 예, 오류 이름.
package contracts

import (
	"embed"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
)

//go:embed schema examples errors.json
var Files embed.FS

// Types 는 형식 이름과 Go의 형이다. 자료 모양(schema/)은 여기서 만든다.
var Types = map[string]any{
	core.FormatTarget:   core.Target{},
	core.FormatRun:      core.Run{},
	core.FormatDrill:    core.Drill{},
	core.FormatCheck:    core.Check{},
	core.FormatManifest: core.ManifestHead{},
	core.FormatDone:     core.Done{},
	core.FormatPlan:     core.Plan{},
	core.FormatExercise: core.Exercise{},
}
