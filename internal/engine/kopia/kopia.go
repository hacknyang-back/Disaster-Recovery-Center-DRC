// Package kopia 는 Kopia를 따로 켜서 쓰는 어댑터다. 여기 밖의 코드는 Kopia를 모른다.
package kopia

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/workload"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/proc"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/third_party"
)

// noIgnoreFile 은 아무도 쓰지 않을 이름이다. Kopia는 원본 폴더에 .kopiaignore가 있으면 거기 적힌 파일을 말없이 빼고
// 성공이라고 끝난다. 빈 목록으로 두면 기본값(.kopiaignore)으로 돌아가므로, 있을 수 없는 이름으로 바꿔 둔다.
const noIgnoreFile = ".drc-no-such-ignore-file-6b1f0c52e7"

type Engine struct {
	Path    string // 엔진 파일의 절대 경로
	TempTag string // 이 상태 폴더가 만든 임시 설정에만 붙이는 이름표
	TempDir string // 설정 파일(열쇠가 든다)을 잠깐 두는 곳. 0700
	SHA256  string // 비우면 third_party에 정해 둔 값
}

func (e Engine) Info(ctx context.Context) (engine.Info, error) {
	defer workload.Time(ctx, "engine_check_ns")()
	pin := third_party.PinnedEngine()
	want := e.SHA256
	if want == "" {
		want = pin.File.SHA256
	}
	in := engine.Info{Name: pin.Name, Version: pin.Version, Path: e.Path}
	f, err := os.Open(e.Path)
	if err != nil {
		return in, fmt.Errorf("%w: 엔진 파일을 열지 못했습니다", engine.ErrEngineChanged)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return in, err
	}
	in.SHA256 = hex.EncodeToString(h.Sum(nil))
	if want == "" || in.SHA256 != want {
		return in, engine.ErrEngineChanged
	}
	return in, nil
}

type session struct {
	e      Engine
	dir    string // 이 세션의 폴더. Close가 지운다
	repo   engine.Repo
	sec    engine.Secrets
	ro     bool
	closed bool
}

