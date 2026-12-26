// drc-fetch 는 시험 칸 안에서 저장소의 사본을 받아 온다. 되살린 것을 실행하지 않는다.
package main

import (
	"context"
	"encoding/json"
	"os"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/drill"
)

func main() {
	r := drill.Fetch(context.Background(), os.Stdin)
	_ = json.NewEncoder(os.Stdout).Encode(r)
}
