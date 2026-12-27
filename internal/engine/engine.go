// Package engine 은 백업 엔진과의 약속이다. 엔진마다 다른 부분은 이 폴더 안에서만 다룬다. 다른 코드는 엔진의 이름을 모른다.
package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// 오류의 이름. contracts/errors.json과 같다.
var (
	ErrPartial       = code("partial", "일부 파일을 읽지 못했습니다")
	ErrWrongPassword = code("wrong_password", "자료 암호가 틀립니다")
	ErrDenied        = code("denied", "열쇠에 권한이 없습니다")
	ErrUnreachable   = code("unreachable", "보관하는 곳에 닿지 않습니다")
	ErrFull          = code("full", "보관하는 곳이 가득 찼습니다")
	ErrCorrupt       = code("corrupt", "보관한 자료가 깨졌습니다")
	ErrConflict      = code("conflict", "두 저장소의 자료 조각이 서로 다릅니다")
	ErrSource        = code("source_changed", "사무실 저장소의 자료 조각이 처음과 달라졌습니다")
	ErrSourceMissing = code("source_missing", "사무실 저장소의 자료 조각이 사라졌습니다")
	ErrRepoExists    = code("repo_exists", "이미 저장소가 있습니다")
	ErrNoRepo        = code("no_repo", "저장소가 없습니다")
	ErrTooNew        = code("too_new", "더 새 형식의 저장소입니다")
	ErrEngineChanged = code("engine_changed", "엔진 파일이 정해 둔 것과 다릅니다")
	ErrNotEmpty      = code("not_empty", "되살릴 폴더가 비어 있지 않거나 링크입니다")
	ErrUnknown       = code("unknown", "까닭을 나누지 못한 오류입니다")
)

type codeError struct{ code, text string }

func (e *codeError) Error() string { return e.text }
func code(c, t string) error       { return &codeError{c, t} }

// Code 는 오류의 이름이다. 모르는 오류는 unknown이다. 성공으로 넘기지 않는다.
func Code(err error) string {
	var c *codeError
	if errors.As(err, &c) {
		return c.code
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return "interrupted"
	}
	return "unknown"
}

// Detail 은 엔진이 한 말의 끝부분을 붙인다. 화면의 "자세히"에만 나온다. 비밀은 부르는 쪽이 먼저 지운다.
func Detail(err error, tail string) error {
	if len(tail) > 4096 {
		tail = tail[len(tail)-4096:]
	}
	return fmt.Errorf("%w\n%s", err, tail)
}

// Secret 은 화면이나 로그에 찍어도 값이 나오지 않는다.
type Secret struct{ v string }

func NewSecret(v string) Secret             { return Secret{v} }
func (s Secret) Reveal() string             { return s.v }
func (s Secret) Empty() bool                { return s.v == "" }
func (Secret) String() string               { return "[가림]" }
func (Secret) GoString() string             { return "[가림]" }
func (Secret) Format(f fmt.State, _ rune)   { _, _ = f.Write([]byte("[가림]")) }
func (Secret) MarshalJSON() ([]byte, error) { return []byte(`"[가림]"`), nil }

type Secrets struct {
	Password  Secret // 자료 암호
	AccessKey string // 열쇠의 이름. 비밀은 아니다
	SecretKey Secret
}

// Repo 는 저장소 자리다. Path(폴더)나 Bucket(S3) 가운데 하나를 쓴다.
type Repo struct {
	Path     string
	Endpoint string // http:// 를 뺀 주소
	Bucket   string
	Prefix   string // "/"로 끝난다
	Region   string
	Insecure bool
}

func (r Repo) S3() bool { return r.Bucket != "" }

type Info struct {
	Name, Version, SHA256, Path string
}

type Engine interface {
	Info(ctx context.Context) (Info, error)              // 파일의 SHA-256까지 확인한다
	Create(ctx context.Context, r Repo, s Secrets) error // 이미 있으면 ErrRepoExists. 덮지 않는다
	Open(ctx context.Context, r Repo, s Secrets, o OpenOpts) (Session, error)
}

type OpenOpts struct {
	ReadOnly bool
	At       time.Time // 비어 있지 않으면 그 시각의 모습. ReadOnly여야 한다
	CacheDir string    // 시험은 언제나 새 빈 폴더. 비우면 세션과 함께 사라지는 폴더
}