func (e Engine) start(ctx context.Context, r engine.Repo, s engine.Secrets, cache string) (*session, error) {
	if _, err := e.Info(ctx); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(e.TempDir, 0o700); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(e.TempDir, "engine-"+e.TempTag)
	if err != nil {
		return nil, err
	}
	if cache == "" {
		cache = filepath.Join(dir, "cache")
	}
	if err := os.MkdirAll(cache, 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	return &session{e: e, dir: dir, repo: r, sec: s}, nil
}

func (e Engine) Create(ctx context.Context, r engine.Repo, s engine.Secrets) error {
	if r.S3() {
		return fmt.Errorf("%w: 다른 장소에는 복사로만 저장소를 만듭니다", engine.ErrDenied)
	}
	x, err := e.start(ctx, r, s, "")
	if err != nil {
		return err
	}
	defer x.Close()
	if err := os.MkdirAll(r.Path, 0o700); err != nil {
		return classify(err.Error())
	}
	if _, err := x.run(ctx, append([]string{"repository", "create", "filesystem", "--path=" + r.Path}, x.connectFlags("")...)...); err != nil {
		return err
	}
	return x.policy(ctx)
}

// policy 는 말없이 빼거나 지우는 기본 동작을 모두 끈다. 시킨 뒤에는 다시 읽어 정말 그렇게 됐는지 본다.
// 지우기와 더하기를 한 번에 시키면 더한 것까지 지워지므로(그러면 .kopiaignore가 되살아난다) 두 번에 나눠 시킨다.
func (x *session) policy(ctx context.Context) error {
	if x.policyOK(ctx) {
		return nil
	}
	if _, err := x.run(ctx, "policy", "set", "--global", "--no-auto-maintenance", "--clear-dot-ignore", "--clear-ignore"); err != nil {
		return err
	}
	args := []string{"policy", "set", "--global", "--no-auto-maintenance",
		"--add-dot-ignore=" + noIgnoreFile, // 원본 안의 .kopiaignore를 따르지 않는다
		"--ignore-cache-dirs=false",        // CACHEDIR.TAG가 있는 폴더도 백업한다
		"--ignore-file-errors=false",       // 못 읽은 파일을 성공으로 넘기지 않는다
		"--ignore-dir-errors=false", "--one-file-system=false", "--compression=zstd-fastest"}
	for _, k := range []string{"latest", "hourly", "daily", "weekly", "monthly", "annual"} {
		args = append(args, "--keep-"+k+"="+keepAll) // 백업할 때 옛 사본을 저절로 지우지 않는다. 정리는 Prune만 한다
	}
	if _, err := x.run(ctx, args...); err != nil {
		return err
	}
	if !x.policyOK(ctx) {
		return fmt.Errorf("%w: 엔진의 규칙이 시킨 대로 바뀌지 않았습니다", engine.ErrUnknown)
	}
	return nil
}

const keepAll = "1000000"

func (x *session) policyOK(ctx context.Context) bool {
	out, err := x.run(ctx, "policy", "show", "--global", "--json")
	var p struct {
		Retention map[string]any `json:"retention"`
		Files     struct {
			Ignore    []string `json:"ignore"`
			Dot       []string `json:"ignoreDotFiles"`
			CacheDirs *bool    `json:"ignoreCacheDirs"`
			OneFS     *bool    `json:"oneFileSystem"`
			Max       int64    `json:"maxFileSize"`
		} `json:"files"`
		Errors struct {
			File *bool `json:"ignoreFileErrors"`
			Dir  *bool `json:"ignoreDirectoryErrors"`
		} `json:"errorHandling"`
	}
	if err != nil || json.Unmarshal(lastJSON(out), &p) != nil {
		return false
	}
	for _, k := range []string{"keepLatest", "keepHourly", "keepDaily", "keepWeekly", "keepMonthly", "keepAnnual"} {
		if fmt.Sprint(p.Retention[k]) != "1e+06" {
			return false
		}
	}
	off := func(b *bool) bool { return b != nil && !*b }
	return len(p.Files.Ignore) == 0 && slices.Equal(p.Files.Dot, []string{noIgnoreFile}) && p.Files.Max == 0 &&
		off(p.Files.CacheDirs) && off(p.Files.OneFS) && off(p.Errors.File) && off(p.Errors.Dir)
}

func (e Engine) Open(ctx context.Context, r engine.Repo, s engine.Secrets, o engine.OpenOpts) (engine.Session, error) {
	if !o.At.IsZero() && !o.ReadOnly {
		return nil, errors.New("지난 시각으로 열 때는 읽기 전용이어야 합니다")
	}
	x, err := e.start(ctx, r, s, o.CacheDir)
	if err != nil {
		return nil, err
	}
	x.ro = o.ReadOnly
	args := []string{"repository", "connect"}
	if r.S3() {
		args = append(args, "s3", "--bucket="+r.Bucket, "--endpoint="+r.Endpoint, "--region="+r.Region, "--prefix="+r.Prefix)
		if r.Insecure {
			args = append(args, "--disable-tls")
		}
		if !o.At.IsZero() {
			args = append(args, "--point-in-time="+o.At.UTC().Format(time.RFC3339Nano)) // 초를 자르면 그 초에 올라온 마지막 조각이 빠진다
		}
	} else {
		args = append(args, "filesystem", "--path="+r.Path)
	}
	args = append(args, x.connectFlags(o.CacheDir)...)
	if o.ReadOnly {
		args = append(args, "--readonly")
	}
	if _, err := x.run(ctx, args...); err != nil {
		_ = x.Close()
		return nil, err
	}
	if !o.ReadOnly {
		if err := x.policy(ctx); err != nil {
			_ = x.Close()
			return nil, err
		}
	}
	return x, nil
}

func (x *session) connectFlags(cache string) []string {
	if cache == "" {
		cache = filepath.Join(x.dir, "cache")
	}
	// 이 컴퓨터의 이름과 계정을 저장소에 적지 않는다
	return []string{"--cache-directory=" + cache, "--override-hostname=drc", "--override-username=drc", "--no-check-for-updates",
		"--content-cache-size-limit-mb=500", "--metadata-cache-size-limit-mb=500"}
}

// run 은 엔진을 한 번 켠다. 비밀은 환경 변수로만 주고, 명령줄에는 쓰지 않는다.
func (x *session) run(ctx context.Context, args ...string) ([]byte, error) {
	out, _, err := x.run2(ctx, args...)
	return out, err
}

// run2 는 엔진이 곁말(표준 오류)로 한 말도 함께 준다.
func (x *session) run2(ctx context.Context, args ...string) ([]byte, string, error) {
	return x.start1(ctx, proc.Cmd{Args: args})
}

func (x *session) start1(ctx context.Context, c proc.Cmd) ([]byte, string, error) {
	if x.closed {
		return nil, "", errors.New("닫은 세션입니다")
	}
	global := []string{"--config-file=" + filepath.Join(x.dir, "c.json"), "--log-dir=" + filepath.Join(x.dir, "log"),
		"--no-use-keyring", "--no-persist-credentials", "--disable-file-logging", "--disable-content-log", "--no-progress"}
	c.Path, c.Args, c.Dir = x.e.Path, append(global, c.Args...), x.dir
	c.Env = []string{"HOME=" + x.dir, "TMPDIR=" + x.dir, "TZ=UTC", "LC_ALL=C.UTF-8", "KOPIA_CHECK_FOR_UPDATES=false", "SSL_CERT_DIR=/etc/ssl/certs",
		"KOPIA_PASSWORD=" + x.sec.Password.Reveal(), "AWS_ACCESS_KEY_ID=" + x.sec.AccessKey, "AWS_SECRET_ACCESS_KEY=" + x.sec.SecretKey.Reveal()}
	if workload.Get(ctx).Gentle {
		c.Env = append(c.Env, "GOMAXPROCS=1")
	}
	defer workload.Time(ctx, "kopia_ns")()
	watched, stop, lost := whileThere(ctx, x.repo, time.Second)
	r, err := proc.Run(watched, c)
	stop()
	said := x.hide(r.Stderr)
	if (err != nil || r.Code != 0) && ctx.Err() == nil && lost() { // 도중에 사라지면 엔진은 자료가 깨졌다고도 한다. 깨진 것이 아니라 없는 것이다
		return nil, said, errVanished
	}
	if err != nil {
		return nil, said, err
	}
	if r.Over {
		return nil, said, fmt.Errorf("%w: 엔진의 출력이 너무 깁니다", engine.ErrUnknown)
	}
	if r.Code != 0 {
		return r.Stdout, said, classify(said)
	}
	return r.Stdout, said, nil
}

const (
	repoMark = "kopia.repository.f" // 폴더 저장소에 늘 있는 표시 파일
	maxMiss  = 10                   // 공유 폴더가 잠깐 끊긴 것은 엔진이 스스로 견딘다
)

// CheckMarker는 기존 폴더 저장소에 대한 권한 변경보다 먼저 호출한다.
// 표시가 있어도 최종 판정은 암호를 사용해 저장소를 연 결과로 한다.
func CheckMarker(dir string) error {
	st, err := os.Lstat(filepath.Join(dir, repoMark))
	if errors.Is(err, os.ErrNotExist) {
		return engine.ErrNoRepo
	}
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Size() == 0 {
		return engine.ErrNoRepo
	}
	return nil
}

var errVanished = fmt.Errorf("%w: 일하는 도중에 보관하는 폴더가 사라졌습니다", engine.ErrUnreachable)

// whileThere 는 폴더 저장소가 일하는 도중에 사라지면 엔진을 끝낸다. Kopia는 연 뒤에 저장소가 사라지면 실패하지 않고
// 목록 읽기를 점점 길게 쉬며 되풀이한다(8분이 넘어도 끝나지 않았다). 그동안 뒤의 일이 모두 막힌다.
func whileThere(ctx context.Context, r engine.Repo, every time.Duration) (_ context.Context, stop func(), lost func() bool) {
	mark := filepath.Join(r.Path, repoMark)
	if _, err := os.Lstat(mark); r.S3() || err != nil { // 이제 만드는 저장소이거나, 처음부터 없으면 엔진이 바로 말한다
		return ctx, func() {}, func() bool { return false }
	}
	ctx, cancel := context.WithCancelCause(ctx)
	go func() {
		t := time.NewTicker(every)
		defer t.Stop()
		for miss := 0; miss < maxMiss; {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			if _, err := os.Lstat(mark); err == nil {
				miss = 0
			} else {
				miss++
			}
		}
		cancel(errVanished)
	}()
	return ctx, func() { cancel(nil) }, func() bool {
		_, err := os.Lstat(mark)
		return err != nil || context.Cause(ctx) == errVanished // 끝내는 사이에 돌아왔어도, 끝낸 까닭은 사라졌던 것이다
	}
}

// hide 는 엔진이 한 말에서 비밀을 지운다.
func (x *session) hide(s string) string {
	for _, v := range []string{x.sec.Password.Reveal(), x.sec.SecretKey.Reveal(), x.sec.AccessKey} {
		if v != "" {
			s = strings.ReplaceAll(s, v, "[가림]")
		}
	}
	return s
}

var signs = []struct {
	re  *regexp.Regexp
	err error
}{
	{regexp.MustCompile(`invalid repository password`), engine.ErrWrongPassword},
	{regexp.MustCompile(`repository not initialized|does not exist.*repository|no such file or directory.*kopia\.repository`), engine.ErrNoRepo},
	{regexp.MustCompile(`found existing data in storage|repository already initialized`), engine.ErrRepoExists},
	{regexp.MustCompile(`no space left on device|disk quota exceeded|XMinioStorageFull|QuotaExceeded|EntityTooLarge`), engine.ErrFull},
	{regexp.MustCompile(`unsupported (repository|format) version|incompatible.*version|requires.*newer`), engine.ErrTooNew},
	{regexp.MustCompile(`(?i)message authentication failed|checksum|corrupt|invalid (data|content|blob)|(content|object|index)[^\n]*not found|unable to decrypt|decryption|BLOB not found|blob.*not found|truncated|unexpected EOF|malformed`), engine.ErrCorrupt},
	{regexp.MustCompile(`(?i)access ?denied|InvalidAccessKeyId|SignatureDoesNotMatch|\b403\b|permission denied|read-only`), engine.ErrDenied},
	{regexp.MustCompile(`(?i)connection refused|no such host|i/o timeout|deadline exceeded|network is unreachable|connection reset|TLS handshake|no route to host|cannot access storage path`), engine.ErrUnreachable},
}

func classify(text string) error {
	for _, s := range signs {
		if s.re.MatchString(text) {
			return engine.Detail(s.err, text)
		}
	}
	return engine.Detail(engine.ErrUnknown, text)
}

type jsonSnap struct {
	ID        string                `json:"id"`
	Source    struct{ Path string } `json:"source"`
	StartTime time.Time             `json:"startTime"`
	EndTime   time.Time             `json:"endTime"`
	Tags      map[string]string     `json:"tags"`
	Stats     struct {
		Files   int64 `json:"fileCount"`
		Bytes   int64 `json:"totalSize"`
		ExFiles int64 `json:"excludedFileCount"`
		ExDirs  int64 `json:"excludedDirCount"`
		Errors  int64 `json:"errorCount"`
		Ignored int64 `json:"ignoredErrorCount"`
	} `json:"stats"`
	Incomplete string `json:"incomplete"`
	Root       struct {
		Summ struct {
			Files  int64 `json:"files"`
			Bytes  int64 `json:"size"`
			Failed int64 `json:"numFailed"`
		} `json:"summ"`
	} `json:"rootEntry"`
}

func (j jsonSnap) snapshot() engine.Snapshot {
	s := engine.Snapshot{ID: j.ID, RecordAs: j.Source.Path, Start: j.StartTime, End: j.EndTime, Tags: map[string]string{},
		Files: j.Root.Summ.Files, Bytes: j.Root.Summ.Bytes, Failed: max(j.Root.Summ.Failed, j.Stats.Errors+j.Stats.Ignored), Excluded: j.Stats.ExFiles + j.Stats.ExDirs}
	for k, v := range j.Tags {
		s.Tags[strings.TrimPrefix(k, "tag:")] = v
	}
	return s
}

func (x *session) Backup(ctx context.Context, b engine.BackupSpec, p engine.Progress) (engine.Snapshot, error) {
	var none engine.Snapshot
	if x.ro {
		return none, engine.ErrDenied
	}
	if !filepath.IsAbs(b.ReadFrom) || !strings.HasPrefix(b.RecordAs, "/") {
		return none, errors.New("절대 경로가 아닙니다")
	}
	src := "drc@drc:" + b.RecordAs
	// 이 항목에서 뺄 것만 새로 건다. 앞에서 뺀 것이 남아 있으면 안 된다
	set := []string{"policy", "set", src, "--no-auto-maintenance", "--clear-ignore"}
	if _, err := x.run(ctx, set...); err != nil {
		return none, err
	}
	if len(b.Exclude) > 0 {
		set = []string{"policy", "set", src, "--no-auto-maintenance"}
		for _, e := range b.Exclude {
			set = append(set, "--add-ignore="+ignorePattern(e))
		}
		if _, err := x.run(ctx, set...); err != nil {
			return none, err
		}
	}
	args := []string{"snapshot", "create", "--no-auto-maintenance", "--json", "--override-source=" + src}
	for k, v := range b.Tags {
		args = append(args, "--tags="+k+":"+v)
	}
	if b.Rehash {
		args = append(args, "--force-hash=100")
	}
	out, err := x.run(ctx, append(args, "--", b.ReadFrom)...)
	if ctx.Err() != nil {
		return none, ctx.Err()
	}
	var j jsonSnap
	if json.Unmarshal(lastJSON(out), &j) != nil || j.ID == "" {
		if err == nil {
			err = fmt.Errorf("%w: 엔진이 사본 번호를 주지 않았습니다", engine.ErrUnknown)
		}
		return none, err
	}
	// 끝났다는 말만 믿지 않고 목록을 다시 읽어 새 사본이 정말 있는지 본다
	all, lerr := x.List(ctx)
	if lerr != nil {
		return none, lerr
	}
	i := slices.IndexFunc(all, func(s engine.Snapshot) bool { return s.ID == j.ID })
	if i < 0 {
		return none, fmt.Errorf("%w: 끝났다고 했지만 목록에 새 사본이 없습니다", engine.ErrUnknown)
	}
	s := all[i]
	if s.Failed > 0 {
		return s, engine.Detail(engine.ErrPartial, fmt.Sprintf("%d개", s.Failed))
	}
	return s, err
}

// ignorePattern 은 상대 경로 하나를 그 자리의 것만 가리키는 규칙으로 바꾼다. 특별한 뜻이 있는 글자는 글자 그대로 본다.
func ignorePattern(rel string) string {
	rel = strings.Trim(filepath.ToSlash(rel), "/")
	tail := ""
	// 끝의 공백류(탭, 줄바꿈, 전각 빈칸)는 그냥 두면 Kopia가 잘라 옆의 파일이 빠지고 정작 이것은 안 빠진다. macOS의 "Icon\r"이 그런 이름이다.
	// 앞에 \를 붙이면 유니코드 공백에서 규칙 전체가 틀렸다고 백업이 실패한다. 대괄호로 싸면 어느 것이나 된다
	if r, n := utf8.DecodeLastRuneInString(rel); r != ' ' && unicode.IsSpace(r) {
		rel, tail = rel[:len(rel)-n], "["+string(r)+"]"
	}
	return "/" + strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`, `]`, `\]`, `!`, `\!`, `#`, `\#`, ` `, `\ `).Replace(rel) + tail // 끝의 빈칸은 그냥 두면 Kopia가 잘라 옆의 폴더가 빠진다
}

