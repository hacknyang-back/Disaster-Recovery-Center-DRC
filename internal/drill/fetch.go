// Package drill 은 시험 칸 안에서 도는 두 프로그램의 속이다. 어디에 되살릴지 받는 칸도, 운영에 닿는 주소를 받는 칸도 없다.
package drill

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine/kopia"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform"
)

// 시험 칸 안의 정해진 자리.
const (
	DataDir      = "data"  // 되살린 자료
	TruthDir     = "truth" // 원본 기록표와 설정
	ManifestName = "manifest.gz"
	TargetName   = "target.json"
	LedgerName   = "ledger.jsonl"
)

// FetchJob 은 표준 입력으로만 받는다. 비밀이 들어 있으므로 찍지 않는다.
type FetchJob struct {
	EnginePath   string         `json:"engine_path"`
	EngineSHA256 string         `json:"engine_sha256,omitempty"`
	Repo         engine.Repo    `json:"repo"`
	Password     string         `json:"password"`
	AccessKey    string         `json:"access_key,omitempty"`
	SecretKey    string         `json:"secret_key,omitempty"`
	At           time.Time      `json:"at,omitzero"` // 공격 전으로 열 시각
	Snapshot     string         `json:"snapshot"`
	Log          string         `json:"log,omitempty"` // DB: 함께 받을 변경 기록 사본
	Room         string         `json:"room"`
	Probe        platform.Probe `json:"probe"`
	NoNetwork    bool           `json:"no_network"`
}

type FetchResult struct {
	Proof   platform.Proof `json:"proof"`
	Problem string         `json:"problem,omitempty"` // 오류의 이름
	Detail  string         `json:"detail,omitempty"`
	Seconds float64        `json:"seconds"`
}

// Fetch 는 막혀야 할 일을 먼저 해 보고, 모두 막혔을 때만 빈 캐시로 저장소를 열어 정해진 자리에 되살린다.
func Fetch(ctx context.Context, in io.Reader) (r FetchResult) {
	t0 := time.Now()
	defer func() { r.Seconds = time.Since(t0).Seconds() }()
	fail := func(err error) FetchResult {
		r.Problem, r.Detail = engine.Code(err), err.Error()
		return r
	}
	var j FetchJob
	if err := json.NewDecoder(in).Decode(&j); err != nil {
		return fail(errors.New("부탁을 읽지 못했습니다"))
	}
	if r.Proof = j.Probe.Try(); !r.Proof.OK(j.NoNetwork) {
		r.Problem, r.Detail = "no_isolation", fmt.Sprint(r.Proof.Leaks)
		return r
	}
	tmp := filepath.Join(j.Room, "engine")
	defer os.RemoveAll(tmp)
	e := kopia.Engine{Path: j.EnginePath, TempDir: tmp, SHA256: j.EngineSHA256}
	x, err := e.Open(ctx, j.Repo, engine.Secrets{Password: engine.NewSecret(j.Password), AccessKey: j.AccessKey, SecretKey: engine.NewSecret(j.SecretKey)},
		engine.OpenOpts{ReadOnly: true, At: j.At})
	if err != nil {
		return fail(err)
	}
	defer x.Close()
	return fetchInto(ctx, x, j, r, fail)
}

func fetchInto(ctx context.Context, x engine.Session, j FetchJob, r FetchResult, fail func(error) FetchResult) FetchResult {
	all, err := x.List(ctx)
	if err != nil {
		return fail(err)
	}
	if !slices.ContainsFunc(all, func(s engine.Snapshot) bool { return s.ID == j.Snapshot }) {
		return fail(fmt.Errorf("%w: 저장소에 이 사본이 없습니다", engine.ErrCorrupt))
	}
	truth := ""
	for _, s := range all {
		if s.Tags["for"] == j.Snapshot {
			truth = s.ID
		}
	}
	if truth == "" {
		return fail(fmt.Errorf("%w: 이 사본의 원본 기록표가 저장소에 없습니다", engine.ErrCorrupt))
	}
	get := func(id, dir string) error {
		d, err := engine.NewEmptyDir(filepath.Join(j.Room, dir))
		if err != nil {
			return err
		}
		_, err = x.Restore(ctx, id, "", d, nil)
		return err
	}
	if err := get(truth, TruthDir); err != nil {
		return fail(err)
	}
	if err := get(j.Snapshot, DataDir); err != nil {
		return fail(err)
	}
	if j.Log != "" {
		if err := get(j.Log, LogDir); err != nil {
			return fail(err)
		}
	}
	return r
}
