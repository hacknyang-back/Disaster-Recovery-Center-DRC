// Package mylog 는 MariaDB와 MySQL의 변경 기록(binlog)을 읽는다. 어디까지 온전한지, 어디서 멈출지를 정하는 데 쓴다. 내용을 되돌리는 일은 서버의 도구가 한다.
package mylog

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

var (
	// ErrCut 은 조각이 가운데에서 끊겼거나 바뀐 것이다.
	ErrCut = errors.New("변경 기록이 가운데에서 끊겼거나 바뀌었습니다")
	// ErrGap 은 조각 하나가 통째로 없는 것이다.
	ErrGap = errors.New("변경 기록의 조각이 빠졌습니다")
)

// Pos 는 변경 기록 안의 자리다. 파일의 이름과 그 안의 자리.
type Pos struct {
	File string
	Off  int64
}

var name = regexp.MustCompile(`^[^/\\\x00-\x1f.][^/\\\x00-\x1f]{0,200}\.([0-9]{6,8})$`)

// Number 는 조각의 번호다. 이름이 조각의 것이 아니면 0이다.
func Number(file string) uint64 {
	m := name.FindStringSubmatch(file)
	if m == nil {
		return 0
	}
	n, _ := strconv.ParseUint(m[1], 10, 32)
	if n >= 1<<24 {
		return 0
	}
	return n
}

// ParsePos 는 "이름:자리"를 읽는다.
func ParsePos(s string) (p Pos, err error) {
	i := strings.LastIndexByte(s, ':')
	if i > 0 {
		p.File = s[:i]
		p.Off, err = strconv.ParseInt(s[i+1:], 10, 64)
	}
	if i <= 0 || err != nil || Number(p.File) == 0 || p.Off < 0 || p.Off >= 1<<40 {
		return Pos{}, fmt.Errorf("변경 기록의 자리를 읽지 못했습니다: %.80q", s)
	}
	return p, nil
}

func (p Pos) String() string { return p.File + ":" + strconv.FormatInt(p.Off, 10) }

// Num 은 커지기만 하는 수로 적은 자리다. 위 24비트가 조각의 번호, 아래 40비트가 그 안의 자리다.
func (p Pos) Num() uint64 { return Number(p.File)<<40 | uint64(p.Off) }

// First 는 이 조각의 첫 자리를 저장소의 이름표에 적는 모양(24자)이다.
func First(file string) string { return fmt.Sprintf("00000000%016X", Number(file)<<40) }

// Files 는 폴더에 있는 조각의 이름이다. 번호 순서다.
func Files(dir string) (out []string, err error) {
	l, err := os.ReadDir(dir)
	for _, e := range l {
		if e.Type().IsRegular() && Number(e.Name()) > 0 {
			out = append(out, e.Name())
		}
	}
	slices.SortFunc(out, func(a, b string) int { return int(int64(Number(a)) - int64(Number(b))) })
	return
}

// Whole 은 두 조각과 그 사이가 빠짐없이 있는지 보고, 그 이름들을 준다.
func Whole(dir, from, to string) ([]string, error) {
	l, err := Files(dir)
	if err != nil {
		return nil, err
	}
	i, j := slices.Index(l, from), slices.Index(l, to)
	if i < 0 || j < i {
		return nil, fmt.Errorf("%w: %s부터 %s까지", ErrGap, from, to)
	}
	l = l[i : j+1]
	base := strings.TrimSuffix(from, filepath.Ext(from))
	for k, f := range l {
		if Number(f) != Number(from)+uint64(k) || strings.TrimSuffix(f, filepath.Ext(f)) != base {
			return nil, fmt.Errorf("%w: %s 앞", ErrGap, f)
		}
	}
	return l, nil
}

// Tx 는 끝난 작업 하나다.
type Tx struct {
	From, To Pos
	At       time.Time // 끝난 시각. Coarse면 그 초의 처음이다
	Coarse   bool
	Changes  bool // 글(STATEMENT)로 적힌 고치기가 들어 있다
}

// 우리가 알아야 하는 사건의 번호.
const (
	evQuery       = 2
	evStop        = 3
	evRotate      = 4
	evFormat      = 15
	evXid         = 16
	evGtid        = 33
	evAnonymous   = 34
	evXAPrepare   = 38
	evPayload     = 40
	evGtidTagged  = 42
	evMariaGtid   = 162
	evMariaCrypt  = 164
	evMariaQueryZ = 165
)

const maxEvent = 1<<30 + 1<<20 // 서버가 허락하는 가장 큰 사건(1GB)과 머리

type event struct {
	at       uint32
	kind     byte
	from, to int64
	body     []byte // 앞부분만(많아야 head 바이트)
}

const head = 64 << 10