func lastJSON(b []byte) []byte {
	if i := strings.IndexByte(string(b), '{'); i > 0 {
		return b[i:]
	}
	return b
}

func (x *session) List(ctx context.Context) ([]engine.Snapshot, error) {
	defer workload.Time(ctx, "repository_list_ns")()
	out, err := x.run(ctx, "snapshot", "list", "--all", "--json", "--show-identical", "--max-results=0")
	if err != nil {
		return nil, err
	}
	var js []jsonSnap
	if err := json.Unmarshal(out, &js); err != nil {
		return nil, fmt.Errorf("%w: 사본 목록을 읽을 수 없습니다", engine.ErrUnknown)
	}
	var all []engine.Snapshot
	for _, j := range js {
		if j.ID != "" && j.Incomplete == "" {
			all = append(all, j.snapshot())
		}
	}
	slices.SortStableFunc(all, func(a, b engine.Snapshot) int { return a.Start.Compare(b.Start) })
	return all, nil
}

var hexID = regexp.MustCompile(`^[0-9a-f]{8,64}$`)

func (x *session) Restore(ctx context.Context, id, sub string, into engine.EmptyDir, p engine.Progress) (engine.RestoreStats, error) {
	var st engine.RestoreStats
	if !hexID.MatchString(id) {
		return st, fmt.Errorf("%w: 사본 번호의 모양이 아닙니다", engine.ErrUnknown)
	}
	if err := into.Recheck(); err != nil {
		return st, err
	}
	src := id
	if sub != "" {
		if !filepath.IsLocal(filepath.FromSlash(sub)) {
			return st, errors.New("사본 밖을 가리키는 경로입니다")
		}
		src += "/" + sub
	}
	args := []string{"snapshot", "restore", "--no-overwrite-files", "--no-overwrite-directories", "--no-overwrite-symlinks", "--no-ignore-permission-errors"}
	if os.Geteuid() != 0 {
		args = append(args, "--skip-owners")
	}
	if err := x.safeNames(ctx, src); err != nil {
		return st, err
	}
	pour := func(to string) error {
		_, _, err := x.start1(ctx, proc.Cmd{Args: append(slices.Clone(args), "--", src, to), Write: []string{x.dir, into.Path()}})
		return err
	}
	stop := watch(into.Path(), p)
	err := pour(into.Path())
	if err != nil && sub != "" && strings.Contains(err.Error(), "already exists") && into.Recheck() == nil {
		// 폴더가 아니라 파일 하나였다. Kopia는 파일이 될 이름을 달라고 한다. 폴더는 아직 비어 있다
		err = pour(filepath.Join(into.Path(), filepath.Base(filepath.FromSlash(sub))))
	}
	stop()
	if e := os.Chmod(into.Path(), 0o700); err == nil { // 엔진이 원본 폴더의 권한으로 바꿔 둔다. 새 폴더는 나만 본다
		err = e
	}
	return st, err
}

