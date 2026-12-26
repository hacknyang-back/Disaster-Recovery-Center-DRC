package kopia

import (
	"context"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
)

// CopyTo 는 0.4에서 만든다. 그 전에는 "못 한다"고 분명히 말한다.
func (x *session) CopyTo(context.Context, engine.Repo, engine.Secrets, engine.Limits, engine.Progress) (engine.CopyStats, error) {
	return engine.CopyStats{}, engine.Detail(engine.ErrUnknown, "다른 장소로 복사하는 기능은 0.4에 들어갑니다")
}
