//go:build linux

package s3_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/s3"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/s3/s3test"
)

var ctx = context.Background()

func client(s *s3test.Server, k s3test.Key, prefix string) *s3.Client {
	return s3.New(s.Repo(prefix), k.Secrets(""))
}

func TestPutNeverOverwrites(t *testing.T) {
	s := s3test.New(t, 30, "노아/r/")
	up, rd, lk := client(s, s.Up, "노아/r/"), client(s, s.Read, "노아/r/"), client(s, s.Lock, "노아/r/")
	if err := up.Put(ctx, "p 한글+1", strings.NewReader("처음")); err != nil {
		t.Fatal(err)
	}
	if err := up.Put(ctx, "p 한글+1", strings.NewReader("나중")); !errors.Is(err, s3.ErrExists) {
		t.Fatalf("덮었다: %v", err)
	}
	if b, err := rd.Get(ctx, "p 한글+1", "", 100); err != nil || string(b) != "처음" {
		t.Fatalf("%s %v", b, err)
	}
	if err := rd.Put(ctx, "x", strings.NewReader("x")); !errors.Is(err, s3.ErrDenied) {
		t.Fatalf("읽기 열쇠로 올렸다: %v", err)
	}
	bad := s3test.Key{Access: s.Up.Access, Secret: "틀린열쇠"}
	if err := client(s, bad, "노아/r/").Put(ctx, "y", strings.NewReader("y")); !errors.Is(err, s3.ErrKey) {
		t.Fatalf("열쇠가 틀린 것을 모른다: %v", err)
	}
	b, err := rd.Bucket(ctx)
	if err != nil || !b.Lock || !b.Versioning || b.Mode != "COMPLIANCE" || b.Days != 30 {
		t.Fatalf("%+v %v", b, err)
	}
	var v s3.Object
	if err := rd.Versions(ctx, "", func(o s3.Object) error { v = o; return nil }); err != nil || v.Version == "" {
		t.Fatalf("%+v %v", v, err)
	}
	l, err := lk.Lock(ctx, v.Name, v.Version)
	if err != nil || l.Mode != "COMPLIANCE" || time.Until(l.Until) < 29*24*time.Hour {
		t.Fatalf("%+v %v", l, err)
	}
	if err := lk.Extend(ctx, v.Name, v.Version, time.Now().AddDate(0, 0, 40)); err != nil {
		t.Fatal(err)
	}
	err = lk.Extend(ctx, v.Name, v.Version, time.Now().AddDate(0, 0, 5))
	t.Logf("줄이기: %v", err)
	if err == nil {
		t.Fatal("잠금을 줄였다")
	}
	for name, k := range map[string]s3test.Key{"올리는": s.Up, "읽기": s.Read, "잠금": s.Lock, "정리": s.Clean, "관리자": s.Root} {
		code, body := s.Raw(k, "DELETE", "/"+s.Bucket+"/%EB%85%B8%EC%95%84/r/p%20%ED%95%9C%EA%B8%80%2B1", "versionId="+v.Version, nil, "")
		t.Logf("%s 열쇠로 지우기: %d %s", name, code, body)
		if code/100 == 2 {
			t.Errorf("%s 열쇠로 잠긴 것을 지웠다", name)
		}
	}
	s2 := client(s, s.Up, "노아/r/")
	s2.Repo.Endpoint = "127.0.0.1:1"
	if err := s2.Put(ctx, "z", strings.NewReader("z")); err == nil || errors.Is(err, s3.ErrDenied) || errors.Is(err, s3.ErrLocked) {
		t.Fatalf("끊긴 것을 거절로 셌다: %v", err)
	}
}

func keys(s *s3test.Server, clean bool) s3.Keys {
	k := s3.Keys{Up: s.Up.Secrets(""), Read: s.Read.Secrets(""), Lock: s.Lock.Secrets("")}
	if clean {
		k.Clean = s.Clean.Secrets("")
	}
	return k
}