// safeNames 는 되살리기 앞에서 사본 속 이름을 모두 본다. 엔진은 사본에 적힌 이름을 그대로 믿으므로, 저장소 암호를 아는 사람이
// "../../.ssh/authorized_keys" 같은 이름을 넣어 두면 되살릴 폴더 밖에 쓴다. 하나라도 이상하면 아무것도 풀지 않는다.
func (x *session) safeNames(ctx context.Context, src string) error {
	n := &names{prefix: src + "/", seen: map[[16]byte]bool{}}
	// 못 읽은 파일이 든 폴더에는 엔진이 이름 뒤에 " (1 errors)"를 붙인다. 이름이 아니므로 붙이지 않게 한다
	_, _, err := x.start1(ctx, proc.Cmd{Args: []string{"ls", "-r", "--no-error-summary", "--", src}, Out: n})
	if err != nil && len(n.seen) == 0 && !n.have && len(n.buf) == 0 && strings.Contains(err.Error(), "is not a directory object") {
		return nil // 파일 하나다. 이름은 우리가 정한다
	}
	n.line()
	if n.bad != "" {
		return engine.Detail(engine.ErrCorrupt, fmt.Sprintf("사본 속 이름이 되살릴 폴더 밖을 가리킵니다: %.200q", n.bad))
	}
	return err
}

