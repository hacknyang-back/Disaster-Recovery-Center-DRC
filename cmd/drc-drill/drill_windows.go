package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
)

// 시험 칸 안에서는 시험 폴더만 보이고 그 윗폴더들은 보이지 않는다. 전체 경로에서 링크를 푸는 일(filepath.EvalSymlinks)은 윗폴더를 하나씩 열어 보므로
// 언제나 실패하고, 그러면 멀쩡히 되살아난 "꼭 있어야 하는 것"이 없다고 나온다(시험에서 드러났다). 그래서 시험 폴더로 들어가 거기서부터의 이름으로 부른다.
func init() {
	if n := filepath.Base(os.Args[0]); n != "drc-drill.exe" && n != "drc-drill" {
		return
	}
	b, err := io.ReadAll(io.LimitReader(os.Stdin, 16<<20))
	if err != nil {
		return
	}
	var j map[string]json.RawMessage
	var room string
	if json.Unmarshal(b, &j) == nil && json.Unmarshal(j["room"], &room) == nil && filepath.IsAbs(room) && os.Chdir(room) == nil {
		j["room"] = json.RawMessage(`"."`)
		b, _ = json.Marshal(j)
	}
	r, w, err := os.Pipe()
	if err != nil {
		os.Exit(1) // 부탁을 잃었다. 답이 없으면 부르는 쪽은 "모름"으로 적는다
	}
	os.Stdin = r
	go func() { _, _ = w.Write(b); _ = w.Close() }()
}
