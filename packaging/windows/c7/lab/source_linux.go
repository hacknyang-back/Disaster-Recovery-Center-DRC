//go:build linux && c7lab

package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/app"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine/kopia"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/paper"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/packaging/windows/c7/fixture"
)

// PID 1 안에서만 실행한다. 시험 발신용 키로 사본을 올리고, 복구 종이는
// 직렬 통로에서 시험 프로세스의 메모리로만 넘긴다. 상태와 원본은 RAM에 남는다.
func send(b []byte) ([]byte, int) {
	var input paper.Paper
	if json.Unmarshal(b, &input) != nil || input.Store.Bucket != "noah-test" || input.Store.Prefix != "noah/test/" || input.Password != "" || input.AccessKey == "" || input.SecretKey == "" {
		return nil, 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	const src = "/tmp/src"
	deep := filepath.Join(src, "English", "한글 & 기호", strings.Repeat("길", 85), strings.Repeat("길", 19), strings.Repeat("a", 120))
	if os.MkdirAll(filepath.Join(deep, "empty"), 0700) != nil {
		return nil, 2
	}
	data := make([]byte, 1<<20)
	rand.Read(data)
	if os.WriteFile(src+"/장부.bin", data, 0600) != nil {
		return nil, 3
	}
	for _, n := range []int{0, 17, 8191, 131073} {
		if os.WriteFile(filepath.Join(deep, fmt.Sprintf("문서[%d].bin", n)), data[:n], 0600) != nil {
			return nil, 4
		}
	}
	tree, err := fixture.Tree(src)
	if err != nil {
		return nil, 5
	}
	a, err := app.Open(app.Options{Dir: "/tmp/state", Engine: "/kopia", Programs: "/"})
	if err != nil {
		return nil, 6
	}
	defer a.Close()
	item, err := a.AddFolder(src, "합성")
	if err != nil {
		return nil, 7
	}
	store, err := a.AddOffice(ctx, "/tmp/repo")
	if err != nil {
		return nil, 8
	}
	finish := make(chan struct{})
	run, stop := context.WithCancel(ctx)
	go func() { defer close(finish); a.Run(run, false) }()
	j, err := a.Wait(ctx, a.Backup(item).ID)
	stop()
	<-finish
	if err != nil || j.Error != "" {
		return nil, 9
	}
	if r, ok := j.Result.(core.Run); !ok || r.Result != core.ResOK {
		return nil, 10
	}
	_, sheet, err := a.MakePaper(store)
	if err != nil {
		return nil, 11
	}
	e := kopia.Engine{Path: "/kopia", TempDir: "/tmp"}
	x, err := e.Open(ctx, engine.Repo{Path: "/tmp/repo"}, engine.Secrets{Password: engine.NewSecret(sheet.Password)}, engine.OpenOpts{ReadOnly: true})
	if err != nil {
		return nil, 12
	}
	defer x.Close()
	dst := engine.Repo{Endpoint: "127.0.0.1:17865", Insecure: true, Bucket: input.Store.Bucket, Prefix: input.Store.Prefix, Region: input.Store.Region}
	_, err = x.CopyTo(ctx, dst, engine.Secrets{AccessKey: input.AccessKey, SecretKey: engine.NewSecret(input.SecretKey)}, engine.Limits{}, nil)
	if err != nil {
		return nil, 13
	}
	out, err := json.Marshal(struct {
		OS    string
		Sheet paper.Paper
		Tree  []fixture.Entry
	}{runtime.GOOS, sheet, tree})
	if err != nil {
		return nil, 14
	}
	return out, 0
}
