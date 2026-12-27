package engine

import (
	"encoding/json"
	"os"
)

// Sent 는 다른 장소로 보내려고 본 조각의 이름들이다(Limits.Seen). 사무실에서 정리한 것도 들어 있다.
// 이 목록에 없는 조각이 다른 장소에 있으면 우리가 올린 것이 아니다.
func Sent(file string) (map[string]bool, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	m := map[string]json.RawMessage{}
	if err = json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	if len(m) == 0 { // 방금 새로 시작했다. 모르는 것을 "우리 것이 아니다"라고 하지 않는다
		return nil, nil
	}
	out := map[string]bool{"kopia.repository": true, "kopia.blobcfg": true} // 머리 파일은 언제나 우리가 올린다
	for n := range m {
		out[n] = true
	}
	return out, nil
}
