// Package core 는 노아의 자료 모양과 판정이다. 파일, 네트워크, 시계를 읽지 않는다(기록장 ledger.go만 파일을 쓴다).
package core

import (
	"slices"
	"time"
)

// 형식 이름. 모르는 판이면 짐작하지 않고 거절한다.
const (
	FormatTarget   = "drc-target/1"
	FormatRun      = "drc-run/1"
	FormatDrill    = "drc-drill/1"
	FormatCheck    = "drc-check/1"
	FormatManifest = "drc-manifest/1"
	FormatPlan     = "drc-plan/1"
	FormatPaper    = "drc-paper/1"
	FormatMarks    = "drc-marks/1"
	FormatLog      = "drc-log/1"      // 변경 기록 사본의 첫 장
	FormatDone     = "drc-done/1"     // 다른 장소에 남기는 완료 표시
	FormatExercise = "drc-exercise/1" // 훈련이나 진짜 재해 한 번의 기록
)

// Target 은 지킬 컴퓨터 한 대다. 비밀은 들어 있지 않다.
type Target struct {
	Format   string    `json:"format"`
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	OS       string    `json:"os"`
	AlwaysOn bool      `json:"always_on"`
	Items    []Item    `json:"items"`
	Keep     Keep      `json:"keep"`
	Stores   []Store   `json:"stores"`
	Engine   EngineRef `json:"engine"`
	PaperID  string    `json:"paper_id,omitempty"` // 지금 효력이 있는 복구 종이. 암호나 저장소가 바뀌면 새 번호가 된다
}

type EngineRef struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type Keep struct {
	Daily   int `json:"daily"`
	Weekly  int `json:"weekly"`
	Monthly int `json:"monthly"`
}

// Item 은 지킬 것 하나다. 폴더 하나 또는 DB 하나.
type Item struct {
	ID       string   `json:"id"`
	Name     string   `json:"name,omitempty"`
	Kind     string   `json:"kind" enum:"folder,postgres,mariadb,mysql"` // folder, postgres, mariadb, mysql
	Rank     int      `json:"rank"`
	Scope    Scope    `json:"scope"`
	Goal     Goal     `json:"goal"`
	Schedule Schedule `json:"schedule"`
	Tests    Tests    `json:"tests"`
	DB       *DBConn  `json:"db,omitempty"`
}

// Scope 는 사람이 백업하기 전에 정해 두는 범위다. 백업할 때 기록표에 그대로 적히고, 시험은 기록표에 적힌 것만 본다.
type Scope struct {
	Path     string   `json:"path,omitempty"`
	Exclude  []string `json:"exclude,omitempty"`  // 백업하지 않는 것
	Volatile []string `json:"volatile,omitempty"` // 늘 바뀌는 파일(DB면 표). 백업은 하고 내용은 비교하지 않는다
	Must     []string `json:"must,omitempty"`     // 꼭 있어야 하는 것. 하나라도 없으면 빨강
}

// Same 은 두 범위가 같은지 본다. 적은 순서는 상관없다.
func (a Scope) Same(b Scope) bool {
	eq := func(x, y []string) bool {
		x, y = slices.Clone(x), slices.Clone(y)
		slices.Sort(x)
		slices.Sort(y)
		return slices.Equal(slices.Compact(x), slices.Compact(y))
	}
	return a.Path == b.Path && eq(a.Exclude, b.Exclude) && eq(a.Volatile, b.Volatile) && eq(a.Must, b.Must)
}

// Goal 은 사람이 정한 목표다. 0은 정하지 않음이다. 백업 주기에 맞춰 저절로 바꾸지 않는다.
type Goal struct {
	RPOMin int `json:"rpo_min,omitempty"` // 자료를 몇 분 치까지 잃어도 되나
	RTOMin int `json:"rto_min,omitempty"` // 몇 분 안에 다시 열어야 하나
}

// Schedule 의 Full 은 "daily@02:00", "every@60"(분), "manual" 가운데 하나다.
type Schedule struct {
	Full        string `json:"full"`
	LogEveryMin int    `json:"log_every_min,omitempty"`
}

