package core

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func filled(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "ledger.jsonl")
	l, err := OpenLedger(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range green().ev {
		if err := l.Append(&e); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

func judgeFile(t *testing.T, p string) string {
	t.Helper()
	evs, _ := ReadLedger(p)
	return Judge(green().t, evs, t0).Answer.Color
}

func TestLedgerRoundTrip(t *testing.T) {
	p := filled(t)
	if c := judgeFile(t, p); c != "green" {
		t.Fatalf("기록장을 거치니 답이 바뀌었다: %s", c)
	}
	l, err := OpenLedger(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Append(&Evidence{Check: &Check{Target: "t_1", What: "heartbeat", At: t0}}); err != nil {
		t.Fatal(err)
	}
}

func TestLedgerTamperingIsNeverGreen(t *testing.T) {
	good, _ := os.ReadFile(filled(t))
	lines := bytes.SplitAfter(good, []byte("\n"))
	join := func(ls ...[]byte) []byte { return bytes.Join(ls, nil) }
	for name, data := range map[string][]byte{
		"중간 줄을 지움":   join(append(append([][]byte{}, lines[:3]...), lines[4:]...)...),
		"두 줄을 바꿈":    join(lines[0], lines[2], lines[1], join(lines[3:]...)),
		"글자를 고침":     bytes.Replace(good, []byte(`"hash_equal":98`), []byte(`"hash_equal":99`), 1),
		"모르는 판":      bytes.Replace(good, []byte("drc-drill/1"), []byte("drc-drill/9"), 1),
		"쓰레기 줄":      append(append([]byte{}, good...), []byte("쓰레기\n")...),
		"반만 쓴 마지막 줄": good[:len(good)-20],
	} {
		p := filepath.Join(t.TempDir(), "l")
		if bytes.Equal(data, good) {
			t.Fatalf("%s: 시험 자료가 바뀌지 않았다", name)
		}
		_ = os.WriteFile(p, data, 0o600)
		if c := judgeFile(t, p); c == "green" {
			t.Errorf("%s: 거짓 초록", name)
		}
	}
}

func TestLedgerRepairsOnlyTornTail(t *testing.T) {
	p := filled(t)
	data, _ := os.ReadFile(p)
	_ = os.WriteFile(p, data[:len(data)-20], 0o600)
	l, err := OpenLedger(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Append(&Evidence{Check: &Check{Target: "t_1", What: "heartbeat", At: t0}}); err != nil {
		t.Fatal(err)
	}
	if torn, _ := filepath.Glob(p + ".torn-*"); len(torn) != 1 {
		t.Fatal("반만 쓴 줄을 남겨 두지 않았다")
	}
	_ = os.WriteFile(p, bytes.Replace(data, []byte(`"hash_equal":98`), []byte(`"hash_equal":99`), 1), 0o600)
	if _, err := OpenLedger(p); !errors.Is(err, ErrLedgerBroken) {
		t.Fatalf("끊긴 사슬에 이어 쓰려 한다: %v", err)
	}
}

func TestLedgerRefusesForeignWriter(t *testing.T) {
	p := filled(t)
	l, _ := OpenLedger(p)
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.WriteString("{}\n")
	f.Close()
	if err := l.Append(&Evidence{Check: &Check{Target: "t_1", What: "heartbeat", At: time.Now()}}); !errors.Is(err, ErrLedgerBroken) {
		t.Fatalf("남이 고친 기록장에 이어 썼다: %v", err)
	}
}
