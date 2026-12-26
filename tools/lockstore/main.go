//go:build linux

// lockstore 는 연습용 잠긴 저장소(versitygw)를 이 컴퓨터 안에만 켠다. 화면을 만들고 시연할 때 쓴다. 진짜 저장소가 아니다.
// 쓰는 법: DRC_TEST_VGW=/경로/versitygw go run ./tools/lockstore <빈 폴더> <자리/>
// 켜지면 <빈 폴더>/keys.json에 주소와 열쇠를 적고, 끌 때까지(Ctrl+C) 기다린다. 사용자 신호(USR1)를 받으면 모든 조각을 덮고 숨기는 공격을 흉내 낸다.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/s3/s3test"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	if len(os.Args) != 3 {
		return fmt.Errorf("쓰는 법: lockstore <빈 폴더> <자리/>")
	}
	dir, prefix := os.Args[1], os.Args[2]
	s, stop, err := s3test.Start(os.Getenv("DRC_TEST_VGW"), dir, 30, prefix)
	if err != nil {
		return err
	}
	defer stop()
	b, _ := json.Marshal(map[string]any{"endpoint": s.Endpoint, "bucket": s.Bucket, "prefix": prefix, "region": "us-east-1", "up": s.Up, "read": s.Read, "lock": s.Lock, "clean": s.Clean})
	if err := os.WriteFile(filepath.Join(dir, "keys.new"), b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(filepath.Join(dir, "keys.new"), filepath.Join(dir, "keys.json")); err != nil {
		return err
	}
	c := make(chan os.Signal, 1)
	signal.Notify(c, os.Interrupt, syscall.SIGTERM, syscall.SIGUSR1)
	for x := range c {
		if x != syscall.SIGUSR1 {
			return nil
		}
		n, err := s.Attack(prefix)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "attacked"), fmt.Append(nil, n), 0o600); err != nil {
			return err
		}
	}
	return nil
}
