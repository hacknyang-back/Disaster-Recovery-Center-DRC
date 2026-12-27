package core

import (
	"strings"
	"time"
)

// ManifestHead 는 원본 기록표의 첫 줄이다. 그 뒤로 파일마다 ManifestEntry가 한 줄씩 온다.
// 백업할 때 정해 둔 범위가 여기에 적히므로, 시험이 끝난 뒤에 범위를 바꿔도 그 시험의 결과는 바뀌지 않는다.
type ManifestHead struct {
	Format  string    `json:"format"`
	Item    string    `json:"item"`
	AsOf    time.Time `json:"as_of"`
	Scope   Scope     `json:"scope"`
	Host    string    `json:"host"`
	OS      string    `json:"os"`
	Skipped []string  `json:"skipped,omitempty"` // 제품이 스스로 뺀 폴더(켜진 DB)
	Entries int64     `json:"entries"`
	Bytes   int64     `json:"bytes"`
}

// ManifestEntry 는 파일, 폴더, 링크 하나다. 해시가 없으면 Why에 까닭이 있다.
type ManifestEntry struct {
	Path string `json:"p"`
	Raw  []byte `json:"b,omitempty"`      // 이름이 UTF-8이 아니면 원래 바이트. Path에는 보이는 모양만 적는다
	Type string `json:"t" enum:"f,d,l,s"` // 파일, 폴더, 링크, 특수 파일
	Size int64  `json:"s,omitempty"`
	Mod  int64  `json:"m,omitempty"` // 1970년부터의 나노초
	Chg  int64  `json:"c,omitempty"` // 파일의 상태가 바뀐 시각(ctime). 사람이 되돌려 놓지 못한다. 모르면 0
	Mode uint32 `json:"o,omitempty"`
	Hash string `json:"h,omitempty"` // SHA-256. 링크면 가리키는 곳의 해시
	Why  string `json:"w,omitempty" enum:"changing,unreadable,special,size_only,bad_name"`
	Vol  bool   `json:"v,omitempty"` // 늘 바뀌는 파일로 미리 정해 둔 것
}

// Done 은 다른 장소로 복사가 끝날 때마다 저장소 자리 옆에 남기는 완료 표시다. 시각은 저장소의 시계로 본다.
type Done struct {
	Format string    `json:"format"`
	Target string    `json:"target"`
	At     time.Time `json:"at"`
	Blobs  int64     `json:"blobs"`
	Bytes  int64     `json:"bytes"`
	Holds  []SnapRef `json:"holds"`
	Engine EngineRef `json:"engine"`
}

// Marks 는 DB의 원본 기록표다. 전체를 뜬 뒤에 찍은 비교 기준점들과, 그 순간 표마다의 건수와 내용 합이 들어 있다.
type Marks struct {
	Format string    `json:"format"`
	Item   string    `json:"item"`
	Base   string    `json:"base,omitempty"` // 이 기준점이 딸린 전체 사본
	AsOf   time.Time `json:"as_of"`          // 전체 뜨기를 시작한 시각
	Scope  Scope     `json:"scope"`
	Server DBServer  `json:"server"`
	Try    MarkTry   `json:"try"`
	Marks  []Mark    `json:"marks"`             // 앞선 것부터. 하나가 모든 DB를 볼 수도, DB마다 하나일 수도 있다
	NoMark []string  `json:"no_mark,omitempty"` // 비교할 수 있는 기준점을 얻지 못한 DB
	Notes  []string  `json:"notes,omitempty"`
}

// DBServer 는 되살릴 때 맞춰야 하는 것들이다.
type DBServer struct {
	Kind     string            `json:"kind" enum:"postgres,mariadb,mysql"`
	Version  string            `json:"version"`
	Major    int               `json:"major"`
	System   string            `json:"system"` // 이 DB의 고유 번호. 다른 DB의 변경 기록과 섞이지 않게 한다
	Admin    string            `json:"admin"`  // 맨 처음 만든 관리자 계정의 이름. 되살린 DB에 이 이름으로 들어간다
	Libc     string            `json:"libc"`
	Settings map[string]string `json:"settings,omitempty"` // 되살린 DB를 켤 때 적어도 이만큼이어야 하는 것
	Spaces   []string          `json:"spaces,omitempty"`   // 표 공간의 번호
	Confs    []string          `json:"confs,omitempty"`    // 함께 담은 설정 파일의 이름
}

