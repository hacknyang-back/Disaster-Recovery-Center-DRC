// Package third_party 는 가져다 쓰는 것의 버전, 주소, SHA-256이다.
package third_party

import (
	_ "embed"
	"encoding/json"
	"runtime"
)

//go:embed engine.json
var engineJSON []byte

type File struct {
	URL           string `json:"url"`
	ArchiveSHA256 string `json:"archive_sha256"`
	Member        string `json:"member"`
	SHA256        string `json:"sha256"`
}

type Engine struct {
	Name, Version, License, Home string
	File                         File // 이 운영체제의 것. 아직 정하지 않았으면 비어 있다
}

func PinnedEngine() (e Engine) {
	_ = json.Unmarshal(engineJSON, &e)
	var all map[string]json.RawMessage
	_ = json.Unmarshal(engineJSON, &all)
	_ = json.Unmarshal(all[runtime.GOOS+"/"+runtime.GOARCH], &e.File)
	return
}
