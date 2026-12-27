package mysrc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/mylog"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/proc"
)

var seenLock sync.Mutex // 적는 일과 줄이는 일이 겹치면 줄이 빠진다. 빠진 줄은 끝난 때를 틀리게 한다

const glance = 500 * time.Millisecond

// Watch 는 서버가 언제 어디까지 끝나 있었는지 적는다. MariaDB의 기록에는 작업이 끝난 때가 없다(mylog.SeenName).
// 못 적었으면 다음에 적을 때 그만큼 넓게 적는다. 틀리게 적지 않는다.
func (s Source) Watch(ctx context.Context, dir string) {
	if s.Kind != "mariadb" {
		return
	}
	var at uint64
	var still time.Time // 서버가 그 자리에 있던 것을 마지막으로 본 때
	seenLock.Lock()
	if l, err := mylog.ReadSeen(dir); err == nil && len(l) > 0 {
		at, still = l[len(l)-1].At.Num(), l[len(l)-1].Hi
	}
	seenLock.Unlock()
	for ctx.Err() == nil {
		c, err := s.dial(ctx)
		for err == nil {
			var p mylog.Pos
			var before, after time.Time // 자리를 묻는 말은 끝내는 중인 작업을 기다릴 수 있다. 앞의 시각으로 "벌써 끝나 있었다"고 적으면 거짓이 된다
			if p, before, err = now(ctx, c); err != nil {
				break
			}
			if after, err = clock(ctx, c); err != nil {
				break
			}
			if _, e := os.Lstat(filepath.Join(dir, mylog.SeenName)); e != nil || p.Num() < at { // 받을 자리가 새로 만들어졌거나, 서버가 기록을 새로 시작했다. 앞서 본 것과 이어지지 않는다
				at, still = 0, time.Time{}
			}
			switch {
			case p.Num() == at:
				still = before
			case note(dir, mylog.Sight{Lo: still, Hi: after, At: p}) == nil:
				at, still = p.Num(), before
			}
			select {
			case <-ctx.Done():
				c.Close()
				return
			case <-time.After(glance):
			}
		}
		if c != nil {
			c.Close()
		}
		select {
		case <-ctx.Done():
		case <-time.After(glance):
		}
	}
}

// noteEnd 는 담는 순간의 자리를 적는다. 없으면 마지막으로 본 뒤 담을 때까지(길면 0.5초) 끝난 작업이 언제 끝났는지 몰라, 방금까지로 되돌리는 것이 늘 "모름"이 된다.
func noteEnd(dir string, p mylog.Pos, by time.Time) error {
	seenLock.Lock()
	defer seenLock.Unlock()
	l, err := mylog.ReadSeen(dir)
	if err != nil {
		return err
	}
	s := mylog.Sight{Hi: by, At: p}
	if len(l) > 0 {
		z := l[len(l)-1]
		if z.At.Num() >= p.Num() {
			return nil
		}
		s.Lo = z.Lo // z.Hi는 자리를 물은 뒤의 시각이라, 그때 벌써 더 가 있었을 수 있다. 더 앞의 것을 쓰면 넓을 뿐 틀리지 않는다
	}
	return write(dir, s)
}

func note(dir string, s mylog.Sight) error {
	seenLock.Lock()
	defer seenLock.Unlock()
	return write(dir, s)
}

func write(dir string, s mylog.Sight) error {
	f, err := os.OpenFile(filepath.Join(dir, mylog.SeenName), os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	line := s.String()
	if st, e := f.Stat(); e != nil {
		err = e
	} else if st.Size() > 0 { // 쓰다가 끊긴 줄에 이어 붙이지 않는다
		b := make([]byte, 1)
		if _, err = f.ReadAt(b, st.Size()-1); err == nil && b[0] != '\n' {
			line = "\n" + line
		}
	}
	if err == nil {
		_, err = f.WriteString(line)
	}
	return errors.Join(err, f.Close())
}

// keepSeen 은 쪽지를 into에 옮긴다. from보다 앞의 조각에 대한 줄은 뺀다.
func keepSeen(dir, into, from string) error {
	seenLock.Lock()
	defer seenLock.Unlock()
	l, err := mylog.ReadSeen(dir)
	if err != nil || l == nil {
		return err
	}
	var b bytes.Buffer
	for _, s := range l {
		if mylog.First(s.At.File) >= from {
			b.WriteString(s.String())
		}
	}
	tmp := filepath.Join(into, "."+mylog.SeenName)
	if err := os.WriteFile(tmp, b.Bytes(), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(into, mylog.SeenName))
}

var started = regexp.MustCompile(`(?m)^#\d{6}.*\bStart: binlog .*$`)

// same 은 서버의 그 조각이 우리가 가진 것과 같은 것인지다. 기록을 새로 시작하면(RESET) 이름과 크기가 같아도 다른 조각이다.
// 조각의 첫 사건에는 만든 때와 합계가 적혀 있다. 같은 도구로 양쪽을 풀어 견준다.
func (s Source) same(ctx context.Context, dir, file string) error {
	p, err := s.programs(ctx)
	if err != nil {
		return err
	}
	head := func(args ...string) (string, error) {
		r, err := proc.Run(ctx, proc.Cmd{Path: p.Binlog, Args: append([]string{"--no-defaults", "--start-position=4", "--stop-position=5"}, args...), Env: s.env(p.Binlog), Dir: dir})
		if err != nil {
			return "", err
		}
		l := started.FindString(string(r.Stdout))
		if r.Code != 0 || l == "" {
			return "", fmt.Errorf("%w: 변경 기록의 첫머리를 읽지 못했습니다\n%s", engine.ErrUnreachable, last(r.Stderr, 1000))
		}
		return l, nil
	}
	theirs, err := head(append(append([]string{"--read-from-remote-server"}, s.login()...), file)...)
	if err != nil {
		return err
	}
	ours, err := head(filepath.Join(dir, file))
	if err != nil {
		return err
	}
	if ours != theirs {
		return broken("서버의 %s은(는) 우리가 받아 둔 것과 다른 기록입니다. 서버가 기록을 새로 시작했습니다(RESET)", strconv.Quote(file))
	}
	return nil
}
