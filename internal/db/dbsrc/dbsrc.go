// Package dbsrc 는 운영 DB에 닿는 문들이 함께 쓰는 말이다. DB의 종류마다 문이 하나씩 있다(pgsrc, mysrc).
package dbsrc

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
)

var (
	// ErrLogBroken 은 서버가 변경 기록을 이미 버린 것이다. 여기서부터 이어 붙일 수 없으므로 전체를 다시 떠야 한다.
	ErrLogBroken = errors.New("변경 기록이 끊겼습니다. 전체를 다시 뜹니다")
	// ErrNoLog 는 마지막으로 담은 뒤에 새로 끝난 작업이 없는 것이다.
	ErrNoLog = errors.New("새로 담을 변경 기록이 없습니다")
)

// Finding 은 연결을 확인하다가 알게 된 것이다. Stop이면 고치기 전에는 백업할 수 없다.
type Finding struct {
	Code string `json:"code"`
	Text string `json:"text"`
	Fix  string `json:"fix,omitempty"` // 관리자가 붙여 넣을 명령
	Stop bool   `json:"stop"`
}

type Info struct {
	Server    core.DBServer
	DataDir   string
	Databases []string
	Closed    []string // 접속을 막아 둔 DB. 사본에는 들어가지만 견줄 수 없다
	Bytes     int64
	SlotKeep  int64 // max_slot_wal_keep_size, MB. -1이면 끝없이 쌓인다
	Confs     map[string]string
}

// Source 는 운영 DB 하나에 닿는 길이다. 읽기와 이름표 남기기만 한다.
// 자리(uint64)는 변경 기록 안의 자리를 커지기만 하는 수로 적은 것이다. 저장소의 이름표에 16진수로 들어간다.
type Source interface {
	Check(ctx context.Context) (Info, []Finding, error)
	// Open 은 dir에 이어 받을 채비를 한다. fresh면 전의 것과 상관없이 새로 시작한다. made가 참이면 전의 기록과 이어지지 않는다.
	Open(ctx context.Context, dir string, fresh bool) (made bool, err error)
	// Leave 는 운영 DB에 남긴 우리 것을 지운다. 못 지우면 사람이 칠 명령을 함께 준다.
	Leave(ctx context.Context) (byHand string, err error)
	Receive(ctx context.Context, dir string) error
	// Watch 는 서버가 언제 어디까지 끝나 있었는지를 ctx가 끝날 때까지 dir에 적는다. 변경 기록에 끝난 때가 적히는 DB는 할 일이 없다.
	// 받기와 따로 돈다. 받기가 끊겨 다시 붙는 동안의 일도 언제 끝났는지 알아야 한다.
	Watch(ctx context.Context, dir string)
	Base(ctx context.Context, in Info, into engine.EmptyDir, fast bool) (notes []string, err error)
	// BaseFrom 은 뜬 폴더를 되살리는 데 필요한 첫 조각이다. 24자이고 뒤 16자가 자리다.
	BaseFrom(root string) (string, error)
	Mark(ctx context.Context, dir string, volatile []string, budget time.Duration, step func(string)) ([]core.Mark, []string, core.MarkTry, error)
	Stamp(ctx context.Context, dir, name string, wait time.Duration) (core.LogHead, error)
	Now(ctx context.Context) (pos uint64, at time.Time, err error)
	Pos(s string) (uint64, error)
	// Collect 는 받아 둔 것을 h가 가리키는 끝까지 into에 모으고, 가장 앞 조각을 준다.
	Collect(dir, into string, h core.LogHead) (from string, err error)
	Linked(ctx context.Context, dir string, last core.LogHead, seal string, h core.LogHead) error
	Seal(dir string, h core.LogHead) (string, error)
	Tail(ctx context.Context, dir string, last core.LogHead, seal string) (core.LogHead, error)
	Trim(dir, from string) error
}

// SecretName 은 그 항목의 DB 비밀번호를 넣어 두는 이름이다.
func SecretName(item string) string { return "db_" + item }

// Fail 은 도구와 서버의 말을 우리 오류의 이름으로 바꾼다. 모르면 모른다고 한다.
func Fail(said string) error {
	for _, k := range []struct {
		say string
		err error
	}{
		{"No space left", engine.ErrFull}, {"Errcode: 28", engine.ErrFull}, {"OS errno 28", engine.ErrFull},
		{"password authentication failed", engine.ErrDenied}, {"no pg_hba.conf entry", engine.ErrDenied}, {"permission denied", engine.ErrDenied},
		{"no password supplied", engine.ErrDenied}, {"Peer authentication failed", engine.ErrDenied}, {"Access denied", engine.ErrDenied},
		{"Connection refused", engine.ErrUnreachable}, {"connection refused", engine.ErrUnreachable}, {"could not connect", engine.ErrUnreachable},
		{"No such file or directory", engine.ErrUnreachable}, {"no such file or directory", engine.ErrUnreachable}, {"timeout expired", engine.ErrUnreachable},
		{"shutting down", engine.ErrUnreachable}, {"starting up", engine.ErrUnreachable}, {"Can't connect to", engine.ErrUnreachable}, {"Lost connection", engine.ErrUnreachable},
		{"server has gone away", engine.ErrUnreachable}, {"i/o timeout", engine.ErrUnreachable}, {"bad connection", engine.ErrUnreachable}, {"invalid connection", engine.ErrUnreachable},
	} {
		if strings.Contains(said, k.say) {
			return k.err
		}
	}
	return engine.ErrUnknown
}

// Named 는 연결하다 난 오류에 우리 이름을 붙인다. 이미 이름이 있으면 그대로 둔다. 서버의 말에는 비밀번호가 들어 있지 않다.
func Named(err error) error {
	if err == nil || engine.Code(err) != "unknown" || errors.Is(err, ErrLogBroken) {
		return err
	}
	if k := Fail(err.Error()); k != engine.ErrUnknown {
		return engine.Detail(k, err.Error())
	}
	return err
}