// reader 는 조각 하나를 사건마다 읽는다. 합계(CRC32)가 있으면 확인한다.
type reader struct {
	f   *os.File
	b   *bufio.Reader
	off int64
	sum bool // 사건마다 합계가 붙어 있다
	buf []byte
}

func open(path string) (*reader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	r := &reader{f: f, b: bufio.NewReaderSize(f, 1<<20), buf: make([]byte, 0, head)}
	var m [4]byte
	if _, err := io.ReadFull(r.b, m[:]); err != nil || string(m[:]) != "\xfebin" {
		f.Close()
		return nil, fmt.Errorf("%w: %s의 머리가 없습니다", ErrCut, filepath.Base(path))
	}
	r.off = 4
	e, err := r.next()
	if err != nil || e.kind != evFormat {
		f.Close()
		return nil, fmt.Errorf("%w: %s의 첫 사건이 없습니다(%v)", ErrCut, filepath.Base(path), err)
	}
	return r, nil
}

// next 는 다음 사건이다. 조각의 끝이면 io.EOF, 가운데에서 끊겼으면 ErrCut이다.
func (r *reader) next() (e event, err error) {
	var h [19]byte
	n, err := io.ReadFull(r.b, h[:])
	if n == 0 && err == io.EOF {
		return e, io.EOF
	}
	cut := func(why string) (event, error) { return e, fmt.Errorf("%w: %d에서 %s", ErrCut, r.off, why) }
	if err != nil {
		return cut("머리가 모자랍니다")
	}
	size := int64(binary.LittleEndian.Uint32(h[9:]))
	next := binary.LittleEndian.Uint32(h[13:])
	e = event{at: binary.LittleEndian.Uint32(h[:]), kind: h[4], from: r.off, to: r.off + size}
	if size < 19 || size > maxEvent {
		return cut("크기가 이상합니다")
	}
	if next != 0 && next != uint32(e.to) {
		return cut("다음 자리가 맞지 않습니다")
	}
	left := size - 19
	keep := min(left, head)
	r.buf = r.buf[:keep]
	if _, err := io.ReadFull(r.b, r.buf); err != nil {
		return cut("내용이 모자랍니다")
	}
	if e.kind == evFormat { // 이 조각의 나머지를 읽는 법이 여기에 적혀 있다. 합계의 종류는 언제나 끝의 다섯 바이트 가운데 첫째다
		if left < 57+1+5 || left > head {
			return cut("첫 사건이 이상합니다")
		}
		r.sum = r.buf[left-5] == 1
	}
	if r.sum {
		c := crc32.NewIEEE()
		if e.kind == evFormat { // 쓰고 있다는 표시는 닫을 때 지워진다. 합계는 표시가 없을 때의 것이다
			h[17] &^= 1
		}
		c.Write(h[:])
		body := left - 4
		if body < 0 {
			return cut("합계가 없습니다")
		}
		c.Write(r.buf[:min(keep, body)])
		var want [4]byte
		if left <= head {
			copy(want[:], r.buf[body:])
		} else {
			got := copy(want[:], r.buf[min(keep, body):]) // 합계가 앞부분에 걸쳐 있을 수 있다
			if _, err := io.CopyN(c, r.b, max(0, body-keep)); err != nil {
				return cut("내용이 모자랍니다")
			}
			if _, err := io.ReadFull(r.b, want[got:]); err != nil {
				return cut("내용이 모자랍니다")
			}
		}
		if binary.LittleEndian.Uint32(want[:]) != c.Sum32() {
			return cut("합계가 맞지 않습니다")
		}
		r.buf = r.buf[:min(keep, body)]
	} else if _, err := io.CopyN(io.Discard, r.b, left-keep); err != nil {
		return cut("내용이 모자랍니다")
	}
	e.body = r.buf
	r.off = e.to
	return e, nil
}

// query 는 글로 적힌 사건의 앞부분이다.
func query(b []byte) string {
	if len(b) < 13 {
		return ""
	}
	skip := 13 + int(binary.LittleEndian.Uint16(b[11:])) + int(b[8]) + 1
	if skip > len(b) {
		return ""
	}
	return string(b[skip:])
}

var (
	note   = regexp.MustCompile(`(?s)^(?:\s+|/\*.*?\*/|--[ \t][^\n]*\n|#[^\n]*\n|\()+`)
	change = regexp.MustCompile(`(?i)^(insert|update|delete|replace|load|with|call|do|values)\b`)
)

func verb(q string) string { return strings.ToUpper(note.ReplaceAllString(q, "")) }

// stamp 는 MySQL 8의 작업 머리에 적힌 끝난 시각(100만분의 1초)이다. 없으면 0이다.
func stamp(b []byte) int64 {
	if len(b) < 42+7 {
		return 0
	}
	v := uint64(0)
	for i := 6; i >= 0; i-- {
		v = v<<8 | uint64(b[42+i])
	}
	if v &^= 1 << 55; v > math.MaxInt64/2 {
		return 0
	}
	return int64(v)
}