// Tests 는 전체 시험을 며칠마다 다시 해야 하는지다.
type Tests struct {
	OfficeDays int `json:"office_days"`
	FarDays    int `json:"far_days"`
}

// DBConn 은 DB에 닿는 방법이다. 비밀번호는 여기에 없다.
type DBConn struct {
	BinDir  string `json:"bin_dir"`
	Host    string `json:"host"` // 소켓 폴더 또는 주소
	Port    int    `json:"port"`
	User    string `json:"user"`
	ToolDir string `json:"tool_dir,omitempty"` // 백업 도구가 다른 폴더에 있으면 그 자리(MySQL의 xtrabackup)
	Version string `json:"version,omitempty"`  // 주 버전. 되살릴 컴퓨터에 같은 것이 있어야 한다
	DataDir string `json:"data_dir,omitempty"` // 이 컴퓨터에 있으면 그 자리. 되살린 것이 건드리지 못하게 막고, 빈자리를 본다
}

type Store struct {
	ID         string    `json:"id"`
	Place      string    `json:"place" enum:"office,far"` // office, far
	Kind       string    `json:"kind" enum:"folder,s3"`   // folder, s3
	Path       string    `json:"path,omitempty"`
	Endpoint   string    `json:"endpoint,omitempty"`
	Bucket     string    `json:"bucket,omitempty"`
	Prefix     string    `json:"prefix,omitempty"`
	Region     string    `json:"region,omitempty"`
	Insecure   bool      `json:"insecure,omitempty"` // TLS 없음. 이 컴퓨터 안의 시험용 저장소에서만
	Lock       *LockRule `json:"lock,omitempty"`
	UploadKBps int64     `json:"upload_kbps,omitempty"` // 올리기 속도의 한도. 0이면 끝없이
}

// Where 는 저장소의 자리를 한 줄로 적은 것이다. 비밀은 들어 있지 않다.
func (s Store) Where() string {
	if s.Kind == "s3" {
		return "s3:" + s.Endpoint + "/" + s.Bucket + "/" + s.Prefix
	}
	return s.Path
}

type LockRule struct {
	Mode        string `json:"mode" enum:"compliance"`
	Days        int    `json:"days"`
	ExtendBelow int    `json:"extend_below"`
}

const (
	PlaceOffice = "office"
	PlaceFar    = "far"
)

// 결과의 값.
const (
	ResOK          = "ok"
	ResPartial     = "partial"
	ResMismatch    = "mismatch"
	ResCorrupt     = "corrupt"
	ResFailed      = "failed"
	ResInterrupted = "interrupted"
	ResNotRun      = "not_run"
)

// Problem 은 정해진 이름과 수, 그리고 이름 몇 개다. 비밀이나 엔진의 원문은 넣지 않는다.
type Problem struct {
	Code   string   `json:"code"`
	Count  int      `json:"count,omitempty"`
	Sample []string `json:"sample,omitempty"`
}

// 문제의 이름.
const (
	ProbUnreadable    = "file_unreadable"    // 읽지 못한 파일
	ProbChanging      = "file_changing"      // 백업 도중에 바뀐 파일. 늘 바뀌는 파일로 정해 두지 않은 것
	ProbSpecial       = "file_special"       // 소켓, 장치처럼 내용이 없는 파일
	ProbBadName       = "file_bad_name"      // 엔진이 이름을 그대로 담지 못하는 파일
	ProbSkippedDB     = "db_folder"          // 켜진 DB의 폴더라 제품이 스스로 뺌
	ProbSilentChange  = "silent_change"      // 크기와 시각은 그대로인데 내용이 다른 파일
	ProbMustMissing   = "must_missing"       // 꼭 있어야 하는 것이 없음
	ProbUnreachable   = "unreachable"        // 닿지 않음
	ProbSourceChanged = "source_changed"     // 사무실 저장소의 조각이 바뀜. 복사를 멈춤
	ProbSourceMissing = "source_missing"     // 사무실 저장소가 없거나 조각이 사라짐
	ProbNoIsolation   = "no_isolation"       // 격리를 확인하지 못함
	ProbNoSpace       = "no_space"           // 빈자리가 모자람
	ProbLogBroken     = "log_broken"         // 변경 기록이 끊김
	ProbNoMark        = "no_mark"            // 비교할 수 있는 기준점을 얻지 못함
	ProbNotReached    = "target_not_reached" // 부탁한 지점에 닿지 못함
	ProbDBNotReady    = "db_not_ready"       // DB에 연결하지 못했거나 백업할 준비가 안 됨
	ProbStatement     = "statement_log"      // 변경 기록이 명령으로 적혀 있어, 다시 돌린 결과가 원본과 같다고 할 수 없음
	ProbClockMixed    = "clock_mixed"        // 되돌릴 시각의 앞뒤에서 작업의 시각과 순서가 뒤섞임
	ProbTampered      = "store_tampered"     // 누가 다른 장소의 조각을 숨기거나 덮음
)

