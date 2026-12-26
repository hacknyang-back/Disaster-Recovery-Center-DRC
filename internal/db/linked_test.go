//go:build linux

package db

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgsrc"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgsum"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgtest"
)

// 이름표가 1MB의 경계에 걸쳐 적혀도 이어진 것으로 읽어야 한다. 전에는 끊겼다고 했다. 다섯 주에 한 번쯤 만난다.
func TestLinkedAcrossABoundary(t *testing.T) {
	s := pgtest.New(t, "autovacuum=off\n")
	d := t.TempDir()
	wal := filepath.Join(d, "wal")
	must(t, os.Mkdir(wal, 0o700))
	halt := s.Receiving(wal)
	defer halt()
	time.Sleep(2 * time.Second)
	src := s.Source()
	c := s.Admin("postgres")
	defer c.Close()
	pos := func() uint64 {
		v, err := c.One(ctx, `select pg_current_wal_insert_lsn()::text`)
		must(t, err)
		l, err := pgsum.ParseLSN(v)
		must(t, err)
		return uint64(l)
	}
	const mb = 1 << 20
	got := 0
	for try := 0; try < 12 && got < 2; try++ {
		for {
			p := pos()
			left := mb - p%mb
			if left <= 88 && left >= 24 {
				break
			}
			n := int64(left) - 160 - int64(left/8192)*24
			if n < 1 {
				n = 1
			}
			if left < 24 {
				n = 1
			}
			_, err := c.One(ctx, `select pg_logical_emit_message(false,'x',repeat('x',$1::int))::text`, strconv.FormatInt(n, 10))
			must(t, err)
		}
		before := pos()
		a, err := src.Stamp(ctx, fmt.Sprintf("drc_a%d", try), 20*time.Second)
		must(t, err)
		end, _ := pgsum.ParseLSN(a.LSN)
		b, err := src.Stamp(ctx, fmt.Sprintf("drc_b%d", try), 20*time.Second)
		must(t, err)
		into := filepath.Join(d, fmt.Sprint("c", try))
		_, err = pgsrc.Collect(wal, into)
		must(t, err)
		e := src.Linked(ctx, into, a, b)
		straddle := before/mb != uint64(end)/mb
		t.Logf("before %X end %s straddle=%v broken=%v", before, a.LSN, straddle, errors.Is(e, pgsrc.ErrLogBroken))
		if straddle {
			got++
			if e != nil {
				t.Errorf("이어져 있는데 끊겼다고 한다: %v", e)
			}
		} else if e != nil {
			t.Errorf("%v", e)
		}
	}
	// 조각을 막 바꾼 다음. 앞 조각의 끝은 빈칸이다
	for i := range 2 {
		_, err := c.One(ctx, `select pg_switch_wal()::text`)
		must(t, err)
		a, err := src.Stamp(ctx, fmt.Sprintf("drc_c%d", i), 20*time.Second)
		must(t, err)
		b, err := src.Stamp(ctx, fmt.Sprintf("drc_d%d", i), 20*time.Second)
		must(t, err)
		into := filepath.Join(d, fmt.Sprint("s", i))
		_, err = pgsrc.Collect(wal, into)
		must(t, err)
		if err := src.Linked(ctx, into, a, b); err != nil {
			t.Errorf("조각을 바꾼 뒤 끊겼다고 한다: %v", err)
		}
	}
	if got == 0 {
		t.Skip("경계에 걸친 이름표를 만들지 못했다")
	}
}

// 서버에 "작업은 2초 안에"라는 설정이 있어도 큰 표를 끝까지 센다.
func TestCountsUnderATransactionTimeout(t *testing.T) {
	s := pgtest.New(t, "transaction_timeout='2s'\n")
	s.SQL("postgres", `set transaction_timeout=0;; create table big as select i a, repeat(md5(i::text),20) b from generate_series(1,1500000) i`)
	d := t.TempDir()
	halt := s.Receiving(d)
	defer halt()
	time.Sleep(2 * time.Second)
	if m, none, try, err := s.Source().Mark(ctx, d, nil, 60*time.Second, nil); err != nil || len(m) == 0 || len(none) > 0 {
		t.Fatalf("기준점 %d개, 못 얻은 것 %v, %+v, %v", len(m), none, try, err)
	}
}
