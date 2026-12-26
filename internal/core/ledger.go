package core

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"
)

// Ledger 는 덧붙이기만 하는 기록장이다. 줄마다 앞줄의 해시를 적어, 중간이 빠지거나 바뀌면 드러난다.
// 쓰는 것은 일꾼 하나뿐이다. 컴퓨터를 통째로 빼앗은 사람이 처음부터 다시 만드는 것까지는 막지 못한다.
type Ledger struct {
	mu   sync.Mutex
	path string
	seq  int64
	prev string
	size int64 // 우리가 마지막으로 쓴 곳. 다르면 남이 건드린 것이다
}

const maxLine = 1 << 20

// ErrLedgerBroken 은 사슬이 끊긴 기록장이다. 여기에 덧붙이지 않는다.
var ErrLedgerBroken = errors.New("기록장의 사슬이 끊겼습니다")

// OpenLedger 는 기록장을 열고 사슬을 확인한다. 쓰다가 꺼져 마지막 줄이 반만 남았으면 옆에 옮겨 두고 이어 쓴다.
func OpenLedger(path string) (*Ledger, error) {
	l := &Ledger{path: path}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return l, nil
	}
	if err != nil {
		return nil, err
	}
	if i := bytes.LastIndexByte(data, '\n') + 1; i < len(data) {
		torn := fmt.Sprintf("%s.torn-%d", path, time.Now().UnixNano())
		if err := os.WriteFile(torn, data[i:], 0o600); err != nil {
			return nil, err
		}
		if err := os.Truncate(path, int64(i)); err != nil {
			return nil, err
		}
		data = data[:i]
	}
	_, seq, prev, bad := readChain(data)
	if bad != "" {
		return nil, fmt.Errorf("%w: %s", ErrLedgerBroken, bad)
	}
	l.seq, l.prev, l.size = seq, prev, int64(len(data))
	return l, nil
}

// ReadLedger 는 모든 증거를 읽는다. 사슬이 끊겼으면 읽은 것 뒤에 Bad를 붙인다. 그러면 아무것도 초록이 되지 않는다.
func ReadLedger(path string) ([]Evidence, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return []Evidence{{Bad: "기록장을 읽지 못했습니다"}}, err
	}
	evs, _, _, bad := readChain(data)
	if bad != "" {
		evs = append(evs, Evidence{Bad: bad})
	}
	return evs, nil
}

func readChain(data []byte) (evs []Evidence, seq int64, prev, bad string) {
	for n := 1; len(data) > 0; n++ {
		line, rest, whole := bytes.Cut(data, []byte{'\n'})
		data = rest
		if !whole {
			return evs, seq, prev, fmt.Sprintf("%d번째 줄이 도중에 끊겼습니다", n)
		}
		if len(line) > maxLine {
			return evs, seq, prev, fmt.Sprintf("%d번째 줄이 너무 깁니다", n)
		}
		e := ParseEvidence(line)
		s, p := e.link()
		if e.Bad == "" && (s != seq+1 || p != prev) {
			return evs, seq, prev, fmt.Sprintf("%d번째 줄이 앞줄과 이어지지 않습니다", n)
		}
		if e.Bad != "" {
			var head struct {
				Seq  int64  `json:"seq"`
				Prev string `json:"prev"`
			}
			if json.Unmarshal(line, &head) != nil || head.Seq != seq+1 || head.Prev != prev {
				return append(evs, e), seq, prev, fmt.Sprintf("%d번째 줄을 읽을 수 없습니다", n)
			}
		}
		evs = append(evs, e)
		seq, prev = seq+1, hash(line)
	}
	return
}

func (e Evidence) link() (int64, string) {
	switch {
	case e.Run != nil:
		return e.Run.Seq, e.Run.Prev
	case e.Drill != nil:
		return e.Drill.Seq, e.Drill.Prev
	case e.Check != nil:
		return e.Check.Seq, e.Check.Prev
	}
	return 0, ""
}

func hash(b []byte) string { h := sha256.Sum256(b); return "sha256:" + hex.EncodeToString(h[:]) }

// Append 는 한 줄을 덧붙이고 디스크에 닿은 것까지 확인한다. 형식, 번호, 차례, 앞줄의 해시는 여기서만 붙인다.
func (l *Ledger) Append(e *Evidence) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	var v any
	switch {
	case e.Run != nil:
		e.Run.Format, e.Run.Seq, e.Run.Prev = FormatRun, l.seq+1, l.prev
		e.Run.Start, e.Run.End, e.Run.AsOf = e.Run.Start.UTC(), e.Run.End.UTC(), e.Run.AsOf.UTC()
		if e.Run.ID == "" {
			e.Run.ID = NewID("r")
		}
		v = e.Run
	case e.Drill != nil:
		e.Drill.Format, e.Drill.Seq, e.Drill.Prev = FormatDrill, l.seq+1, l.prev
		e.Drill.Start, e.Drill.End = e.Drill.Start.UTC(), e.Drill.End.UTC()
		if e.Drill.ID == "" {
			e.Drill.ID = NewID("d")
		}
		v = e.Drill
	case e.Check != nil:
		e.Check.Format, e.Check.Seq, e.Check.Prev, e.Check.At = FormatCheck, l.seq+1, l.prev, e.Check.At.UTC()
		if e.Check.ID == "" {
			e.Check.ID = NewID("c")
		}
		v = e.Check
	default:
		return errors.New("빈 기록은 쓰지 않습니다")
	}
	line, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if back := ParseEvidence(line); back.Bad != "" { // 다시 못 읽을 것은 쓰지 않는다
		return fmt.Errorf("쓸 수 없는 기록입니다: %s", back.Bad)
	}
	if len(line) > maxLine {
		return errors.New("기록 한 줄이 너무 깁니다")
	}
	f, err := os.OpenFile(l.path, os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if at, err := f.Seek(0, io.SeekEnd); err != nil || at != l.size {
		return fmt.Errorf("%w: 다른 프로그램이 기록장을 고쳤습니다", ErrLedgerBroken)
	}
	if _, err = f.Write(append(line, '\n')); err == nil {
		err = f.Sync()
	}
	if err != nil {
		_ = f.Truncate(l.size)
		return err
	}
	l.seq, l.prev, l.size = l.seq+1, hash(line), l.size+int64(len(line))+1
	return nil
}

// NewID 는 다시 쓰지 않는 번호다. 앞은 시각, 뒤는 무작위라서 적은 차례대로 늘어선다.
func NewID(kind string) string {
	const abc = "0123456789abcdefghjkmnpqrstvwxyz"
	ms, b := time.Now().UnixMilli(), make([]byte, 10)
	_, _ = rand.Read(b)
	out := make([]byte, 0, 19)
	for i := 45; i >= 0; i -= 5 {
		out = append(out, abc[ms>>i&31])
	}
	for _, x := range b {
		out = append(out, abc[x&31])
	}
	return kind + "_" + string(out[1:])
}