// SnapRef 는 어느 저장소에 어느 사본이 있는지다.
type SnapRef struct {
	Item     string    `json:"item"`
	Snapshot string    `json:"snapshot"`
	AsOf     time.Time `json:"as_of"`          // 이 사본에 든 자료의 시각
	Kind     string    `json:"kind,omitempty"` // folder, base, log
}

// Run 은 백업, 변경 기록, 복사, 잠금 늘리기, 정리의 결과다.
type Run struct {
	Format       string    `json:"format"`
	ID           string    `json:"id"`
	Target       string    `json:"target"`
	Item         string    `json:"item,omitempty"`
	Job          string    `json:"job" enum:"backup,log,copy,extend_locks,prune"` // backup, log, copy, extend_locks, prune
	Store        string    `json:"store"`
	Start        time.Time `json:"start"`
	End          time.Time `json:"end"`
	Result       string    `json:"result" enum:"ok,partial,mismatch,corrupt,failed,interrupted,not_run"`
	Snapshot     string    `json:"snapshot,omitempty"`
	AsOf         time.Time `json:"as_of,omitzero"`
	Files        int64     `json:"files,omitempty"`
	Bytes        int64     `json:"bytes,omitempty"`
	Changed      int64     `json:"changed,omitempty"`
	SuddenChange bool      `json:"sudden_change,omitempty"`
	Scope        *Scope    `json:"scope,omitempty"`
	Holds        []SnapRef `json:"holds,omitempty"` // 복사: 다른 장소에 다 올라간 것을 확인한 사본들
	Marks        *MarkTry  `json:"marks,omitempty"` // DB: 기준점을 몇 번 해서 몇 번 얻었나
	Problems     []Problem `json:"problems,omitempty"`
	Seq          int64     `json:"seq"`
	Prev         string    `json:"prev"`
}

type MarkTry struct {
	Tried int      `json:"tried"`
	Got   int      `json:"got"`
	Why   []string `json:"why,omitempty"` // 바빠서가 아닌 까닭
}

// Drill 은 되살려 본 결과다. Result는 요약일 뿐이고 판정은 수를 보고 다시 계산한다.
type Drill struct {
	Format    string       `json:"format"`
	ID        string       `json:"id"`
	Target    string       `json:"target"`
	Item      string       `json:"item"`
	Kind      string       `json:"kind" enum:"folder,db"`          // folder, db
	Scope     string       `json:"scope" enum:"full,sample,rank1"` // full, sample, rank1
	From      From         `json:"from"`
	Start     time.Time    `json:"start"`
	End       time.Time    `json:"end"`
	Isolation Isolation    `json:"isolation"`
	Seconds   Seconds      `json:"seconds"`
	Machine   Machine      `json:"machine"`
	Data      DataSize     `json:"data"`
	Range     Scope        `json:"range"` // 백업할 때 정해 둔 범위. 시험이 끝난 뒤에 바꿀 수 없다
	Files     *FileCompare `json:"files,omitempty"`
	DB        *DBCompare   `json:"db,omitempty"`
	Missing   []string     `json:"must_missing,omitempty"`
	Goal      Goal         `json:"goal"` // 시험할 때의 목표
	Result    string       `json:"result" enum:"ok,partial,mismatch,corrupt,failed,interrupted,not_run"`
	Problems  []Problem    `json:"problems,omitempty"`
	By        string       `json:"by" enum:"schedule,person,disaster"` // schedule, person, disaster
	Seq       int64        `json:"seq"`
	Prev      string       `json:"prev"`
}

