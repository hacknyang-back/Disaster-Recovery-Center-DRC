package core

import "time"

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