// names 는 "번호/폴더/", "번호/폴더/파일" 꼴의 목록을 흘려 읽는다.
// 이름에 줄바꿈이 있으면 다음 줄이 앞부분(prefix) 없이 온다. 그런 줄은 앞 이름에 이어 붙인다.
type names struct {
	prefix string
	buf    []byte // 아직 끝나지 않은 줄
	now    string // 다음 줄이 이어지는지 볼 때까지 들고 있는 이름
	have   bool
	seen   map[[16]byte]bool // 이름의 해시 → 폴더인가
	bad    string
}

func (n *names) Write(p []byte) (int, error) {
	n.buf = append(n.buf, p...)
	for {
		i := bytes.IndexByte(n.buf, '\n')
		if i < 0 {
			return len(p), nil
		}
		s := string(n.buf[:i])
		n.buf = n.buf[i+1:]
		if n.have && !strings.HasPrefix(s, n.prefix) {
			n.now += "\n" + s
			continue
		}
		n.line()
		n.now, n.have = s, true
	}
}

// line 은 이름 하나를 본다: 폴더 밖을 가리키지 않고, 같은 이름이 두 번 나오지 않고, 윗폴더가 (링크가 아니라) 폴더로 먼저 나왔어야 한다.
func (n *names) line() {
	if !n.have || n.bad != "" {
		return
	}
	n.have = false
	rel, ok := strings.CutPrefix(n.now, n.prefix)
	name, dir := strings.CutSuffix(rel, "/")
	key := func(s string) (k [16]byte) { h := sha256.Sum256([]byte(foldHere(s))); copy(k[:], h[:]); return }
	up := path.Dir(name)
	_, twice := n.seen[key(name)]
	if !ok || name == "" || path.Clean(name) != name || !filepath.IsLocal(filepath.FromSlash(name)) || twice || up != "." && !n.seen[key(up)] || badHere(name) {
		n.bad = n.now
		return
	}
	n.seen[key(name)] = dir
}

