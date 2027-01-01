package s3

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"
)

// 각 PUT이 첫 덩어리를 바로 보낸다면 작은 파일은 한도를 무시하게 된다.
func TestSharedUploadBudget(t *testing.T) {
	var p uploadPace
	var group sync.WaitGroup
	start := time.Now()
	for range 4 {
		group.Go(func() {
			for range 8 {
				r := &slow{ctx: t.Context(), pace: &p, r: bytes.NewReader(make([]byte, 8192)), rate: 1 << 20}
				if n, err := io.Copy(io.Discard, r); err != nil || n != 8192 {
					t.Error("전송 중단", err)
				}
			}
		})
	}
	group.Wait()
	if d := time.Since(start); d < 235*time.Millisecond {
		t.Fatal("작은 조각이 한도를 넘음", d)
	}
}
func TestCancelDuringPacing(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r := &slow{ctx: ctx, r: bytes.NewReader([]byte("x")), pace: &uploadPace{}, rate: 1}
	if n, e := r.Read(make([]byte, 1)); n != 0 || !errors.Is(e, context.Canceled) {
		t.Fatal(n, e)
	}
}