type Session interface {
	Backup(ctx context.Context, b BackupSpec, p Progress) (Snapshot, error)
	List(ctx context.Context) ([]Snapshot, error)
	// Restore 는 사본을 빈 폴더에 푼다. sub가 폴더면 그 안의 것을, 파일이면 그 파일 하나를 into 바로 안에 둔다
	Restore(ctx context.Context, id string, sub string, into EmptyDir, p Progress) (RestoreStats, error)
	VerifyPart(ctx context.Context, part, of int) (VerifyResult, error)                       // 차례로 실제로 읽는다. 무작위가 아니다
	Whole(ctx context.Context, ids []string) error                                            // 이 사본들이 쓰는 조각이 모두 있는지. 자료를 읽지는 않는다
	CopyTo(ctx context.Context, dst Repo, s Secrets, l Limits, p Progress) (CopyStats, error) // 절대 지우거나 덮지 않는다
	Prune(ctx context.Context, keep KeepRule) (PruneStats, error)                             // 사무실 저장소에서만
	Close() error                                                                             // 임시 설정과 열쇠를 지운다
}

type BackupSpec struct {
	ReadFrom string            // 실제로 읽을 절대 경로. Windows에서는 VSS 사본 안의 경로
	RecordAs string            // 사본에 적을 이름. "/항목번호"
	Exclude  []string          // 빼는 것. ReadFrom에서 본 상대 경로
	Tags     map[string]string // 항목 번호, 종류
	Rehash   bool              // 크기와 시각이 같아도 모두 다시 읽는다
}

type Snapshot struct {
	ID       string
	RecordAs string
	Tags     map[string]string
	Start    time.Time
	End      time.Time
	Files    int64
	Bytes    int64
	Failed   int64 // 읽지 못한 수
	Excluded int64 // 엔진이 뺀 수. 우리가 빼라고 한 것보다 많으면 부르는 쪽이 의심한다
}

type RestoreStats struct{ Files, Bytes int64 }
type VerifyResult struct{ Checked, Bad int64 }
type CopyStats struct {
	Blobs, Bytes, Already int64
	Heads                 map[string][]byte // 저장소의 머리 파일. 완료 표시 옆에 한 벌 더 둔다
}
type PruneStats struct{ Removed int64 }
type Limits struct {
	UploadBytesPerSec int64
	Seen              string                // 지난 복사 때 본 조각의 이름, 크기, 시각을 적어 두는 파일. 자료 조각은 한 번 만들면 바뀌지 않아야 한다
	Urgent            func() [][2]time.Time // 먼저 보낼 것(변경 기록)을 담던 때들. 복사하는 도중에 늘어나면 끼워 넣는다
}
type KeepRule struct {
	Daily, Weekly, Monthly int
	Always                 []string // 규칙과 상관없이 남길 사본. 되살려 본 사본이 여기에 든다
}

// Progress 는 1초에 두 번을 넘지 않게 부른다. 전체를 모르면 total은 0이다.
type Progress func(done, total int64)

// EmptyDir 는 비어 있는 것을 확인한 폴더다. NewEmptyDir로만 만들 수 있어서 운영 경로를 실수로 넘길 수 없다.
type EmptyDir struct{ path string }

func (d EmptyDir) Path() string { return d.path }

// NewEmptyDir 는 폴더가 없으면 만들고, 있으면 비었고 링크가 아닌지 확인한다.
func NewEmptyDir(path string) (EmptyDir, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return EmptyDir{}, fmt.Errorf("%w: 절대 경로가 아닙니다", ErrNotEmpty)
	}
	if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return EmptyDir{}, err
	}
	st, err := os.Lstat(path)
	if err != nil {
		return EmptyDir{}, err
	}
	if !st.IsDir() { // 링크도 여기서 걸린다
		return EmptyDir{}, fmt.Errorf("%w: %s", ErrNotEmpty, path)
	}
	ents, err := os.ReadDir(path)
	if err != nil {
		return EmptyDir{}, err
	}
	if len(ents) > 0 {
		return EmptyDir{}, fmt.Errorf("%w: %s", ErrNotEmpty, path)
	}
	return EmptyDir{path}, nil
}

// Recheck 는 되살리기 바로 앞에서 한 번 더 본다. 만든 뒤에 누가 채웠을 수 있다.
func (d EmptyDir) Recheck() error {
	if d.path == "" {
		return ErrNotEmpty
	}
	_, err := NewEmptyDir(d.path)
	return err
}