// watch 는 되살아난 크기를 1초에 한 번 센다.
func watch(dir string, p engine.Progress) func() {
	if p == nil {
		return func() {}
	}
	done, gone := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(gone)
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				var n int64
				_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
					if err == nil && d.Type().IsRegular() {
						if i, err := d.Info(); err == nil {
							n += i.Size()
						}
					}
					return nil
				})
				p(n, 0)
			}
		}
	}()
	return func() { close(done); <-gone }
}

var counters = regexp.MustCompile(`verifyCounters:\s*(\{[^{}]*\})`)

// VerifyPart 는 자료의 이름(16진수) 앞 글자로 묶음을 나눠, part 차례의 묶음을 실제로 끝까지 읽는다.
// Kopia의 "몇 %만 읽기"는 무작위라서 30번 해도 다 읽지 못한다. 한 바퀴를 돌면 모두 읽는다.
func (x *session) VerifyPart(ctx context.Context, part, of int) (engine.VerifyResult, error) {
	var r engine.VerifyResult
	if of < 1 || of > 256 || part < 0 || part >= of {
		return r, errors.New("묶음 번호가 맞지 않습니다")
	}
	prefixes := []string{""}
	if of > 1 {
		all, digits := 16, "%s%x"
		if of > 16 {
			all, digits = 256, "%s%02x"
		}
		prefixes = nil
		if part == 0 { // 사본 목록과 큰 파일의 목록은 작아서 첫 묶음에 모두 넣는다
			prefixes = []string{"m", "x"}
		}
		for i := part; i < all; i += of {
			prefixes = append(prefixes, fmt.Sprintf(digits, "", i), fmt.Sprintf(digits, "k", i)) // 자료, 폴더 목록
		}
	}
	for _, p := range prefixes {
		args := []string{"content", "verify", "--full"}
		if p != "" {
			args = append(args, "--prefix="+p)
		}
		_, said, err := x.run2(ctx, args...)
		if ctx.Err() != nil {
			return r, ctx.Err()
		}
		var n struct {
			Verified int64 `json:"verifiedContents"`
			Errors   int64 `json:"totalErrorCount"`
			Read     int64 `json:"readContents"`
		}
		m := counters.FindStringSubmatch(said)
		if m == nil || json.Unmarshal([]byte(m[1]), &n) != nil {
			if err == nil {
				err = fmt.Errorf("%w: 몇 개를 읽었는지 말하지 않았습니다", engine.ErrUnknown)
			}
			return r, err
		}
		if n.Read != n.Verified { // 읽지 않고 확인했다고 한 것은 세지 않는다
			n.Errors += max(n.Verified-n.Read-n.Errors, 0)
		}
		r.Checked += n.Read
		r.Bad += n.Errors
		if err != nil && n.Errors == 0 {
			return r, err
		}
	}
	if r.Bad > 0 {
		return r, engine.ErrCorrupt
	}
	return r, nil
}

