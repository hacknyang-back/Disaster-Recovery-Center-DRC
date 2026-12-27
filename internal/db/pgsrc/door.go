package pgsrc

import (
	"context"
	"fmt"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/dbsrc"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgsum"
)

// Door 는 앱이 DB의 종류를 모르고 쓰는 문이다.
type Door struct{ Source }

var _ dbsrc.Source = Door{}

func (d Door) Open(ctx context.Context, dir string, fresh bool) (made bool, err error) {
	if made, err = d.MakeSlot(ctx); err != nil || made || !fresh {
		return
	}
	if err = d.DropSlot(ctx); err == nil {
		_, err = d.MakeSlot(ctx)
	}
	return true, err
}

func (d Door) Leave(ctx context.Context) (byHand string, err error) {
	return fmt.Sprintf("SELECT pg_drop_replication_slot('%s');", d.Slot), d.DropSlot(ctx)
}

// Watch 는 할 일이 없다. PostgreSQL의 변경 기록에는 끝난 때가 적힌다.
func (d Door) Watch(context.Context, string) {}

func (d Door) BaseFrom(root string) (string, error) { return StartWAL(root) }

func (d Door) Stamp(ctx context.Context, _, name string, wait time.Duration) (core.LogHead, error) {
	return d.Source.Stamp(ctx, name, wait)
}

func (d Door) Now(ctx context.Context) (uint64, time.Time, error) {
	l, at, err := d.Source.Now(ctx)
	return uint64(l), at, err
}

func (d Door) Pos(s string) (uint64, error) {
	l, err := pgsum.ParseLSN(s)
	return uint64(l), err
}

func (d Door) Collect(dir, into string, _ core.LogHead) (string, error) { return Collect(dir, into) }

func (d Door) Linked(ctx context.Context, dir string, last core.LogHead, _ string, h core.LogHead) error {
	return d.Source.Linked(ctx, dir, last, h)
}

func (d Door) Seal(dir string, h core.LogHead) (string, error) { return Seal(dir, h) }

func (d Door) Trim(dir, from string) error { return Trim(dir, from) }