type From struct {
	Store        string    `json:"store"`
	Place        string    `json:"place" enum:"office,far"`
	Where        string    `json:"where"` // 그때 저장소가 있던 자리. 자리가 바뀌면 그 시험은 새 자리의 증거가 아니다
	Snapshot     string    `json:"snapshot"`
	AsOf         time.Time `json:"as_of"`
	OfficeHidden bool      `json:"office_hidden"`      // 사무실 저장소를 못 읽는 것을 확인했나
	OpenedAt     time.Time `json:"opened_at,omitzero"` // 공격 전으로 열었으면 그 시각
}

type Isolation struct {
	Network   string `json:"network" enum:"none,not_needed,open"`      // none, not_needed, open
	ProdWrite string `json:"prod_write" enum:"denied,allowed,unknown"` // denied, allowed, unknown
	Proved    bool   `json:"proved"`
}

type Seconds struct {
	Fetch   float64 `json:"fetch"`   // 받기: 저장소에서 가져와 폴더에 풀기
	Start   float64 `json:"start"`   // 되살리기: DB 켜기
	Replay  float64 `json:"replay"`  // 되살리기: 변경 기록 다시 돌리기
	Compare float64 `json:"compare"` // 비교하기
	Total   float64 `json:"total"`   // 처음부터 끝까지
}

type Machine struct {
	CPUs     int    `json:"cpus"`
	MemoryMB int64  `json:"memory_mb"`
	OS       string `json:"os"`
	Link     string `json:"link" enum:"same_machine,network,unknown"` // same_machine, network, unknown
}

type DataSize struct {
	Files int64 `json:"files,omitempty"`
	Bytes int64 `json:"bytes"`
	Rows  int64 `json:"rows,omitempty"`
}

// FileCompare 의 수는 모두 더하면 Total이 된다. 어긋나면 그 기록은 믿지 않는다.
type FileCompare struct {
	Total      int64    `json:"total"`
	HashEqual  int64    `json:"hash_equal"`
	SizeOnly   int64    `json:"size_only"`
	Changing   int64    `json:"changing"`
	Unreadable int64    `json:"unreadable"`
	Special    int64    `json:"special"`
	Volatile   int64    `json:"volatile"` // 백업하기 전에 사람이 정해 둔 것
	Missing    int64    `json:"missing"`
	Mismatch   int64    `json:"mismatch"`
	Extra      int64    `json:"extra"`      // 기록표에 없는데 되살아난 것. Total에 들지 않는다
	SkippedDB  int64    `json:"skipped_db"` // 켜진 DB의 폴더라 백업할 때 뺀 폴더. Total에 들지 않는다
	LinksOut   int64    `json:"links_out"`  // 폴더 밖을 가리키는 링크. 링크만 있고 가리키는 내용은 사본에 없다
	MetaDiff   int64    `json:"meta_diff"`  // 권한이나 시각을 옮기지 못함. 내용은 같다
	Names      []string `json:"names,omitempty"`
}

type DBCompare struct {
	Mark         string    `json:"mark" enum:"exact,not_comparable,none"` // exact, not_comparable, none
	MarksTried   int       `json:"marks_tried"`
	MarksGot     int       `json:"marks_got"`
	Reached      bool      `json:"reached"` // 부탁한 지점까지 되살아난 것을 위치로 확인했나
	Tables       int       `json:"tables"`
	ContentEqual int       `json:"content_equal"`
	CountOnly    int       `json:"count_only"`
	Skipped      int       `json:"skipped"`
	Volatile     int       `json:"volatile"`
	Mismatch     int       `json:"mismatch"`
	SchemaEqual  bool      `json:"schema_equal"`
	IndexCheck   string    `json:"index_check" enum:"not_needed,ok,failed,not_done"` // not_needed, ok, failed, not_done
	Names        []string  `json:"names,omitempty"`
	MarkAt       time.Time `json:"mark_at,omitzero"` // 내용을 견준 순간. 그 뒤로는 이어 돌리기만 했다
}

