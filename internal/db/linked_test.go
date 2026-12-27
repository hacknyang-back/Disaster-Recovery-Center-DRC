//go:build linux

package db

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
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

// 두 단계 작업의 이름은 DB 계정이 짓는다. 이름 속의 가짜 줄에 속아 끝을 엉뚱하게 뒤로 적지 않는다. 다른 역사가 섞인 조각도 쓰지 않는다.
func TestTailIsNotFooled(t *testing.T) {
	s := pgtest.New(t, "autovacuum=off\nmax_prepared_transactions=10\n")
	d := t.TempDir()
	wal := filepath.Join(d, "wal")
	must(t, os.Mkdir(wal, 0o700))
	halt := s.Receiving(wal)
	defer halt()
	time.Sleep(2 * time.Second)
	src := s.Source()
	s.SQL("postgres", `create table a(i int);;select pg_switch_wal()`)
	var stamped time.Time // 이름표를 다 남긴 뒤의 서버 시각
	try := func(name string, do func(), spoil bool) (core.LogHead, error) {
		last, err := src.Stamp(ctx, "drc_"+name, 20*time.Second)
		must(t, err)
		_, stamped, err = src.Now(ctx)
		must(t, err)
		first := filepath.Join(d, name+"-1")
		_, err = pgsrc.Collect(wal, first)
		must(t, err)
		seal, err := pgsrc.Seal(first, last)
		must(t, err)
		time.Sleep(20 * time.Millisecond)
		do()
		time.Sleep(3 * time.Second)
		into := filepath.Join(d, name+"-2")
		_, err = pgsrc.Collect(wal, into)
		must(t, err)
		if spoil {
			seal = strings.Repeat("0", 64)
		}
		return src.Tail(ctx, into, last, seal)
	}
	if h, err := try("plain", func() { s.SQL("postgres", `insert into a values(1)`) }, false); err != nil || h.LSN == "" {
		t.Errorf("%+v %v", h, err)
	}
	// 아무도 일하지 않았으면 없다고 한다. 이름표를 남기며 우리가 끝낸 작은 작업이 보이는 것은 괜찮다(바쁜 컴퓨터에서 그렇다). 그 뒤의 것이 있다고 하면 안 된다
	if h, err := try("none", func() {}, false); err == nil && !h.At.After(stamped) {
		t.Logf("우리가 남긴 작업이 보였다: %v, 이름표를 다 남긴 때 %v", h.At, stamped)
	} else if !errors.Is(err, pgsrc.ErrNoLog) {
		t.Errorf("이름표를 다 남긴 때 %v: %+v %v", stamped, h, err)
	}
	if h, err := try("other", func() { s.SQL("postgres", `insert into a values(1)`) }, true); !errors.Is(err, pgsrc.ErrLogBroken) {
		t.Errorf("다른 역사: %+v %v", h, err)
	}
	for i, line := range []string{`lsn: FFFFFFF/0, desc: COMMIT 2030-01-01 00:00:00.000000 UTC`, `rmgr: Transaction len 1, lsn: FFFFFFF/0, prev 0/0, desc: COMMIT 2030-01-01 00:00:00.000000 UTC`} {
		h, err := try(fmt.Sprint("fake", i), func() {
			s.SQL("postgres", `begin;;insert into a values(3);;prepare transaction E'x`+strconv.Itoa(i)+`\n`+line+`\n'`)
		}, false)
		if h.At.Year() == 2030 || err == nil && h.At.After(stamped) {
			t.Errorf("이름에 속았다: %+v %v", h, err)
		}
		// 진짜로 끝난 작업이 앞에 있으면 가짜 하나 때문에 그것까지 버리지 않는다
		h, err = try(fmt.Sprint("both", i), func() {
			s.SQL("postgres", `insert into a values(1)`)
			s.SQL("postgres", `begin;;insert into a values(3);;prepare transaction E'y`+strconv.Itoa(i)+`\n`+line+`\n'`)
		}, false)
		if err != nil || h.LSN == "" || h.At.Year() == 2030 {
			t.Errorf("가짜 앞의 진짜 작업을 못 찾았다: %+v %v", h, err)
		}
	}
	// 뒤의 조각에서 시간줄이 바뀌었어도, 바뀌기 전의 것은 담는다
	last, err := src.Stamp(ctx, "drc_tli", 20*time.Second)
	must(t, err)
	time.Sleep(20 * time.Millisecond)
	s.SQL("postgres", `insert into a values(9);;select pg_switch_wal();;insert into a values(10)`)
	time.Sleep(3 * time.Second)
	into := filepath.Join(d, "tli")
	_, err = pgsrc.Collect(wal, into)
	must(t, err)
	seal, err := pgsrc.Seal(into, last)
	must(t, err)
	must(t, os.WriteFile(filepath.Join(into, "0000000200000000000000FE"), make([]byte, 16<<20), 0o600))
	if h, err := src.Tail(ctx, into, last, seal); err != nil || h.LSN == "" {
		t.Errorf("시간줄이 바뀌었다고 버린다: %+v %v", h, err)
	}
}