func TestFit(t *testing.T) {
	s := s3test.New(t, 30, "노아/r/")
	r := s.Repo("노아/r/")
	see := func(name, want string, k s3.Keys, r2 *s3test.Server) {
		t.Helper()
		repo := r
		if r2 != nil {
			repo = r2.Repo("노아/r/")
		}
		v, err := s3.Check(ctx, repo, k)
		if err != nil {
			t.Fatalf("%s: %v %+v", name, err, v)
		}
		if v.Lock != want {
			t.Errorf("%s: %s, 원하는 것 %s", name, v.Lock, want)
		}
		for _, l := range v.Fit {
			t.Logf("%s: %-7s %s (%s)", name, l.Result, l.Name, l.Note)
			if l.Result == "bad" && want == "direct" {
				t.Errorf("%s: %+v", name, l)
			}
		}
	}
	see("정리 열쇠까지", "direct", keys(s, true), nil)
	see("정리 열쇠 없이", "indirect", keys(s, false), nil)
	// 지울 권한이 없는 열쇠를 정리 열쇠라고 주면, 거절돼도 잠금을 확인한 것이 아니다
	fake := keys(s, false)
	fake.Clean = s.Up.Secrets("")
	see("권한 없는 정리 열쇠", "indirect", fake, nil)
	open := s3test.New(t, 0, "노아/r/")
	see("잠그지 않은 통", "none", keys(open, true), open)
	wrong := keys(s, false)
	wrong.Up = s3test.Key{Access: s.Up.Access, Secret: "틀림"}.Secrets("")
	if _, err := s3.Check(ctx, r, wrong); !errors.Is(err, s3.ErrKey) {
		t.Errorf("틀린 열쇠: %v", err)
	}
}

func TestLockKeeper(t *testing.T) {
	s := s3test.New(t, 30, "노아/r/")
	r := s.Repo("노아/r/")
	up := client(s, s.Up, "노아/r/")
	for _, n := range []string{"p1", "p2", "x1", "kopia.repository"} {
		if err := up.Put(ctx, n, strings.NewReader(n)); err != nil {
			t.Fatal(err)
		}
	}
	keep := func(days int) (floor int, v any, h, sec int) {
		t.Helper()
		now := time.Now().AddDate(0, 0, days) // 시계를 돌려 며칠 뒤를 흉내 낸다. 저장소의 시계는 그대로다
		c, err := s3.Keep(ctx, r, s.Read.Secrets(""), s.Lock.Secrets(""), 30, 20, now, nil, nil)
		if err != nil || !c.OK || c.Objects != 4 {
			t.Fatalf("%d일 뒤: %v %+v", days, err, c)
		}
		return int(c.Floor.Sub(now).Hours()/24 + 0.5), c, c.Hidden, c.Second
	}
	if f, c, h, n := keep(0); f != 30 || h != 0 || n != 0 {
		t.Fatalf("%d %+v", f, c)
	}
	if f, c, _, _ := keep(9); f != 21 {
		t.Fatalf("아직 늘릴 때가 아니다: %d %+v", f, c)
	}
	if f, c, _, _ := keep(11); f != 30 {
		t.Fatalf("늘려야 한다: %d %+v", f, c)
	}
	// 올리는 열쇠를 훔쳐 덮고, 정리 열쇠를 훔쳐 숨긴다
	path := "/" + s.Bucket + "/%EB%85%B8%EC%95%84/r/"
	s.Raw(s.Up, "PUT", path+"p1", "", nil, "쓰레기")
	if code, b := s.Raw(s.Clean, "DELETE", path+"p2", "", nil, ""); code/100 != 2 {
		t.Fatalf("%d %s", code, b)
	}
	f, c, h, n := keep(25)
	if f != 30 || h != 1 || n != 1 {
		t.Fatalf("숨긴 것과 덮은 것을 모른다: %d %+v", f, c)
	}
	var first s3.Object
	if err := client(s, s.Read, "노아/r/").Versions(ctx, "p1", func(o s3.Object) error { first = o; return nil }); err != nil {
		t.Fatal(err)
	}
	b, err := client(s, s.Read, "노아/r/").Get(ctx, "p1", first.Version, 100)
	l, err2 := client(s, s.Lock, "노아/r/").Lock(ctx, "p1", first.Version)
	if err != nil || err2 != nil || string(b) != "p1" || time.Until(l.Until) < 50*24*time.Hour {
		t.Fatalf("처음 판을 지키지 않았다: %q %v %+v %v", b, err, l, err2)
	}
}

// "shop"의 열쇠로 옆 대상인 "shop2"의 자리가 열리면 안 된다.
func TestPolicyStopsAtThePlace(t *testing.T) {
	for _, r := range s3.Roles {
		p := s3.UserPolicy(r, "b", "noah/shop/")
		for _, bad := range []string{`/noah/shop*"`, `/noah/shop-*"`, `/noah/*"`} {
			if strings.Contains(p, bad) {
				t.Errorf("%s 열쇠의 자리가 너무 넓다: %s", r, p)
			}
		}
		for _, w := range []string{"shop/*", "shop-check/*", "shop-head/*", "shop-done/*"} {
			if !strings.Contains(p, "arn:aws:s3:::b/noah/"+w+`"`) {
				t.Errorf("%s 열쇠에 %s가 없다", r, w)
			}
		}
	}
}
