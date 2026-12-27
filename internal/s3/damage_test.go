//go:build linux

package s3_test

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/s3"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/s3/s3test"
)

// 열쇠를 훔친 사람이 여러 방법으로 건드려도, 멀쩡하던 마지막 때를 맞힌다.
func TestSeeEveryKindOfDamage(t *testing.T) {
	s := s3test.New(t, 30, "n/")
	r, up := s.Repo("n/"), client(s, s.Up, "n/")
	path := func(n string) string { return "/" + s.Bucket + "/n/" + url.PathEscape(n) }
	cover := func(n, what string) {
		t.Helper()
		if c, b := s.Raw(s.Up, "PUT", path(n), "", nil, what); c != 200 {
			t.Fatalf("%d %s", c, b)
		}
	}
	hide := func(n string) {
		t.Helper()
		if c, b := s.Raw(s.Clean, "DELETE", path(n), "", nil, ""); c/100 != 2 {
			t.Fatalf("%d %s", c, b)
		}
	}
	see := func() s3.Damage {
		t.Helper()
		d, err := s3.See(ctx, r, s.Read.Secrets(""))
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	for _, n := range []string{"p1", "p2", "p3", "x1", "kopia.repository"} {
		if err := up.Put(ctx, n, strings.NewReader(n)); err != nil {
			t.Fatal(err)
		}
	}
	pause := func() time.Time {
		time.Sleep(1100 * time.Millisecond)
		t0 := time.Now()
		time.Sleep(1100 * time.Millisecond)
		return t0
	}
	pause()
	cover("zzz", "1") // 우리 이름이 아닌 것은 아무리 덮어도 세지 않는다
	cover("zzz", "22")
	cover("p나쁜\x01이름", "1") // XML에 적을 수 없는 이름이 있어도 목록을 읽는다
	if d := see(); d.Any() {
		t.Fatalf("쓸모없는 이름을 셌다: %+v", d)
	}
	clean := pause()
	cover("p1", "쓰레기 하나")
	cover("p2", "쓰레기 하나")
	pause()
	cover("p1", "쓰레기 둘입니다") // 두 번 덮는다
	hide("p2")              // 덮고 나서 숨긴다
	d := see()
	if d.Hidden != 1 || d.Covered != 1 || len(d.Times) != 1 || !d.Before.Equal(d.Times[0]) {
		t.Fatalf("%+v", d)
	}
	if off := d.Before.Sub(clean); off < -2*time.Second || off > 2*time.Second {
		t.Errorf("처음 건드리기 전이 아니다: %s 차이", off)
	}
	v, err := s3.Keep(ctx, r, s.Read.Secrets(""), s.Lock.Secrets(""), 30, 20, time.Now(), nil, nil)
	if err != nil || v.Touched.IsZero() || v.Hidden != 1 || v.Second != 2 {
		t.Fatalf("%v %+v", err, v)
	}
	// 같은 조각을 또 덮으면 개수는 그대로지만 때가 바뀐다
	pause()
	cover("p1", "쓰레기 셋")
	w, err := s3.Keep(ctx, r, s.Read.Secrets(""), s.Lock.Secrets(""), 30, 20, time.Now(), nil, nil)
	if err != nil || w.Second != v.Second || !w.Touched.After(v.Touched) {
		t.Fatalf("또 덮은 것을 모른다: %v %+v %+v", err, v, w)
	}
	// 되돌려 놓으면 다친 것이 아니다
	cover("p1", "p1")
	cover("p2", "p2")
	if d := see(); d.Any() {
		t.Fatalf("되돌려 놓았는데: %+v", d)
	}
}

// 관리자가 풀 수 있는 잠금, 늘리지 못한 조각은 "됐다"가 아니다. 하나가 안 돼도 나머지는 늘린다.
func TestKeeperSaysWhatIsNotLocked(t *testing.T) {
	s := s3test.New(t, 0, "n/")
	r, up := s.Repo("n/"), client(s, s.Up, "n/")
	if err := up.Put(ctx, "p1", strings.NewReader("p1")); err != nil {
		t.Fatal(err)
	}
	v, err := s3.Keep(ctx, r, s.Read.Secrets(""), s.Lock.Secrets(""), 30, 20, time.Now(), nil, nil)
	if err == nil && (v.OK || v.Unlocked == 0) {
		t.Fatalf("잠그지 않은 통인데 됐다고 한다: %+v", v)
	}
	s = s3test.New(t, 5, "n/")
	c, err := s3.Check(ctx, s.Repo("n/"), keys(s, false))
	if err != nil || c.Days != 5 {
		t.Fatalf("%v %+v", err, c)
	}
	bad := false
	for _, l := range c.Fit {
		bad = bad || l.Name == "잠금" && l.Result == "bad"
	}
	if !bad {
		t.Errorf("저절로 붙는 잠금이 5일뿐인데 말하지 않는다: %+v", c.Fit)
	}
}
