//go:build noahmeasure

package s3

import (
	"io"
	"net/http"
	"sync/atomic"
)

var opened, closed atomic.Int64

type countedBody struct {
	io.ReadCloser
	done atomic.Bool
}

func (b *countedBody) Close() error {
	err := b.ReadCloser.Close()
	if !b.done.Swap(true) {
		closed.Add(1)
	}
	return err
}
func monitorResponse(r *http.Response) { opened.Add(1); r.Body = &countedBody{ReadCloser: r.Body} }
func BodyCounts() (int64, int64)       { return opened.Load(), closed.Load() }
