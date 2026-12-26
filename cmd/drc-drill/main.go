// drc-drill 은 네트워크 없는 시험 칸 안에서 되살린 것을 원본 기록과 견준다. 저장소의 암호를 받지 않는다.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/drill"
)

func main() {
	b, _ := io.ReadAll(io.LimitReader(os.Stdin, 16<<20))
	var kind struct {
		DB bool `json:"db"`
	}
	_ = json.Unmarshal(b, &kind) // 읽지 못하면 아래에서 그렇다고 답한다
	var r any
	if kind.DB {
		r = drill.DB(context.Background(), bytes.NewReader(b))
	} else {
		r = drill.Compare(context.Background(), bytes.NewReader(b))
	}
	_ = json.NewEncoder(os.Stdout).Encode(r)
}
