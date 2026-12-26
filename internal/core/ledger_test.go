package core

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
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

// 사슬은 가운데가 바뀐 것만 알려 준다. 뒤를 잘라 낸 것, 쓰다가 꺼진 것은 따로 적어 둔 표시로 안다. 두 번 다시 켜도 잊지 않아야 한다.
func TestLedgerNoticesALostTail(t *testing.T) {
	gap := func(p string) string {
		t.Helper()
		l, err := OpenLedger(p)
		if err != nil {
			t.Fatal(err)
		}
		return l.Gap()
	}
	p := filled(t)
	if g := gap(p); g != "" {
		t.Fatalf("멀쩡한데 빠졌다고 한다: %s", g)
	}
	data, _ := os.ReadFile(p)
	lines := bytes.SplitAfter(data, []byte("\n"))
	for name, c := range map[string]struct {
		data []byte
		want string
	}{
		"반만 쓴 마지막 줄":  {data[:len(data)-20], GapTorn},
		"마지막 줄을 지움":   {bytes.Join(lines[:len(lines)-2], nil), GapCut},
		"첫 줄만 남김":     {lines[0], GapCut},
		"통째로 비움":      {nil, GapCut},
		"다른 기록장으로 바꿈": {nil, GapCut},
	} {
		p := filled(t)
		_ = os.WriteFile(p, c.data, 0o600)
		if name == "다른 기록장으로 바꿈" {
			_ = os.Remove(p)
		}
		for range 2 {
			if g := gap(p); g != c.want {
				t.Errorf("%s: %q", name, g)
			}
		}
		l, _ := OpenLedger(p)
		if err := l.Append(&Evidence{Check: &Check{Target: "t_1", What: "ledger", At: t0, Value: CheckValue{Reason: l.Gap()}}}); err != nil {
			t.Fatal(err)
		}
		l.CloseGap()
		if g := gap(p); g != "" {
			t.Errorf("%s: 적은 뒤에도 %q", name, g)
		}
	}
}

func TestLongNamesDoNotHideTheResult(t *testing.T) {
	p := filled(t)
	l, _ := OpenLedger(p)
	var many []string
	for range 5000 {
		many = append(many, strings.Repeat("\x01가", 1500))
	}
	d := *green().find("d_up_s_nas").Drill
	d.Result, d.Missing, d.Problems = ResMismatch, many, []Problem{{Code: "corrupt", Sample: many}}
	d.Files = &FileCompare{Total: 1, Mismatch: 1, Names: many}
	if err := l.Append(&Evidence{Drill: &d}); err != nil {
		t.Fatalf("실패한 결과를 적지 못했다: %v", err)
	}
	if evs, _ := ReadLedger(p); evs[len(evs)-1].Drill == nil || evs[len(evs)-1].Drill.Files.Mismatch != 1 {
		t.Error("적은 것을 다시 읽지 못한다")
	}
	if len(many[0]) < 1000 {
		t.Error("부르는 쪽의 이름까지 잘랐다")
	}
}
