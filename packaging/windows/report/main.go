// report 는 go test -json의 결과를 센다: 통과, 실패, 건너뜀(NOT RUN)과 그 까닭. 건너뛴 것을 통과로 세지 않는다.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

func main() {
	f, err := os.Open(os.Args[1])
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	defer f.Close()
	type line struct{ Action, Package, Test, Output string }
	said, n := map[string]string{}, map[string]int{}
	var bad, skipped []string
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
			}
		}
	}
	for _, k := range bad {
		fmt.Printf("\n### 실패 %s\n%s", k, said[k])
	}
	for _, k := range skipped {
		fmt.Printf("\nNOT RUN %s: %s", k, strings.TrimSpace(strings.ReplaceAll(said[k], "\n", " ")))
	}
	fmt.Printf("\n\n통과 %d, 실패 %d, NOT RUN %d\n", n["통과"], n["실패"], n["NOT RUN"])
}
