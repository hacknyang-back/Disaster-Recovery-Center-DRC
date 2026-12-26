//go:build linux

// drc-guard 는 1분마다 한 번 켜져 DB 디스크의 빈자리를 보고 끝난다. 일꾼이 죽어 있어도 돈다.
package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/app"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/guard"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform/local"
)

func main() {
	home := app.DefaultDir()
	if _, err := guard.Look(context.Background(), home, local.New(filepath.Join(home, "secrets")), func(s string) { fmt.Println(s) }); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
