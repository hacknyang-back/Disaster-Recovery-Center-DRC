// report 는 go test -json의 결과를 센다: 통과, 실패, 건너뜀(NOT RUN)과 그 까닭. 건너뛴 것을 통과로 세지 않는다.
//
//	report 결과.json        센다. 실패가 있거나, skip.txt의 짝 가운데 통과하지 않은 것이 있으면 실패로 끝난다
//	report -skip            go test -skip에 줄 글을 만든다
package main

import (
	"bufio"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

//go:embed skip.txt
var list string

func main() {
	twins := map[string]string{}
	var names []string
	for _, l := range strings.Split(strings.ReplaceAll(list, "\r", ""), "\n") {
		if l == "" || l[0] == '#' {
			continue
		}
		pair, why, ok := strings.Cut(l, " | ")
		from, to, ok2 := strings.Cut(pair, " = ")
		_, name, ok3 := strings.Cut(from, " ")
		if !ok || !ok2 || !ok3 || why == "" {
			fmt.Println("skip.txt를 읽지 못했습니다:", l)
			os.Exit(1)
		}
		twins[from], names = to, append(names, name)
	}
	if os.Args[1] == "-skip" {
		fmt.Print("^(" + strings.Join(names, "|") + ")$")
		return
	}
	f, err := os.Open(os.Args[1])
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	defer f.Close()
	type line struct{ Action, Package, Test, Output string }
	said, n := map[string]string{}, map[string]int{}
	var bad, skipped []string
	passed := map[string]bool{}
	s := bufio.NewScanner(f)
	s.Buffer(nil, 16<<20)
	for s.Scan() {
		var l line
		if json.Unmarshal(s.Bytes(), &l) != nil {
			fmt.Println(s.Text())
			continue
		}
		k := l.Package[strings.LastIndex(l.Package, "/")+1:] + " " + l.Test
		switch l.Action {
		case "output":
			if len(said[k]) < 6000 {
				said[k] += l.Output
			}
		case "fail":
			bad = append(bad, k)
			if l.Test != "" {
				n["실패"]++
			}
		case "skip":
			if l.Test != "" {
				n["NOT RUN"]++
				skipped = append(skipped, k)
			}
		case "pass":
			if l.Test != "" {
				n["통과"]++
				passed[l.Test] = true
			}
		}
	}
	for _, k := range bad {
		fmt.Printf("\n### 실패 %s\n%s", k, said[k])
	}
	for _, k := range skipped {
		fmt.Printf("\nNOT RUN %s: %s", k, strings.TrimSpace(strings.ReplaceAll(said[k], "\n", " ")))
	}
	fmt.Printf("\n\n통과 %d, 실패 %d, NOT RUN %d, Windows 짝으로 대신한 공통 시험 %d\n", n["통과"], n["실패"], n["NOT RUN"], len(twins))
	for from, to := range twins {
		if !passed[to] {
			fmt.Printf("짝이 통과하지 않았습니다: %s → %s\n", from, to)
			bad = append(bad, to)
		}
	}
	if len(bad) > 0 || n["통과"] == 0 {
		os.Exit(1)
	}
}