// Mark 는 비교할 한 순간이다. Snapshot은 그 순간에 무엇이 끝나 있었는지다.
type Mark struct {
	Name     string    `json:"name"`
	LSN      string    `json:"lsn"`
	Snapshot string    `json:"snapshot"`
	At       time.Time `json:"at"`
	DBs      []DBSum   `json:"dbs"`
}

type DBSum struct {
	Name   string     `json:"name"`
	Schema []TableSum `json:"schema"` // 표의 구조, 함수, 권한이 든 목록들
	Tables []TableSum `json:"tables"`
}

// TableSum 의 A와 B는 줄마다 낸 해시를 64비트씩 둘로 나눠 더한 값이다. 순서와 상관없고, 같은 줄이 몇 번 있는지까지 본다.
type TableSum struct {
	Name string `json:"n"`
	Rows int64  `json:"r"`
	A    string `json:"a,omitempty"`
	B    string `json:"b,omitempty"`
	Why  string `json:"w,omitempty" enum:"unlogged,denied,unreadable,volatile,locked,not_innodb"` // 비교할 수 없는 까닭
}

// LogHead 는 변경 기록 사본의 첫 장이다. 여기까지 되살아나야 다 되살아난 것이다.
type LogHead struct {
	Format   string            `json:"format"`
	Item     string            `json:"item"`
	System   string            `json:"system"`
	Name     string            `json:"name"` // 변경 기록에 남긴 이름표
	LSN      string            `json:"lsn"`
	At       time.Time         `json:"at"`
	End      string            `json:"end"`  // 담긴 끝. 이름표 뒤에 끝난 작업이 하나는 들어 있어야 그 앞의 어느 시각으로든 되돌릴 수 있다
	From     string            `json:"from"` // 가장 앞 조각의 이름
	Settings map[string]string `json:"settings,omitempty"`
	Spaces   []string          `json:"spaces,omitempty"`
	Files    map[string]int64  `json:"files,omitempty"` // MariaDB, MySQL: 담은 조각마다의 크기. 가운데 조각이 짧으면 여기서 드러난다
}

// Largest 는 기준점들에서 DB마다 하나씩 고른 것이다.
func (m Marks) Largest() map[string]DBSum {
	out := map[string]DBSum{}
	for _, k := range m.Marks {
		for _, d := range k.DBs {
			out[d.Name] = d
		}
	}
	return out
}

// Missing 은 꼭 있어야 하는데 없거나 빈 표다. 이번에 세지 못한 것은 없다고 하지 않는다. 견주지 못한 것이 있으므로 어차피 초록은 아니다.
func (m Marks) Missing() (out []string) {
	have, bare, dark := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, d := range m.NoMark {
		dark[d] = true
	}
	for _, d := range m.Largest() {
		for _, t := range d.Tables {
			if t.Rows > 0 || t.Why != "" {
				have[t.Name], have[d.Name+"."+t.Name] = true, true
			} else {
				bare[t.Name] = true
			}
		}
	}
	for _, x := range m.Scope.Must {
		db, _, _ := strings.Cut(x, ".")
		if !have[x] && !dark[db] && (len(dark) == 0 || bare[x] || strings.Count(x, ".") > 1) { // DB 이름 없이 적은 표는 못 센 DB에 있을 수 있다. 센 DB에 비어 있으면 빈 것이다
			out = append(out, x)
		}
	}
	return
}

// KnownDB 는 우리가 아는 DB의 종류인지다. 이 글자는 저장소에서 오고, 되살린 DB를 켜는 설정에 쓰인다.
func KnownDB(kind string) bool {
	return kind == "postgres" || kind == "mariadb" || kind == "mysql"
}
