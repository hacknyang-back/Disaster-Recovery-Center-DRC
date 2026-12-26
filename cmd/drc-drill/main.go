// drc-drill 은 네트워크 없는 시험 칸 안에서 되살린 것을 원본 기록과 견준다. 저장소의 암호를 받지 않는다.
package main

import (
	"context"
	"encoding/json"
	"os"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/drill"
)

func main() {
	r := drill.Compare(context.Background(), os.Stdin)
	_ = json.NewEncoder(os.Stdout).Encode(r)
}
