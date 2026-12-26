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
	"slices"
	"strings"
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
	gap  string
}

const (
	maxLine = 1 << 20
	maxName = 200 // 기록에 적는 이름 하나의 길이
)

// 기록이 빠진 까닭. 빠진 줄에 나쁜 결과가 있었을 수 있으므로, 그 뒤에 다시 되살려 봐야 초록이 된다.
const (
	GapTorn = "torn" // 마지막 줄을 쓰다가 꺼졌다
	GapCut  = "cut"  // 뒤의 줄이 없어졌다
	GapLost = "lost" // 결과를 쓰지 못했다
)

// ledgerHead 는 어디까지 썼는지 따로 적어 두는 것이다. 기록장의 뒤를 잘라 내면 사슬만으로는 알 수 없다.
type ledgerHead struct {
	Seq  int64  `json:"seq"`
	Hash string `json:"hash"`
}

func headPath(path string) string { return path + ".head" }
func gapPath(path string) string  { return path + ".gap" }

// MarkGap 은 기록이 빠졌다는 표시를 옆에 남긴다. 다시 켰을 때 잊지 않으려는 것이다.
func (l *Ledger) MarkGap(why string) { _ = os.WriteFile(gapPath(l.path), []byte(why), 0o600) }

// Gap 은 열 때 알게 된 빠진 기록이다. 부르는 쪽이 기록장에 적고 나서 CloseGap을 부른다.
func (l *Ledger) Gap() string { return l.gap }
func (l *Ledger) CloseGap()   { l.gap = ""; _ = os.Remove(gapPath(l.path)) }

// ErrLedgerBroken 은 사슬이 끊긴 기록장이다. 여기에 덧붙이지 않는다.
var ErrLedgerBroken = errors.New("기록장의 사슬이 끊겼습니다")

// OpenLedger 는 기록장을 열고 사슬을 확인한다. 쓰다가 꺼져 마지막 줄이 반만 남았으면 옆에 옮겨 두고 이어 쓴다.
func OpenLedger(path string) (*Ledger, error) {
	l := &Ledger{path: path}
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if b, err := os.ReadFile(gapPath(path)); err == nil {
		if l.gap = string(b); l.gap != GapTorn && l.gap != GapCut {
			l.gap = GapLost
		}
	}
	if i := bytes.LastIndexByte(data, '\n') + 1; i < len(data) {
		torn := fmt.Sprintf("%s.torn-%d", path, time.Now().UnixNano())
		if err := os.WriteFile(torn, data[i:], 0o600); err != nil {
			return nil, err
		}
		l.gap = GapTorn
		l.MarkGap(GapTorn)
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
	if l.gap == "" && !reaches(headPath(path), data, seq) {
		l.gap = GapCut
		l.MarkGap(GapCut)
	}
	return l, nil
}

// reaches 는 기록장이 전에 쓴 곳까지 그대로 있는지 본다.
func reaches(path string, data []byte, seq int64) bool {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) && seq == 0 {
		return true
	}
	var h ledgerHead
	if err != nil || json.Unmarshal(b, &h) != nil || h.Seq > seq || h.Seq < 1 {
		return false
	}
	for n := int64(1); ; n++ {
		line, rest, _ := bytes.Cut(data, []byte{'\n'})
		if n == h.Seq {
			return hash(line) == h.Hash
		}
		data = rest
	}
}

// trim 은 이름을 잘라 한 줄이 한도를 넘지 않게 한다. 이름이 길다고 실패한 결과를 못 적으면 실패가 숨는다.
func trim(l *[]string, most int) {
	*l = slices.Clone((*l)[:min(len(*l), most)])
	for i, s := range *l {
		if len(s) > maxName {
			(*l)[i] = strings.ToValidUTF8(s[:maxName], "") + "…"
		}
	}
}

func trimProblems(ps []Problem) {
	for i := range ps {
		trim(&ps[i].Sample, 20)
	}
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
		trimProblems(e.Run.Problems)
		e.Run.Format, e.Run.Seq, e.Run.Prev = FormatRun, l.seq+1, l.prev
		e.Run.Start, e.Run.End, e.Run.AsOf = e.Run.Start.UTC(), e.Run.End.UTC(), e.Run.AsOf.UTC()
		if e.Run.ID == "" {
			e.Run.ID = NewID("r")
		}
		v = e.Run
	case e.Drill != nil:
		trimProblems(e.Drill.Problems)
		trim(&e.Drill.Missing, 50)
		if e.Drill.Files != nil {
			trim(&e.Drill.Files.Names, 50)
		}
		if e.Drill.DB != nil {
			trim(&e.Drill.DB.Names, 50)
		}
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
	l.saveHead()
	return nil
}

// saveHead 가 실패해도 기록은 됐다. 옛 머리가 남으면 그 뒤로 잘린 것만 알아채지 못한다.
func (l *Ledger) saveHead() {
	b, _ := json.Marshal(ledgerHead{l.seq, l.prev})
	f, err := os.OpenFile(headPath(l.path)+".new", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return
	}
	_, err = f.Write(b)
	err = errors.Join(err, f.Sync(), f.Close())
	if err == nil {
		_ = os.Rename(f.Name(), headPath(l.path))
	}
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
