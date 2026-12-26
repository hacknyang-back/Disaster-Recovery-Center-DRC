//go:build windows

// score 는 GitHub의 일회용 Windows에서 쓰는 채점 도구다. 정답지를 먼저 적고, 자료를 만들고, 되살린 것을 정답지로만 채점한다.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/packaging/windows/answer"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(a []string) error {
	switch {
	case len(a) == 4 && a[0] == "plant": // plant 씨앗 정답지 폴더
		seed, err := strconv.ParseUint(a[1], 10, 32)
		if err != nil {
			return err
		}
		k := answer.Make(seed)
		if err := k.Save(a[2]); err != nil {
			return err
		}
		return k.Plant(a[3])
	case len(a) == 3 && a[0] == "grade": // grade 정답지 되살린폴더
		k, err := answer.Load(a[1])
		if err != nil {
			return err
		}
		g := k.Mark(a[2])
		b, _ := json.Marshal(g)
		fmt.Printf("%s\n%s\n", g, b)
		if !g.Perfect() {
			return fmt.Errorf("정답지와 다릅니다")
		}
		return nil
	case len(a) == 2 && a[0] == "lock": // lock 파일: 멈출 때까지 아무도 못 읽게 열어 둔다
		if _, err := answer.Lock(a[1]); err != nil {
			return err
		}
		fmt.Println("잠금")
		time.Sleep(6 * time.Hour)
		return nil
	}
	return fmt.Errorf("쓰는 법: score plant 씨앗 정답지 폴더 | grade 정답지 폴더 | lock 파일")
}