// Check 는 판정에 쓰는 나머지 사실이다.
type Check struct {
	Format string     `json:"format"`
	ID     string     `json:"id"`
	Target string     `json:"target"`
	Store  string     `json:"store,omitempty"`
	Where  string     `json:"where,omitempty"`                                                                                          // 다른 장소면 확인한 자리. 설정에서 자리를 바꾸면 옛 자리의 확인은 쓰지 않는다
	What   string     `json:"what" enum:"read_part,store_fit,lock_floor,paper,clock,heartbeat,ack,notify,mark,present,ledger,exercise"` // 확인한 것의 이름
	At     time.Time  `json:"at"`
	Value  CheckValue `json:"value"`
	Seq    int64      `json:"seq"`
	Prev   string     `json:"prev"`
}

// CheckValue 는 what마다 쓰는 칸이 다르다.
type CheckValue struct {
	Part int `json:"part,omitempty"` // read_part
	Of   int `json:"of,omitempty"`
	Bad  int `json:"bad,omitempty"`

	Gone []string `json:"gone,omitempty"` // present: 있다고 알던 사본 가운데 저장소에 없는 것. lock_floor: 사무실에는 있는데 다른 장소에서 사라진 것
	Back []string `json:"back,omitempty"` // present: 없다가 다시 보이는 것
	New  []string `json:"new,omitempty"`  // present: 저장소에는 온전히 있는데 우리 기록에는 없는 것. 기록이 빠졌다는 뜻이다

	Lock  string    `json:"lock,omitempty" enum:"direct,indirect,none,unknown"` // store_fit: direct, indirect, none, unknown
	Fit   []FitLine `json:"fit,omitempty"`
	Until time.Time `json:"until,omitzero"`
	Days  int       `json:"days,omitempty"` // 올리면 저절로 붙는 잠금의 날수

	Floor      time.Time `json:"floor,omitzero"` // lock_floor
	Objects    int       `json:"objects,omitempty"`
	Unextended int       `json:"unextended,omitempty"`
	Unlocked   int       `json:"unlocked,omitempty"`
	Hidden     int       `json:"hidden,omitempty"`
	Second     int       `json:"second,omitempty"`
	Touched    time.Time `json:"touched,omitzero"`  // 남이 숨기거나 덮은 때 가운데 가장 늦은 것. 저장소의 시계
	Strange    int       `json:"strange,omitempty"` // 우리가 올리지 않은 조각
	Shut       string    `json:"shut,omitempty"`    // 지금의 모습이 열리지 않는 까닭
	OK         bool      `json:"ok,omitempty"`

	PaperID    string `json:"paper_id,omitempty"` // paper
	Opened     bool   `json:"opened,omitempty"`
	EngineOnly bool   `json:"engine_only,omitempty"`
	Confirmed  bool   `json:"confirmed,omitempty"`

	SkewSec int64 `json:"skew_sec,omitempty"` // clock

	Digest string  `json:"digest,omitempty"` // exercise: 훈련 기록 파일의 SHA-256. Run에 그 번호가 있다
	Took   []Taken `json:"took,omitempty"`   // exercise: 항목마다 재해부터 다시 쓸 수 있을 때까지. 사람이 한 일의 시간도 들어 있다

	Run    string `json:"run,omitempty"`    // ack
	Reason string `json:"reason,omitempty"` // ack: 사람이 적은 까닭. read_part: 읽지 못한 오류의 이름. ledger: 기록이 빠진 까닭
	By     string `json:"by,omitempty"`
}

type Taken struct {
	Item    string  `json:"item"`
	Seconds float64 `json:"seconds"`
}

type FitLine struct {
	Name   string `json:"name"`
	Result string `json:"result" enum:"ok,bad,unknown"` // ok, bad, unknown
	Note   string `json:"note,omitempty"`
}

// Evidence 는 기록장의 한 줄이다. 읽지 못한 줄도 버리지 않고 Bad로 남긴다.
type Evidence struct {
	Run   *Run
	Drill *Drill
	Check *Check
	Bad   string
}
