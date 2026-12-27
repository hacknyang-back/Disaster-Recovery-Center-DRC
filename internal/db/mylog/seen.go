package mylog

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// SeenName 은 서버의 자리를 0.5초마다 물어 적어 둔 쪽지다. 변경 기록 옆에 함께 담는다.
//
// MariaDB의 변경 기록에는 작업이 시작한 때만 있고 끝난 때가 없다. 3시 정각에 시작해 3시 6분에 끝난 DELETE가 3시의 것으로 적힌다.
// 기록만 보고 "3시 3분"에 멈추면, 그때는 아직 남아 있던 줄이 모두 지워진 모습이 나온다. 그래서 언제 어디까지 끝나 있었는지를 따로 적는다.
const SeenName = "noah.seen"

// Sight 는 Lo에는 앞의 자리에 있던 서버가 Hi에는 At까지 와 있었다는 것이다. Lo가 없으면 그 앞을 보고 있지 않았다.
type Sight struct {
	Lo, Hi time.Time
	At     Pos
}

type Seen []Sight

func (s Sight) String() string {
	lo := int64(0)
	if !s.Lo.IsZero() {
		lo = s.Lo.UnixMilli()
	}
	return fmt.Sprintf("%d %d %s\n", lo, s.Hi.UnixMilli(), s.At)
}

// ReadSeen 은 쪽지를 읽는다. 없으면 빈 것이다. 끝이 덜 적힌 줄처럼 읽지 못하는 줄은 못 본 것으로 친다.
func ReadSeen(dir string) (out Seen, err error) {
	f, err := os.Open(filepath.Join(dir, SeenName))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r := bufio.NewReader(f)
	for end := false; !end; {
		line, err := r.ReadString('\n')
		if end = err == io.EOF; err != nil && !end {
			return nil, err
		}
		w := strings.SplitN(strings.TrimSuffix(line, "\n"), " ", 3)
		if len(w) != 3 {
			continue
		}
		lo, e1 := strconv.ParseInt(w[0], 10, 64)
		hi, e2 := strconv.ParseInt(w[1], 10, 64)
		p, e3 := ParsePos(w[2])
		if errors.Join(e1, e2, e3) != nil || hi <= 0 || len(out) > 0 && p.Num() <= out[len(out)-1].At.Num() {
			continue
		}
		s := Sight{Hi: time.UnixMilli(hi), At: p}
		if lo > 0 {
			s.Lo = time.UnixMilli(lo)
		}
		out = append(out, s)
	}
	return out, nil
}

// Fit 은 작업 하나가 그 시각까지 끝난 것인지다.
type Fit int

const (
	Out    Fit = iota // 그 시각 뒤에 끝났다
	In                // 그 시각까지 끝났다
	Near              // 그 시각의 앞뒤 1초 안에 끝났다. 넣되, 순서 때문에 빠져도 어긋난 것은 아니다
	Unsure            // 그 시각 앞에 시작했지만 언제 끝났는지 모른다
	Mixed             // 그 시각까지 끝난 것을 봤는데, 시작은 그 뒤라고 적혀 있다
)

// slack 은 서버가 시각을 초까지만 적는 데서 오는 어긋남이다. 사람에게도 앞뒤 1초라고 말한다.
const slack = time.Second

func (s Seen) Fit(t Tx, at time.Time) Fit {
	if !t.Coarse {
		if t.At.After(at) {
			return Out
		}
		return In
	}
	at = at.Truncate(time.Second) // 시작한 때가 초까지만 적힌다. 부탁한 시각도 초의 처음으로 맞춘다
	var lo, hi time.Time
	if i := sort.Search(len(s), func(i int) bool { return s[i].At.Num() >= t.To.Num() }); i < len(s) {
		lo, hi = s[i].Lo, s[i].Hi
	}
	if t.At.Add(time.Second).After(at) { // 그 초나 그 뒤에 시작했다
		if t.At.After(at) && !hi.IsZero() && !hi.After(at) { // 같은 초 안이면 초까지만 적힌 탓이다. 뒤섞인 것이 아니다
			return Mixed
		}
		return Out
	}
	switch {
	case !lo.IsZero() && !lo.Before(at):
		return Out
	case !hi.IsZero() && !hi.After(at):
		return In
	case !hi.IsZero() && !hi.After(at.Add(slack)):
		return Near
	}
	return Unsure
}
