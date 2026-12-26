package drill

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/manifest"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform"
)

// CompareJob 에는 비밀이 없다. 시험 폴더의 자리와 막혀야 할 일뿐이다.
type CompareJob struct {
	Room  string         `json:"room"`
	Item  string         `json:"item"`
	Probe platform.Probe `json:"probe"`
}

type CompareResult struct {
	Proof   platform.Proof   `json:"proof"`
	Problem string           `json:"problem,omitempty"`
	Detail  string           `json:"detail,omitempty"`
	AsOf    time.Time        `json:"as_of,omitzero"`
	Scope   core.Scope       `json:"scope"`
	Files   core.FileCompare `json:"files"`
	Missing []string         `json:"missing,omitempty"`
	Bytes   int64            `json:"bytes"`
	Seconds float64          `json:"seconds"`
}

// Compare 는 네트워크 없이 되살린 폴더를 원본 기록표와 견준다.
func Compare(ctx context.Context, in io.Reader) (r CompareResult) {
	t0 := time.Now()
	defer func() { r.Seconds = time.Since(t0).Seconds() }()
	fail := func(code string, err error) CompareResult { r.Problem, r.Detail = code, err.Error(); return r }
	var j CompareJob
	if err := json.NewDecoder(in).Decode(&j); err != nil {
		return fail("unknown", errors.New("부탁을 읽지 못했습니다"))
	}
	if r.Proof = j.Probe.Try(); !r.Proof.OK(true) {
		return fail("no_isolation", errors.New(fmt.Sprint(r.Proof.Leaks)))
	}
	t, err := manifest.Read(filepath.Join(j.Room, TruthDir, ManifestName))
	if err != nil {
		return fail("corrupt", err)
	}
	if t.Head.Item != j.Item {
		return fail("corrupt", errors.New("다른 항목의 기록표입니다"))
	}
	r.AsOf, r.Scope = t.Head.AsOf, t.Head.Scope
	if r.Files, r.Missing, r.Bytes, err = t.Compare(ctx, filepath.Join(j.Room, DataDir)); err != nil {
		return fail("unknown", err)
	}
	return r
}
