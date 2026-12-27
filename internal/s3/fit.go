package s3

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
)

// Keys 는 열쇠들이다. Clean은 있으면 더 확실하게 보고, 쓰고 나면 버린다. 어디에도 적지 않는다.
type Keys struct{ Up, Read, Lock, Clean engine.Secrets }

// Check 는 저장소가 말한 대로 하는지 실제로 해 본다(DESIGN 7.5). 1KB도 안 되는 시험 파일 몇 개가 잠금이 끝날 때까지 남는다.
//
// 지우기가 거절됐다고 모두 잠금은 아니다. 권한이 없어서, 열쇠가 틀려서, 끊겨서 거절된 것은 세지 않는다.
// 정리 열쇠가 있으면 같은 열쇠로 "잠금이 끝난 파일"과 "잠긴 파일"을 지워 본다. 앞의 것만 지워져야 "직접 확인"이다.
func Check(ctx context.Context, r engine.Repo, k Keys) (v core.CheckValue, err error) {
	id := core.NewID("c") + "/"
	at := func(s engine.Secrets) *Client {
		q := r
		q.Prefix = Beside(r.Prefix, "check")
		return New(q, s)
	}
	up, rd, lk := at(k.Up), at(k.Read), at(k.Lock)
	defer up.Close()
	defer rd.Close()
	defer lk.Close()
	add := func(name string, ok bool, note string) {
		l := core.FitLine{Name: name, Result: "ok", Note: note}
		if !ok {
			l.Result = "bad"
		}
		v.Fit = append(v.Fit, l)
	}
	unsure := func(name, note string) {
		v.Fit = append(v.Fit, core.FitLine{Name: name, Result: "unknown", Note: note})
	}
	v.Lock = "unknown"

	// 1. 올리고 읽는다. 여기서 안 되면 더 볼 것이 없다
	first := "noah " + id
	if err = up.Put(ctx, id+"a", strings.NewReader(first)); err != nil {
		return
	}
	b, err := rd.Get(ctx, id+"a", "", 1<<10)
	if err != nil {
		return
	}
	add("올리고 읽기", string(b) == first, "")
	if v.SkewSec = int64(up.Skew().Seconds()); abs(v.SkewSec) > 300 {
		add("시계", false, fmt.Sprintf("저장소와 %d초 다릅니다", v.SkewSec))
	} else {
		add("시계", true, "")
	}

	// 2. 덮지 않기
	switch e := up.Put(ctx, id+"a", strings.NewReader("덮음 "+id)); {
	case errors.Is(e, ErrExists):
		add("없을 때만 올리기", true, "")
	case e == nil:
		add("없을 때만 올리기", false, "저장소가 덮어쓰기를 막아 주지 않습니다. 노아가 목록을 먼저 보고 피합니다")
	default:
		return v, e
	}

	// 3. 통의 설정
	g, err := rd.Bucket(ctx)
	if err != nil {
		return
	}
	add("지난 판을 남기기", g.Versioning, "")
	v.Days = g.Days
	lockOK := g.Lock && g.Mode == "COMPLIANCE" && g.Days > 0
	switch {
	case !g.Lock:
		add("잠금", false, "잠금이 꺼져 있습니다")
	case g.Mode == "GOVERNANCE":
		add("잠금", false, "관리자가 풀 수 있는 방식(거버넌스)입니다. 규정 준수(COMPLIANCE)로 바꾸세요")
	case !lockOK:
		add("잠금", false, "저절로 붙는 잠금 기간이 없습니다. 올린 것이 잠기지 않습니다")
	case g.Days < core.LockAtLeast:
		add("잠금", false, fmt.Sprintf("저절로 붙는 잠금이 %d일뿐입니다. 30일로 바꾸세요", g.Days))
	default:
		add("잠금", true, fmt.Sprintf("규정 준수, %d일", g.Days))
	}
	if !g.Versioning || !g.Lock {
		v.Lock = "none"
		return v, nil
	}

	at0 := up.Skew() // 잠금은 저장소의 시계로 돈다. 이 컴퓨터의 시계로 견주지 않는다
	store := func() time.Time { return time.Now().Add(at0) }

	// 4. 올린 것에 잠금이 정말 붙었나
	ver := ""
	if err = rd.Versions(ctx, id+"a", func(o Object) error { ver = o.Version; return nil }); err != nil {
		return
	}
	l, err := lk.Lock(ctx, id+"a", ver)
	if err != nil {
		return
	}
	held := l.Mode == "COMPLIANCE" && l.Until.After(store().Add(time.Duration(g.Days)*24*time.Hour-time.Hour)) && lockOK
	add("올린 것에 잠금이 붙기", held, core.Stamp(l.Until)+"까지")
	v.Until = l.Until
	if !held {
		v.Lock = "none"
		return v, nil
	}
	v.Lock = "indirect"

	// 5. 덮어도 처음 판이 남나. 올리는 열쇠를 훔친 사람이 할 수 있는 일이다
	if _, err = up.put(ctx, id+"a", strings.NewReader("덮음 "+id), map[string]string{}); err != nil {
		return
	}
	b, err = rd.Get(ctx, id+"a", ver, 1<<10)
	add("덮어써도 지난 판을 읽기", err == nil && string(b) == first, "")
	if err != nil {
		return
	}

	// 6. 매일 쓰는 열쇠로는 지울 수도, 잠금을 줄일 수도 없어야 한다. 이것은 열쇠의 권한이 맞다는 뜻이지 잠겼다는 증거가 아니다
	for _, x := range []struct {
		name string
		c    *Client
	}{{"올리는 열쇠", up}, {"읽기 열쇠", rd}, {"잠금 지기 열쇠", lk}} {
		switch e := x.c.Delete(ctx, id+"a", ver); {
		case errors.Is(e, ErrDenied):
			add(x.name+"로 지울 수 없음", true, "")
		case errors.Is(e, ErrLocked):
			add(x.name+"로 지울 수 없음", false, "잠겨 있어 거절됐을 뿐 지울 권한이 있습니다. 권한을 빼세요")
		case e == nil:
			add(x.name+"로 지울 수 없음", false, "잠긴 파일이 지워졌습니다")
			v.Lock = "none"
			return v, nil
		default:
			unsure(x.name+"로 지울 수 없음", "확인하지 못함")
		}
	}
	// 읽기 열쇠는 종이에 적힌다. 읽는 것 말고 할 수 있는 일이 있으면 안 된다. 숨기기(판을 적지 않은 지우기)도 매일 쓰는 열쇠로는 안 돼야 한다
	for _, x := range []struct {
		name string
		do   func() error
	}{
		{"읽기 열쇠로 올릴 수 없음", func() error { return rd.Put(ctx, id+"c", strings.NewReader("noah")) }},
		{"잠금 지기 열쇠로 올릴 수 없음", func() error { return lk.Put(ctx, id+"d", strings.NewReader("noah")) }},
		{"올리는 열쇠로 숨길 수 없음", func() error { return up.Delete(ctx, id+"a", "") }},
		{"읽기 열쇠로 숨길 수 없음", func() error { return rd.Delete(ctx, id+"a", "") }},
		{"잠금 지기 열쇠로 숨길 수 없음", func() error { return lk.Delete(ctx, id+"a", "") }},
	} {
		switch e := x.do(); {
		case errors.Is(e, ErrDenied):
			add(x.name, true, "")
		case e == nil:
			add(x.name, false, "됐습니다. 이 열쇠의 권한을 줄이세요")
		default:
			unsure(x.name, "확인하지 못함")
		}
	}
	switch e := lk.Extend(ctx, id+"a", ver, store().Add(24*time.Hour)); {
	case e == nil:
		add("잠금 줄이기가 거절됨", false, "잠금이 줄었습니다")
		v.Lock = "none"
		return v, nil
	case errors.Is(e, ErrLocked):
		add("잠금 줄이기가 거절됨", true, "")
	default:
		unsure("잠금 줄이기가 거절됨", "거절됐지만 잠금 때문인지 알 수 없습니다")
	}
	switch e := lk.Extend(ctx, id+"a", ver, l.Until.Add(24*time.Hour)); {
	case e == nil:
		add("잠금 늘리기", true, "")
	default:
		add("잠금 늘리기", false, e.Error())
	}

	// 7. 남의 자리에 쓸 수 없어야 한다
	o := r
	o.Prefix = "noah-other-" + id
	other := New(o, k.Up)
	defer other.Close()
	switch e := other.Put(ctx, "a", strings.NewReader("noah")); {
	case errors.Is(e, ErrDenied):
		add("다른 자리에 쓸 수 없음", true, "")
	case e == nil:
		add("다른 자리에 쓸 수 없음", false, "올리는 열쇠로 통 안의 다른 자리에도 쓸 수 있습니다")
	default:
		unsure("다른 자리에 쓸 수 없음", "확인하지 못함")
	}

	// 8. 지울 수 있는 열쇠로도 못 지우나
	if k.Clean.SecretKey.Empty() {
		unsure("지울 수 있는 열쇠로도 못 지움", "정리 열쇠나 관리자 열쇠로는 확인하지 않음")
		return v, nil
	}
	cl := at(k.Clean)
	defer cl.Close()
	short := 3 * time.Second
	sver, e := cl.put(ctx, id+"b", strings.NewReader("noah 곧 풀림"), map[string]string{"x-amz-object-lock-mode": "COMPLIANCE", "x-amz-object-lock-retain-until-date": store().Add(short).UTC().Format("2006-01-02T15:04:05Z")})
	if e != nil || sver == "" {
		unsure("지울 수 있는 열쇠로도 못 지움", "견줄 파일을 만들지 못했습니다")
		return v, nil
	}
	free := false
	for end := time.Now().Add(20 * time.Second); !free && time.Now().Before(end); {
		select {
		case <-time.After(short / 2):
		case <-ctx.Done():
			return v, ctx.Err()
		}
		free = cl.Delete(ctx, id+"b", sver) == nil
	}
	e = cl.Delete(ctx, id+"a", ver)
	switch {
	case e == nil:
		add("지울 수 있는 열쇠로도 못 지움", false, "잠긴 파일이 지워졌습니다")
		v.Lock = "none"
		return v, nil
	case !free:
		unsure("지울 수 있는 열쇠로도 못 지움", "이 열쇠는 잠금이 끝난 파일도 지우지 못합니다. 거절된 것이 잠금 때문인지 알 수 없습니다")
		return v, nil
	case !errors.Is(e, ErrLocked) && !errors.Is(e, ErrDenied):
		unsure("지울 수 있는 열쇠로도 못 지움", "확인하지 못함")
		return v, nil
	}
	// 판을 적지 않은 지우기는 성공이라고 답하면서 숨김 표시만 남긴다. 처음 판이 그대로 읽히는지까지 본다
	e = cl.Delete(ctx, id+"a", "")
	b, err = rd.Get(ctx, id+"a", ver, 1<<10)
	if err != nil || string(b) != first {
		add("지울 수 있는 열쇠로도 못 지움", false, "숨긴 뒤에 처음 판을 읽지 못했습니다")
		v.Lock = "none"
		return v, nil
	}
	note := "잠금이 끝난 파일은 지워지고 잠긴 파일은 거절됨"
	if e == nil {
		note += ". 숨겨도 처음 판이 읽힘"
	}
	add("지울 수 있는 열쇠로도 못 지움", true, note)
	v.Lock = "direct"
	return v, nil
}

func abs(n int64) int64 { return max(n, -n) }