// Scan 은 from부터 to까지 끝난 작업을 차례로 준다. to의 File이 비었으면 있는 데까지다.
// 가운데의 조각이 없거나 끊겼으면 오류다. 마지막 조각의 끝이 덜 온 것은, to를 정하지 않았을 때만 거기서 그친다.
// fn이 거짓을 돌려주면 그 자리에서 그친다.
func Scan(dir string, from, to Pos, fn func(Tx) bool) error {
	open_ := to.File == ""
	if open_ {
		l, err := Files(dir)
		if err != nil {
			return err
		}
		if len(l) == 0 {
			return ErrGap
		}
		to = Pos{l[len(l)-1], 1<<40 - 1}
	}
	if to.Num() < from.Num() {
		return fmt.Errorf("%w: 끝이 처음보다 앞입니다", ErrGap)
	}
	files, err := Whole(dir, from.File, to.File)
	if err != nil {
		return err
	}
	for i, f := range files {
		last := i == len(files)-1
		start, end := int64(4), int64(1<<40-1)
		if i == 0 {
			start = max(4, from.Off)
		}
		if last {
			end = to.Off
		}
		more, err := scan(filepath.Join(dir, f), f, start, end, last && !open_, last, fn)
		if errors.Is(err, ErrCut) && open_ && last {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%s: %w", f, err)
		}
		if !more {
			return nil
		}
	}
	return nil
}

// scan 은 조각 하나다. 마지막 조각이 아니면 끝이 잘 맺혀 있어야 한다: 다음 조각을 가리키거나(Rotate), 서버가 꺼졌거나(Stop), 갑자기 꺼졌으면 작업의 경계에서 끝난다.
func scan(path, file string, start, end int64, exact, last bool, fn func(Tx) bool) (more bool, err error) {
	r, err := open(path)
	if err != nil {
		return false, err
	}
	defer r.f.Close()
	if start > r.off {
		// 자리까지도 사건마다 읽는다. 사건의 경계가 아니면 거기서 드러난다
		for r.off < start {
			if _, err := r.next(); err != nil {
				return false, cutEOF(err, r.off)
			}
		}
		if r.off != start {
			return false, fmt.Errorf("%w: %d은(는) 사건의 경계가 아닙니다", ErrCut, start)
		}
	}
	var t *Tx
	alone, begun, done := false, false, false // alone: 머리에 혼자라고 적혀 있다(MariaDB). begun: BEGIN으로 열렸다(MySQL)
	for r.off < end {
		e, err := r.next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return false, err
		}
		switch e.kind {
		case evGtid, evAnonymous, evGtidTagged, evMariaGtid:
			if t != nil {
				return false, fmt.Errorf("%w: %d의 작업이 끝나지 않았습니다", ErrCut, t.From.Off)
			}
			t, alone, begun = &Tx{From: Pos{file, e.from}, At: time.Unix(int64(e.at), 0).UTC(), Coarse: true}, false, e.kind == evMariaGtid
			if e.kind == evMariaGtid {
				alone = len(e.body) > 12 && e.body[12]&1 != 0
			} else if us := stamp(e.body); us > 0 && e.kind != evGtidTagged {
				t.At, t.Coarse = time.UnixMicro(us).UTC(), false
			}
		case evXid, evXAPrepare, evPayload:
			done = true
		case evMariaQueryZ:
			done = alone
		case evQuery:
			q := verb(query(e.body))
			switch {
			case q == "BEGIN" || strings.HasPrefix(q, "XA START") || strings.HasSuffix(q, "START TRANSACTION"): // 끝의 것은 CREATE TABLE ... SELECT
				begun = true
			case q == "COMMIT" || q == "ROLLBACK":
				done = true
			default:
				if t != nil && change.MatchString(q) {
					t.Changes = true
				}
				done = alone || !begun // 구조 바꾸기는 혼자서 작업 하나다
			}
		}
		if done && t != nil {
			t.To = Pos{file, e.to}
			if !fn(*t) {
				return false, nil
			}
			t = nil
		}
		done = false
	}
	if exact && r.off != end {
		return false, fmt.Errorf("%w: %d까지 있어야 하는데 %d에서 끝납니다", ErrCut, end, r.off)
	}
	if t != nil && !last {
		return false, fmt.Errorf("%w: %d의 작업이 끝나지 않았습니다", ErrCut, t.From.Off)
	}
	if t != nil && exact {
		return false, fmt.Errorf("%w: 작업의 가운데에서 끝납니다", ErrCut)
	}
	return true, nil
}

func cutEOF(err error, off int64) error {
	if err == io.EOF {
		return fmt.Errorf("%w: %d에서 끝납니다", ErrCut, off)
	}
	return err
}