// Whole 은 사본마다 폴더 목록을 끝까지 따라가, 쓰는 조각이 저장소에 모두 있는지 본다. 자료를 읽지는 않으므로 빠르다.
func (x *session) Whole(ctx context.Context, ids []string) error {
	for l := range slices.Chunk(ids, 50) {
		if _, err := x.run(ctx, append([]string{"snapshot", "verify", "--verify-files-percent=0"}, l...)...); err != nil {
			return err
		}
	}
	return nil
}

// Prune 은 보관 규칙에 맞지 않는 옛 사본을 지운다. 사무실 저장소에서만 하고, 항목마다 가장 새 사본은 언제나 남긴다.
func (x *session) Prune(ctx context.Context, keep engine.KeepRule) (engine.PruneStats, error) {
	var st engine.PruneStats
	if x.ro || x.repo.S3() {
		return st, engine.ErrDenied
	}
	all, err := x.List(ctx)
	if err != nil {
		return st, err
	}
	for _, id := range engine.Expired(all, keep) {
		if !hexID.MatchString(id) {
			return st, fmt.Errorf("%w: 사본 번호의 모양이 아닙니다", engine.ErrUnknown)
		}
		if _, err := x.run(ctx, "snapshot", "delete", id, "--delete"); err != nil {
			return st, err
		}
		st.Removed++
	}
	if st.Removed > 0 {
		if _, err := x.run(ctx, "maintenance", "run", "--full"); err != nil {
			return st, err
		}
	}
	return st, nil
}

func (x *session) Close() error {
	x.closed = true
	x.sec = engine.Secrets{}
	return os.RemoveAll(x.dir)
}

// Sweep 은 지난번에 강제로 꺼져 남은 설정 파일을 지운다. 켤 때 한 번 부른다.
func (e Engine) Sweep() {
	old, _ := filepath.Glob(filepath.Join(e.TempDir, "engine-*"))
	for _, d := range old {
		_ = os.RemoveAll(d)
	}
}
