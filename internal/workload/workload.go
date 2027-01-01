// Package workload carries limits and optional counters for one job, never the whole process.
package workload

import (
	"context"
	"io"
	"time"
)

type key struct{}
type Record func(name string, value int64)
type Settings struct {
	Gentle       bool
	ProbeWorkers int // 계측할 때만 동시 작업 수를 기본 한도보다 낮춘다
	Measure      Record
}

func With(ctx context.Context, s Settings) context.Context { return context.WithValue(ctx, key{}, s) }
func Get(ctx context.Context) Settings                     { s, _ := ctx.Value(key{}).(Settings); return s }

func Time(ctx context.Context, name string) func() {
	record := Get(ctx).Measure
	if record == nil {
		return func() {}
	}
	start := time.Now()
	return func() { record(name, time.Since(start).Nanoseconds()) }
}

type counted struct {
	io.ReadSeeker
	record Record
}

func (r counted) Read(b []byte) (int, error) {
	n, e := r.ReadSeeker.Read(b)
	r.record("repository_bytes", int64(n))
	return n, e
}
func Repository(ctx context.Context, src io.ReadSeeker) io.ReadSeeker {
	if f := Get(ctx).Measure; f != nil {
		return counted{src, f}
	}
	return src
}
