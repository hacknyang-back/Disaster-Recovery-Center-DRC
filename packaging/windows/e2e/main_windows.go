// e2e 는 설치부터 되살리기까지를 사람이 하는 순서로 한다. 사용자를 만들고, 서비스를 설치하고, 가상 디스크를 붙였다 뗀다.
// 그래서 GitHub의 일회용 Windows가 아니면 아무것도 하지 않는다.
//
//	e2e here -setup noah-setup-….exe -out 폴더      설치하고, 백업하고, 깨 보고, 지우고, 다시 설치한다
//	e2e elsewhere -zip noah-….zip -from 폴더        다른 PC: 사본과 종이만 가지고 연다
package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	win "golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/app"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform/windows"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/packaging/windows/answer"
)

var good, bad []string

func check(ok bool, what string, more ...any) bool {
	if ok {
		good = append(good, what)
		fmt.Println("  맞음 ", what)
	} else {
		bad = append(bad, what)
		fmt.Println("  틀림 ", what, fmt.Sprint(more...))
	}
	return ok
}

// need 는 이것이 안 되면 다음을 볼 수 없을 때 쓴다.
func need(err error, more ...any) {
	if err != nil {
		panic(fmt.Sprint(err, " ", fmt.Sprint(more...)))
	}
}

// refused 는 노아가 듣고 나서 거절한 것이다. 노아가 꺼져 있거나 주소가 틀려서 안 된 것은 거절이 아니다.
func refused(err error) bool {
	return err != nil && (strings.HasPrefix(err.Error(), "400 ") || strings.HasPrefix(err.Error(), "401 ") || strings.HasPrefix(err.Error(), "403 "))
}

func part(what string, f func()) {
	fmt.Println("■", what)
	t := time.Now()
	defer func() {
		if r := recover(); r != nil {
			check(false, what+": 끝까지 가지 못함", fmt.Sprintf("%.1500v", r))
		}
		fmt.Printf("  %.1f초\n", time.Since(t).Seconds())
	}()
	f()
}

func run(name string, args ...string) (string, error) {
	b, err := exec.Command(name, args...).CombinedOutput()
	return string(b), err
}

func must(name string, args ...string) string {
	s, err := run(name, args...)
	need(err, name, args, s)
	return s
}

func diskpart(lines ...string) error {
	f := filepath.Join(os.TempDir(), "diskpart.txt")
	if err := os.WriteFile(f, []byte(strings.Join(lines, "\r\n")+"\r\n"), 0o600); err != nil {
		return err
	}
	s, err := run("diskpart", "/s", f)
	if err != nil {
		return fmt.Errorf("%w %s", err, s)
	}
	return nil
}

func vhd(letter string) string { return `C:\noah-disk\` + letter + ".vhdx" }

func newDisk(letter, format string, mb int) {
	need(os.MkdirAll(`C:\noah-disk`, 0o755))
	need(diskpart(fmt.Sprintf("create vdisk file=%s maximum=%d type=expandable", vhd(letter), mb), "select vdisk file="+vhd(letter), "attach vdisk", "create partition primary", "format fs="+format+" label=NOAH quick", "assign letter="+letter))
}

func pull(letter string) error { return diskpart("select vdisk file="+vhd(letter), "detach vdisk") }

func plug(letter string) {
	need(diskpart("select vdisk file="+vhd(letter), "attach vdisk"))
	for range 50 {
		if _, err := os.Stat(letter + `:\`); err == nil {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	need(diskpart("select vdisk file="+vhd(letter), "select partition 1", "assign letter="+letter))
}

func service() (st svc.Status) {
	m, err := mgr.Connect()
	need(err)
	defer m.Disconnect()
	s, err := m.OpenService("Noah")
	if err != nil {
		return svc.Status{State: 0}
	}
	defer s.Close()
	st, err = s.Query()
	need(err)
	return
}

func main() {
	if os.Getenv("GITHUB_ACTIONS") != "true" || os.Getenv("RUNNER_ENVIRONMENT") != "github-hosted" {
		fmt.Fprintln(os.Stderr, "이 시험은 사용자를 만들고 디스크를 붙입니다. GitHub의 일회용 Windows에서만 돕니다")
		os.Exit(2)
	}
	fl := flag.NewFlagSet("e2e", flag.ExitOnError)
	setup, zip := fl.String("setup", "", ""), fl.String("zip", "", "")
	previous := fl.String("previous", "", "")
	out, from := fl.String("out", "", ""), fl.String("from", "", "")
	_ = fl.Parse(os.Args[2:])
	switch os.Args[1] {
	case "here":
		here(*setup, *out, "")
	case "upgrade":
		if *previous == "" || *setup == "" || *previous == *setup {
			os.Exit(2)
		}
		here(*previous, *out, *setup)
	case "elsewhere":
		elsewhere(*zip, *from)
	default:
		os.Exit(2)
	}
	fmt.Printf("\n맞음 %d, 틀림 %d\n", len(good), len(bad))
	for _, b := range bad {
		fmt.Println("틀림:", b)
	}
	if f := os.Getenv("GITHUB_STEP_SUMMARY"); f != "" {
		s := fmt.Sprintf("## 끝까지 시험(%s): 맞음 %d, 틀림 %d\n", os.Args[1], len(good), len(bad))
		for _, b := range bad {
			s += "- 틀림: " + b + "\n"
		}
		for _, g := range good {
			s += "- 맞음: " + g + "\n"
		}
		_ = os.WriteFile(f, []byte(s), 0o600)
	}
	if len(bad) > 0 || len(good) == 0 {
		os.Exit(1)
	}
}

const (
	docs  = `C:\noah-people\사무실 문서`
	live  = `C:\noah-people\늘 바뀌는 것`
	taken = `C:\noah-people\꺼낸 것`
	prog  = `C:\Program Files\Noah`
)

func copies(s app.State, item string) (out []core.Run) {
	for _, r := range s.Runs {
		if r.Item == item && r.Snapshot != "" {
			out = append(out, r)
		}
	}
	return
}

func cell(s app.State, item, store string) core.Cell {
	for _, c := range s.Verdict.Cells {
		if c.Item == item && c.Store == store {
			return c
		}
	}
	return core.Cell{}
}

func here(setup, out, upgrade string) {
	need(os.MkdirAll(out, 0o755))
	me, other := newPerson("noah-owner"), newPerson("noah-other")
	key := answer.Make(99)
	need(key.Save(filepath.Join(out, "key.json")))
	part("자료를 정답지대로 넣기", func() {
		need(os.MkdirAll(`C:\noah-people`, 0o755))
		must("icacls", `C:\noah-people`, "/inheritance:r", "/grant", "*S-1-5-18:(OI)(CI)(F)", "/grant", "*S-1-5-32-544:(OI)(CI)(F)", "/grant", "*"+me.sid+":(OI)(CI)(F)")
		need(key.Plant(docs))
		need(os.MkdirAll(taken, 0o755))
		need(os.MkdirAll(live, 0o755))
		newDisk("U", "ntfs", 6000)
	})

	part("설치", func() {
		// 받는 도중에 깨진 설치 파일은 아무것도 하지 않아야 한다
		b, err := os.ReadFile(setup)
		need(err)
		b[len(b)-len(b)/4] ^= 1
		torn := filepath.Join(os.TempDir(), "torn.exe")
		need(os.WriteFile(torn, b, 0o755))
		s, err := run(torn, "--quiet", "--owner", me.sid)
		_, e2 := os.Stat(prog)
		check(err != nil && errors.Is(e2, fs.ErrNotExist) && service().State == 0, "비트 하나가 깨진 설치 파일은 설치하지 않는다", s, err)
		must(setup, "--quiet", "--owner", me.sid)
		check(service().State == svc.Running, "서비스가 돈다")
		need(me.enter(), "주인이 들어가기")
		check(me.state().Version != "", "주인이 화면에 들어간다")
	})

	if len(bad) > 0 {
		return // 설치가 안 됐으면 나머지는 볼 것이 없다
	}
	var item, liveItem, store, first string
	part("폴더와 외장 디스크만 고르면 백업된다", func() {
		h, err := answer.Lock(filepath.Join(docs, "장부", "열어 둔 장부.xlsx"))
		need(err)
		defer win.CloseHandle(h)
		need(me.do(func() error { return os.Mkdir(`U:\노아`, 0o755) })) // 사람은 탐색기에서 폴더를 먼저 만들기도 한다. 그러면 그 사람이 폴더의 주인이다
		j := me.job("/api/setup", map[string]string{"folder": docs, "store": `U:\노아`})
		r := as[core.Run](j.Result)
		first = r.Snapshot
		s := me.state()
		item, store = s.Target.Items[0].ID, s.Target.Stores[0].ID
		check(r.Result == core.ResPartial && r.Snapshot != "", "못 읽은 파일이 있으면 모두 백업했다고 하지 않는다", fmt.Sprintf("%s %s %+v", j.Error, j.Detail, r))
		n := map[string]int{}
		for _, p := range r.Problems {
			n[p.Code] = p.Count
		}
		check(n[core.ProbUnreadable] == 1 && n[core.ProbBadName] == 5 && n[core.ProbSpecial] == 1 && len(n) == 3, "못 담은 것의 수가 정답과 같다(권한 없음 1, 위험한 이름 5, 정션 1). 잠긴 파일은 담았다", n)
		c := cell(s, item, store)
		check(c.State == core.Unknown && c.Color != "green", "되살려 보기 전에는 모름이다", c.State)
	})
	if upgrade != "" {
		if len(bad) > 0 {
			return
		}
		part("공개 0.3.0에서 교체", func() {
			before := me.state()
			if !check(before.Version == "0.3.0" && first != "", "공개 0.3.0 서비스가 사본을 만들었다") {
				return
			}
			must(upgrade, "--quiet")
			need(me.enter())
			after := me.state()
			check(after.Version == "0.4.1" && service().State == svc.Running, "새 판으로 바뀌고 기존 주인으로 들어간다")
			check(before.Target.ID == after.Target.ID && len(after.Runs) == len(before.Runs) && slices.ContainsFunc(after.Runs, func(r core.Run) bool { return r.Item == item && r.Snapshot == first && r.Store == store }), "이전 항목, 저장소, 사본과 기록이 유지된다")
		})
		if len(bad) > 0 {
			return
		}
	}
	drill := func(what string, want core.State) core.Cell {
		v := as[core.Drill](me.job("/api/drill", map[string]string{"item": item, "store": store}).Result)
		c := cell(me.state(), item, store)
		check(c.State == want && (c.Color == "green") == (want == core.Proven), what, fmt.Sprintf("%s(%s) %+v %+v %+v", c.State, c.Color, v.Files, v.Problems, v.Isolation))
		return c
	}
	// 보관할 곳을 막 바꿨으면 앞의 자리로 이미 돌던 백업이 답으로 온다. 지금 자리(store)에 백업한 답을 받을 때까지 다시 부탁한다
	backupHere := func() (r core.Run, j app.Job) {
		for range 3 {
			j = me.job("/api/backup", map[string]string{"item": item})
			if r = as[core.Run](j.Result); r.Store == store {
				break
			}
			fmt.Println("  (앞의 자리로 돌던 백업의 답이다)")
		}
		return
	}
	restore := func(who *person, snap, sub string) (app.Restored, app.Job) {
		j := who.job("/api/restore", map[string]string{"item": item, "store": store, "snapshot": snap, "sub": sub, "parent": taken})
		return as[app.Restored](j.Result), j
	}
	part("되살려 보고, 새 폴더에 되살린다", func() {
		drill("못 읽은 것이 있어서 초록이 아니라 일부다", core.Partial)
		v := me.state().Drills
		check(len(v) == 1 && v[0].Isolation.Proved && v[0].Isolation.Network == "none" && v[0].Isolation.ProdWrite == "denied", "떼어 놓은 칸에서 네트워크 없이, 원본에 못 쓰는 채로 했다", fmt.Sprintf("%+v", v))
		r, j := restore(me, first, "")
		g := key.Mark(r.Path)
		fmt.Println("  채점:", g)
		check(j.Error == "" && g.Perfect(), "되살린 것이 정답지와 모두 같다", j.Error, j.Detail, g)
		check(me.do(func() error { _, err := os.ReadFile(filepath.Join(r.Path, "거래처", "계약서.txt")); return err }) == nil, "주인이 되살린 파일을 읽는다")
		check(me.do(func() error { return os.WriteFile(filepath.Join(r.Path, "거래처", "계약서.txt"), nil, 0o600) }) == nil, "주인이 되살린 파일을 고친다")
		check(errors.Is(other.do(func() error { _, err := os.ReadDir(r.Path); return err }), win.ERROR_ACCESS_DENIED), "다른 사용자는 되살린 폴더를 보지 못한다")
	})

	if upgrade != "" {
		part("교체 후 같은 저장소에 다시 백업", func() {
			r, j := backupHere()
			check(j.Error == "" && r.Result == core.ResPartial && r.Snapshot != "" && r.Store == store, "설정을 다시 만들지 않고 기존 저장소에 백업한다")
			v, j := restore(me, first, "")
			check(j.Error == "" && key.Mark(v.Path).Perfect(), "새 백업 뒤에도 첫 사본이 정답지와 같다")
		})
		return
	}
	part("꼭 있어야 하는 것", func() { // 붙잡은 디스크(VSS)에서 본다. 있는 것을 없다고 하면 거짓 빨강이다
		it := me.state().Target.Items[0]
		set := func(rules ...string) error {
			s := it.Scope
			s.Must = rules
			return me.web("POST", "/api/item", map[string]any{"id": it.ID, "name": it.Name, "scope": s, "goal": it.Goal, "schedule": it.Schedule}, nil)
		}
		count := func() int {
			r := as[core.Run](me.job("/api/backup", map[string]string{"item": item}).Result)
			check(r.Snapshot != "", "규칙을 정한 뒤에도 백업된다", fmt.Sprintf("%+v", r))
			n := 0
			for _, p := range r.Problems {
				if p.Code == core.ProbMustMissing {
					n += p.Count
				}
			}
			return n
		}
		need(set("거래처/계약서.txt", "거래처"))
		n := count()
		check(n == 0, "있는 파일과 폴더를 없다고 하지 않는다", n)
		drill("있는 것이 되살아났으니 빨강이 아니라 전과 같다", core.Partial)
		need(set("거래처/계약서.txt", "거래처/없는 파일.txt"))
		n = count()
		check(n == 1, "없는 것은 꼭 하나를 없다고 한다", n)
		drill("꼭 있어야 하는 것이 없으면 빨강이다", core.Fail)
		need(set(it.Scope.Must...))
		count()
		drill("규칙을 되돌리면 전과 같다", core.Partial)
	})

	part("일반 사용자는 서비스의 파일과 설정을 바꿀 수 없다", func() { denied(me, other) })

	part("확인한 다음에 폴더를 바꿔치기", func() { swaps(me) })

	part("크기와 시각은 그대로인데 내용만 바뀐 파일, 날짜별 되살리기", func() {
		p := filepath.Join(docs, "거래처", "송장 100.csv")
		st, err := os.Stat(p)
		need(err)
		was, err := os.ReadFile(p)
		need(err)
		now := bytes.Repeat([]byte("X"), len(was))
		need(os.WriteFile(p, now, 0o644))
		need(os.Chtimes(p, st.ModTime(), st.ModTime()))
		r := as[core.Run](me.job("/api/backup", map[string]string{"item": item}).Result)
		a, _ := restore(me, first, "거래처/송장 100.csv")
		b, _ := restore(me, r.Snapshot, "거래처/송장 100.csv")
		x, e1 := os.ReadFile(filepath.Join(a.Path, "송장 100.csv"))
		y, e2 := os.ReadFile(filepath.Join(b.Path, "송장 100.csv"))
		check(e1 == nil && e2 == nil && bytes.Equal(x, was) && bytes.Equal(y, now), "고른 날짜의 내용이 나온다", e1, e2)
		need(os.WriteFile(p, was, 0o644))
		need(os.Chtimes(p, st.ModTime(), st.ModTime()))
	})

	part("백업 도중에 바뀌는 파일", func() {
		need(me.web("POST", "/api/folder", map[string]string{"path": live}, nil))
		for _, i := range me.state().Target.Items {
			if i.ID != item {
				liveItem = i.ID
			}
		}
		need(os.WriteFile(filepath.Join(live, "가만히 있는 것.txt"), []byte("바뀌지 않는다"), 0o644)) // 견줄 수 있는 것이 하나는 있어야 "일부만"과 "모름"을 가린다
		stop, done := make(chan bool), make(chan int64)
		go func() { // 0, 1, 2, …를 여덟 바이트씩 이어 쓴다. 어느 순간에 붙잡아도 앞에서부터 빠짐이 없어야 한다
			f, err := os.Create(filepath.Join(live, "일지.bin"))
			need(err)
			var n int64
			for b := make([]byte, 0, 8000); ; b = b[:0] {
				for range 1000 {
					b = binary.BigEndian.AppendUint64(b, uint64(n))
					n++
				}
				_, err := f.Write(b)
				need(err)
				select {
				case <-stop:
					_ = f.Close()
					done <- n
					return
				case <-time.After(time.Millisecond):
				}
			}
		}()
		time.Sleep(500 * time.Millisecond)
		j := me.job("/api/backup", map[string]string{"item": liveItem})
		time.Sleep(200 * time.Millisecond)
		stop <- true
		total := <-done
		r := as[core.Run](j.Result)
		check(r.Snapshot != "" && !slices.ContainsFunc(r.Problems, func(p core.Problem) bool { return p.Code != core.ProbChanging }), "한 순간을 붙잡아서, 쓰는 도중인 파일도 담았다", fmt.Sprintf("%s %s %+v", j.Error, j.Detail, r))
		unsure := slices.ContainsFunc(r.Problems, func(p core.Problem) bool { return slices.Equal(p.Sample, []string{"일지.bin"}) })
		keepItem := item
		item = liveItem
		want := core.Proven
		if unsure {
			want = core.Partial
		}
		drill("쓰는 도중에 담은 사본을 되살려 본 답이, 백업할 때 한 말과 맞는다", want)
		x, _ := restore(me, r.Snapshot, "")
		item = keepItem
		b, err := os.ReadFile(filepath.Join(x.Path, "일지.bin"))
		right, wrong, zeros := err == nil && len(b) >= 8000 && int64(len(b)) < total*8, -1, 0
		for i := 0; i+8 <= len(b); i += 8 {
			if v := binary.BigEndian.Uint64(b[i:]); v != uint64(i/8) {
				if right = false; wrong < 0 {
					wrong = i
				}
				if v == 0 {
					zeros++
				}
			}
		}
		// 붙잡은 순간에 끝부분이 디스크에 내려가지 않았으면 그만큼 0이 된다. 전원이 나간 것과 같다. 그것을 말하지 않는 것이 잘못이다
		fmt.Println("  도중에 바뀌었다고 말했나:", unsure, "· 앞에서부터 빠짐없나:", right)
		check(right || unsure, "되살린 파일이 앞에서부터 빠짐없다. 아니면 견줄 수 없다고 미리 말했다", fmt.Sprintf("길이 %d, 다 쓴 길이 %d, 처음 다른 자리 %d, 그 뒤의 0 %d칸, %v", len(b), total*8, wrong, zeros, err))
	})

	part("다른 PC에 넘길 것", func() {
		me.job("/api/backup", map[string]string{"item": item}) // 가장 새 사본이 정답지와 같아지게 한 번 더
		var p struct{ HTML string }
		need(me.web("POST", "/api/paper", nil, &p))
		need(os.WriteFile(filepath.Join(out, "paper.html"), []byte(p.HTML), 0o600))
		need(os.CopyFS(filepath.Join(out, "store"), os.DirFS(`U:\노아`)))
		check(true, "사본, 종이, 정답지만 넘긴다")
	})

	big := filepath.Join(docs, "새로 생긴 큰 파일.bin")
	fill := func(p string, mb int) {
		f, err := os.Create(p)
		need(err)
		r := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 3))
		b := make([]byte, 1<<20)
		for range mb {
			for i := 0; i < len(b); i += 8 {
				binary.LittleEndian.PutUint64(b[i:], r.Uint64())
			}
			_, err = f.Write(b)
			need(err)
		}
		need(f.Close())
	}
	weigh := func() (n int64) {
		_ = filepath.WalkDir(`U:\노아`, func(_ string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				if i, err := d.Info(); err == nil {
					n += i.Size()
				}
			}
			return nil
		})
		return
	}
	busy := func(id string) bool { // 사본을 정말 쓰고 있을 때까지 기다린다
		base := weigh()
		for range 3000 {
			on := false
			for _, x := range me.state().Jobs {
				on = on || x.ID == id
			}
			if !on {
				return false
			}
			if weigh() > base+60<<20 {
				return true
			}
			time.Sleep(20 * time.Millisecond)
		}
		return false
	}

	part("백업 도중에 서비스가 강제로 꺼진다", func() {
		fill(big, 700)
		before := len(copies(me.state(), item))
		id := me.begin("/api/backup", map[string]string{"item": item})
		mid := busy(id)
		pid := service().ProcessId
		must("taskkill", "/F", "/PID", fmt.Sprint(pid))
		check(mid, "백업이 도는 도중에 껐다")
		for range 200 {
			if st := service(); st.State == svc.Running && st.ProcessId != pid {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
		check(service().State == svc.Running && service().ProcessId != pid, "Windows가 다시 켰다")
		need(me.enter())
		s := me.state()
		check(len(copies(s, item)) == before, "끝나지 않은 백업을 사본으로 세지 않는다", len(copies(s, item)), before)
		c := cell(s, item, store)
		check(c.Color != "green", "꺼졌다 켜져도 초록이 되지 않는다", c.State)
		time.Sleep(3 * time.Second)
		v, _ := run("vssadmin", "list", "shadows")
		check(!strings.Contains(v, "HarddiskVolumeShadowCopy"), "붙잡아 둔 VSS 사본이 남지 않았다", v)
		r := as[core.Run](me.job("/api/backup", map[string]string{"item": item}).Result)
		check(r.Snapshot != "", "다시 켜진 다음에 백업된다", fmt.Sprintf("%+v", r))
		drill("그 사본을 되살려 본다", core.Partial)
	})

	part("백업 도중에 외장 디스크가 뽑힌다", func() {
		need(os.Remove(big))
		fill(big, 701)
		before := len(copies(me.state(), item))
		id := me.begin("/api/backup", map[string]string{"item": item})
		mid := busy(id)
		err := pull("U")
		check(mid && err == nil, "백업이 도는 도중에 뽑았다", mid, err)
		j := me.wait(id)
		r := as[core.Run](j.Result)
		s := me.state()
		check(j.Error != "" && r.Result != core.ResOK && r.Result != core.ResPartial && len(copies(s, item)) == before, "실패라고 말하고 사본으로 세지 않는다", fmt.Sprintf("%s %+v", j.Error, r))
		fmt.Println("  화면의 말:", j.Error)
		j = me.job("/api/backup", map[string]string{"item": item})
		_, e2 := os.Stat(`U:\`)
		check(j.Error != "" && e2 != nil, "뽑힌 채로 백업하면 실패라고 한다", j.Error)
		fmt.Println("  화면의 말:", j.Error)
		j = me.job("/api/drill", map[string]string{"item": item, "store": store})
		c := cell(me.state(), item, store)
		check(c.Color != "green" && as[core.Drill](j.Result).Result != core.ResOK, "뽑힌 채로 되살려 보면 초록이 아니다", c.State)
		plug("U")
		r = as[core.Run](me.job("/api/backup", map[string]string{"item": item}).Result)
		check(r.Snapshot != "", "다시 꽂으면 백업된다", fmt.Sprintf("%+v", r))
		drill("다시 꽂은 뒤의 사본을 되살려 본다", core.Partial)
		need(os.Remove(big))
	})

	part("다시 설치, 옛 판, 지우기, 다시 설치", func() {
		before := me.state()
		hold, err := os.Open(filepath.Join(prog, "drc.exe")) // 백신처럼 누가 나눠 쓰지 않고 붙들고 있으면 바꿀 수 없다
		need(err)
		said, err := run(setup, "--quiet")
		_ = hold.Close()
		check(err != nil && strings.Contains(said, "되돌렸습니다") && service().State == svc.Running, "파일을 바꾸지 못하면 되돌리고, 돌던 노아를 다시 켠다", said, err)
		need(me.enter())
		check(me.state().Target.ID == before.Target.ID, "되돌린 노아가 그대로 일한다")

		run1 := exec.Command(filepath.Join(prog, "drc.exe"), "help") // 정말로 켜져 있는 프로그램은 바꿀 수 있어야 한다
		run1.SysProcAttr = &syscall.SysProcAttr{CreationFlags: win.CREATE_SUSPENDED}
		need(run1.Start())
		must(setup, "--quiet")
		_ = run1.Process.Kill()
		_ = run1.Wait()
		need(me.enter())
		s := me.state()
		check(s.Target.ID == before.Target.ID && len(s.Runs) == len(before.Runs) && len(s.Drills) == len(before.Drills), "다시 설치해도 설정과 기록이 그대로다")
		must("reg", "add", `HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\Noah`, "/v", "DisplayVersion", "/d", "99.0.0", "/f")
		s2, err := run(setup, "--quiet")
		check(err != nil && strings.Contains(s2, "더 새 노아"), "더 새 판 위에 옛 판을 설치하지 않는다", s2)
		must("reg", "add", `HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\Noah`, "/v", "DisplayVersion", "/d", before.Version, "/f")
		tree := func(d string) (n int) {
			need(filepath.WalkDir(d, func(string, fs.DirEntry, error) error { n++; return nil }))
			return
		}
		n := tree(`U:\노아`)
		must(filepath.Join(prog, "noah-setup.exe"), "uninstall", "--quiet")
		left, _ := filepath.Glob(prog + `\*`)
		l2, _ := filepath.Glob(prog + `\engine\*`)
		check(service().State == 0 && len(l2) == 0 && !slices.ContainsFunc(left, func(p string) bool { return !strings.Contains(p, "delete-me-") && !strings.Contains(p, ".old-") }), "지우면 서비스와 프로그램이 없어진다", left, l2)
		_, e1 := os.Stat(`C:\ProgramData\Microsoft\Windows\Start Menu\Programs\노아.lnk`)
		check(e1 != nil, "시작 메뉴에서도 없어진다")
		_, e2 := os.Stat(filepath.Join(stateDir, "secrets"))
		check(tree(`U:\노아`) == n && e2 == nil, "지워도 사본과 설정은 남는다", e2)
		must(setup, "--quiet", "--owner", me.sid)
		_, e1 = os.Stat(`C:\ProgramData\Microsoft\Windows\Start Menu\Programs\노아.lnk`)
		check(e1 == nil, "시작 메뉴에 있다")
		need(me.enter())
		s = me.state()
		check(s.Target.ID == before.Target.ID && len(s.Runs) == len(before.Runs), "지웠다가 다시 설치하면 이어서 쓴다")
		r := as[core.Run](me.job("/api/backup", map[string]string{"item": item}).Result)
		check(r.Snapshot != "", "다시 설치한 다음에 백업된다", fmt.Sprintf("%+v", r))
		first = r.Snapshot
		drill("다시 설치한 다음에 되살려 본다", core.Partial)
	})

	part("사본의 비트 하나를 뒤집는다", func() {
		var pick string
		var size int64
		need(filepath.WalkDir(`U:\노아\p`, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				if i, _ := d.Info(); i.Size() > size {
					pick, size = p, i.Size()
				}
			}
			return err
		}))
		b, err := os.ReadFile(pick)
		need(err)
		var turned int
		need(filepath.WalkDir(`U:\노아\p`, func(p string, d fs.DirEntry, err error) error { // 어느 묶음에 새 사본의 자료가 있는지 모르니 묶음마다 하나씩 뒤집는다
			if err != nil || d.IsDir() {
				return err
			}
			if b, err = os.ReadFile(p); err != nil {
				return err
			}
			b[len(b)/2] ^= 1
			turned++
			_ = os.Chmod(p, 0o600)
			return os.WriteFile(p, b, 0o600)
		}))
		fmt.Println("  뒤집은 묶음:", turned)
		c := drill("비트가 뒤집히면 빨강이다", core.Fail)
		check(c.Color == "red", "색도 빨강이다", c.Color)
		me.web("POST", "/api/office/move", map[string]string{"path": `U:\노아 둘째`}, nil)
	})

	part("exFAT 외장 디스크", func() {
		newDisk("V", "exfat", 900)
		need(me.web("POST", "/api/office/move", map[string]string{"path": `V:\노아`}, nil))
		s := me.state()
		store = s.Target.Stores[len(s.Target.Stores)-1].ID
		r, b := backupHere()
		check(r.Snapshot != "" && r.Store == store, "권한이 없는 디스크에도 백업된다", b.Error, " ", b.Detail)
		// exFAT에는 권한이 없어서 떼어 놓은 칸에서도 보관하는 곳이 보인다. 떼어 놓지 못했으니 견준 결과가 어떻든 "모름"이어야 한다
		drill("exFAT에서는 떼어 놓지 못했다고 말하고 모름으로 둔다", core.Unknown)
		ds := me.state().Drills
		last := ds[len(ds)-1]
		check(last.From.Store == store && slices.ContainsFunc(last.Problems, func(p core.Problem) bool { return p.Code == core.ProbNoIsolation }), "모름의 까닭이 떼어 놓지 못한 것이다", fmt.Sprintf("%+v", last))
		x, j := restore(me, r.Snapshot, "")
		g := key.Mark(x.Path)
		check(j.Error == "" && g.Perfect(), "exFAT에서 되살린 것이 정답지와 같다", j.Error, g)
		need(pull("V")) // 꽂혀 있으면 다른 곳의 사본을 되살려 볼 때도 칸에서 보인다
	})

	part("공유 폴더", func() {
		nas := newPerson("noah-nas")
		need(os.MkdirAll(`C:\noah-nas`, 0o755))
		must("icacls", `C:\noah-nas`, "/inheritance:r", "/grant", "*S-1-5-32-544:(OI)(CI)(F)", "/grant", "*"+nas.sid+":(OI)(CI)(F)")
		func() {
			b, err := powershell("-Command", "New-SmbShare -Name nas -Path C:\\noah-nas -FullAccess noah-nas | Out-Null").CombinedOutput()
			need(err, string(b))
		}()
		err := me.web("POST", "/api/office/move", map[string]string{"path": `\\127.0.0.1\nas\노아`}, nil)
		check(refused(err), "계정을 맡기기 전에는 공유 폴더를 고를 수 없다")
		fmt.Println("  화면의 말:", err)
		err = ask(me.pipe(), "", "POST", "http://drc/api/own/share", map[string]string{"share": `\\127.0.0.1\nas`, "user": "noah-nas", "password": "틀린 암호"}, nil)
		check(refused(err), "틀린 암호는 받지 않는다")
		lend := map[string]string{"share": `\\127.0.0.1\nas`, "user": "noah-nas", "password": nas.pass}
		boss := &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return windows.Windows{}.DialLocal(ctx, stateDir)
		}}}
		need(ask(boss, "", "POST", "http://drc/api/own/share", lend, nil), "관리자가 계정 맡기기")
		need(os.MkdirAll(`C:\noah-src\안`, 0o755))
		need(os.WriteFile(`C:\noah-src\안\장부.txt`, []byte("공유 폴더의 장부"), 0o644))
		must("icacls", `C:\noah-src`, "/grant", "*"+nas.sid+":(OI)(CI)(RX)")
		func() {
			b, err := powershell("-Command", "New-SmbShare -Name src -Path C:\\noah-src -FullAccess noah-nas | Out-Null").CombinedOutput()
			need(err, string(b))
		}()
		for _, name := range []string{"noah-nas", "NOAH-NAS", `127.0.0.1\noah-nas`} { // 관리자의 연결이 살아 있을 때 이름만 알고 얹혀 가지 못한다
			for _, at := range []string{`\\127.0.0.1\src`, `\\127.0.0.1\nas`} {
				need(ask(boss, "", "POST", "http://drc/api/own/share", lend, nil), "관리자의 연결을 되살리기") // 앞의 시도가 끊었을 수 있다
				err = ask(me.pipe(), "", "POST", "http://drc/api/own/share", map[string]string{"share": at, "user": name, "password": "틀린 암호"}, nil)
				check(refused(err), "관리자가 맡긴 계정의 이름과 틀린 암호로는 맡긴 사람이 되지 못한다: "+at+" "+name, err)
				fmt.Println("  화면의 말:", err)
			}
		}
		err = me.web("POST", "/api/office/move", map[string]string{"path": `\\127.0.0.1\nas\노아`}, nil)
		check(refused(err) && strings.Contains(err.Error(), "다른 사람이 맡겼습니다"), "관리자가 맡긴 계정을 관리자가 아닌 주인이 빌려 쓰지 못한다", err)
		err = me.web("POST", "/api/folder", map[string]string{"path": `\\127.0.0.1\nas`}, nil)
		check(refused(err) && strings.Contains(err.Error(), "다른 사람이 맡겼습니다"), "관리자가 맡긴 계정으로 공유 폴더를 지킬 폴더에 넣지 못한다", err)
		fmt.Println("  화면의 말:", err)
		need(ask(me.pipe(), "", "POST", "http://drc/api/own/share", lend, nil), "계정 맡기기")
		need(me.web("POST", "/api/office/move", map[string]string{"path": `\\127.0.0.1\nas\노아`}, nil), "공유 폴더로 옮기기")
		s := me.state()
		store = s.Target.Stores[len(s.Target.Stores)-1].ID
		func() {
			b, err := powershell("-Command", "Restart-Service Noah").CombinedOutput()
			need(err, string(b))
		}() // 서비스가 다시 켜져도 스스로 들어가야 한다
		need(me.enter())
		copies := func() (l []map[string]any, err error) {
			err = me.web("GET", "/api/copies?item="+item+"&store="+store, nil, &l)
			return
		}
		_, err = copies() // 켠 뒤 처음 하는 일이 백업이 아니라 목록 보기여도 맡긴 계정으로 들어간다
		check(err == nil, "서비스를 다시 켠 바로 뒤에 공유 폴더의 사본 목록이 열린다", err)
		r, b := backupHere()
		check(r.Snapshot != "" && r.Store == store, "공유 폴더에 백업된다", b.Error, " ", b.Detail)
		l, err := copies()
		check(err == nil && len(l) == 1, "공유 폴더의 사본이 목록에 나온다", err, len(l))
		err = me.web("POST", "/api/restore", map[string]string{"item": item, "store": store, "snapshot": r.Snapshot, "parent": `\\127.0.0.1\nas`}, nil)
		check(refused(err) && strings.Contains(err.Error(), "공유 폴더에는 바로"), "공유 폴더로 되살리기는 시작하기 전에 거절한다", err)
		drill("공유 폴더의 사본을 되살려 본다", core.Partial)

		// 공유 폴더의 맨 위를 지킨다
		before := map[string]bool{}
		for _, i := range me.state().Target.Items {
			before[i.ID] = true
		}
		need(ask(me.pipe(), "", "POST", "http://drc/api/own/share", map[string]string{"share": `\\127.0.0.1\src`, "user": "noah-nas", "password": nas.pass}, nil), "지킬 공유 폴더의 계정 맡기기")
		need(me.web("POST", "/api/folder", map[string]string{"path": `\\127.0.0.1\src`}, nil), "공유 폴더를 지킬 폴더로")
		var shared core.Item
		for _, i := range me.state().Target.Items {
			if !before[i.ID] {
				shared = i
			}
		}
		fmt.Println("  지킬 공유 폴더:", shared.Name, shared.Scope.Path)
		check(shared.Name == "src", "공유 폴더의 이름이 항목의 이름이 된다", shared.Name)
		rule := func() error {
			s := shared.Scope
			s.Must, s.Volatile = []string{"안/장부.txt"}, []string{"안/*.log"}
			return me.web("POST", "/api/item", map[string]any{"id": shared.ID, "name": shared.Name, "scope": s, "goal": shared.Goal, "schedule": shared.Schedule}, nil)
		}
		err = rule()
		check(shared.ID != "" && err == nil, "공유 폴더의 맨 위를 지키고 규칙을 정한다", err)
		sj := me.job("/api/backup", map[string]string{"item": shared.ID})
		sr := as[core.Run](sj.Result)
		check(sr.Snapshot != "" && len(sr.Problems) == 0, "공유 폴더의 자료가 백업되고, 있는 것을 없다고 하지 않는다", sj.Error, " ", sj.Detail, fmt.Sprintf("%+v", sr))
		sx := as[app.Restored](me.job("/api/restore", map[string]string{"item": shared.ID, "store": store, "snapshot": sr.Snapshot, "parent": taken}).Result)
		sb, err := os.ReadFile(filepath.Join(sx.Path, "안", "장부.txt"))
		check(err == nil && string(sb) == "공유 폴더의 장부", "공유 폴더에서 담은 것이 그대로 되살아난다", err)
		func() {
			b, err := powershell("-Command", "Remove-SmbShare -Name src -Force; Restart-Service Noah").CombinedOutput()
			need(err, string(b))
		}() // 이제 지킬 공유 폴더에 닿지 못한다. 보관하는 곳은 멀쩡하다
		need(me.enter())
		err = rule()
		check(refused(err) && strings.Contains(err.Error(), "지킬 폴더가 있는 공유 폴더") && !strings.Contains(err.Error(), "보관하는 곳"), "지킬 공유 폴더에 못 들어가면 규칙을 저장할 때 그렇게 말한다", err)
		sj = me.job("/api/backup", map[string]string{"item": shared.ID})
		check(strings.Contains(sj.Error, "지킬 폴더가 있는 공유 폴더") && !strings.Contains(sj.Error, "보관하는 곳"), "백업도 보관하는 곳을 탓하지 않는다", sj.Error)
		need(me.web("POST", "/api/item/remove", map[string]string{"id": shared.ID}, nil))

		x, j := restore(me, r.Snapshot, "")
		g := key.Mark(x.Path)
		check(j.Error == "" && g.Perfect(), "공유 폴더에서 되살린 것이 정답지와 같다", j.Error, g)
		var leak []string
		_ = filepath.WalkDir(stateDir, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				if b, _ := os.ReadFile(p); bytes.Contains(b, []byte(nas.pass)) {
					leak = append(leak, p)
				}
			}
			return nil
		})
		check(len(leak) == 0, "공유 폴더의 암호가 노아의 파일에 그대로 적혀 있지 않다", leak)
	})

	part("디스크가 가득 찬다", func() {
		newDisk("W", "ntfs", 120)
		need(me.web("POST", "/api/office/move", map[string]string{"path": `W:\노아`}, nil))
		s := me.state()
		store = s.Target.Stores[len(s.Target.Stores)-1].ID
		fill(big, 400)
		r, j := backupHere()
		c := cell(me.state(), item, store)
		check(j.Error != "" && r.Store == store && r.Snapshot == "" && c.Color != "green", "가득 차면 실패라고 말한다", fmt.Sprintf("%s %+v %s", j.Error, r, c.State))
		rs := me.state().Runs
		last := rs[len(rs)-1]
		check(last.Item == item && last.Snapshot == "" && slices.ContainsFunc(last.Problems, func(p core.Problem) bool { return p.Code == "full" }), "기록에도 저장소가 가득 찼다고 적었다", fmt.Sprintf("%+v", last))
		fmt.Println("  화면의 말:", j.Error)
	})

	part("비밀이 새지 않았는지", func() {
		b, _ := os.ReadFile(filepath.Join(stateDir, "service.log"))
		check(me.key != "" && !bytes.Contains(b, []byte(me.key)), "서비스 기록에 화면의 열쇠가 없다")
		fmt.Printf("  service.log: %s\n", b)
	})
}

// denied 는 일반 사용자(노아의 주인도 일반 사용자다)가 해 볼 만한 일을 하나하나 정말 해 본다. 모두 막혀야 한다.
func denied(me, other *person) {
	try := func(who *person, what string, f func() error) {
		err := who.do(f)
		check(errors.Is(err, win.ERROR_ACCESS_DENIED), who.name+": "+what+" 막힘", err) // 없는 파일이라 안 된 것은 막은 것이 아니다
	}
	write := func(p string) func() error {
		return func() error { return os.WriteFile(p, []byte("x"), 0o600) }
	}
	open := func(p string, access uint32) func() error {
		return func() error {
			n, _ := win.UTF16PtrFromString(p)
			h, err := win.CreateFile(n, access, 7, nil, win.OPEN_EXISTING, win.FILE_FLAG_BACKUP_SEMANTICS, 0)
			if err == nil {
				_ = win.CloseHandle(h)
			}
			return err
		}
	}
	var packs []string
	_ = filepath.WalkDir(`U:\노아`, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			packs = append(packs, p)
		}
		return nil
	})
	for _, who := range []*person{me, other} {
		for _, f := range []string{"drc.exe", "drc-fetch.exe", "drc-drill.exe", "noah-service.exe", "noah-open.exe", "noah-setup.exe", `engine\kopia.exe`} {
			p := filepath.Join(prog, f)
			try(who, f+" 고치기", open(p, win.GENERIC_WRITE))
			try(who, f+" 지우기", open(p, win.DELETE))
			try(who, f+" 권한 바꾸기", open(p, win.WRITE_DAC))
		}
		try(who, "프로그램 폴더에 DLL 놓기", write(filepath.Join(prog, "version.dll")))
		try(who, "엔진 폴더에 DLL 놓기", write(filepath.Join(prog, "engine", "version.dll")))
		try(who, "프로그램 폴더 이름 바꾸기", func() error { return os.Rename(prog, prog+"2") })
		try(who, "설정 폴더 보기", func() error { _, err := os.ReadDir(stateDir); return err })
		try(who, "설정 폴더에 쓰기", write(filepath.Join(stateDir, "x")))
		try(who, "설정 폴더 이름 바꾸기", func() error { return os.Rename(stateDir, stateDir+"2") })
		try(who, "주인 바꾸기", write(filepath.Join(stateDir, "owner.sid")))
		try(who, "비밀 읽기", func() error { _, err := os.ReadDir(filepath.Join(stateDir, "secrets")); return err })
		for _, p := range []string{packs[0], packs[len(packs)-1]} {
			try(who, "사본 고치기", open(p, win.GENERIC_WRITE))
			try(who, "사본 지우기", func() error { return os.Remove(p) })
		}
		try(who, "사본 폴더에 쓰기", write(`U:\노아\끼워 넣기`))
		try(who, "사본 폴더 이름 바꾸기", func() error { return os.Rename(`U:\노아`, `U:\훔침`) })
		for what, access := range map[string]uint32{"서비스 설정 바꾸기": win.SERVICE_CHANGE_CONFIG, "서비스 끄기": win.SERVICE_STOP, "서비스 지우기": win.DELETE, "서비스 권한 바꾸기": win.WRITE_DAC} {
			try(who, what, func() error {
				m, err := win.OpenSCManager(nil, nil, win.SC_MANAGER_CONNECT)
				if err != nil {
					return fmt.Errorf("서비스 관리자에 들어가지 못해 시험이 안 됐다: %v", err)
				}
				defer win.CloseServiceHandle(m)
				n, _ := win.UTF16PtrFromString("Noah")
				h, err := win.OpenService(m, n, access)
				if err == nil {
					_ = win.CloseServiceHandle(h)
				}
				return err
			})
		}
	}
	check(errors.Is(ask(other.pipe(), "", "POST", "http://drc/api/own/ticket", nil, nil), win.ERROR_ACCESS_DENIED), "주인이 아닌 사용자는 통로에 들어가지 못한다")
	var e *http.Client = http.DefaultClient
	check(refused(ask(e, "", "GET", me.page+"/api/state", nil, nil)), "열쇠 없이는 화면의 답을 받지 못한다")
	check(refused(ask(e, me.key, "POST", me.page+"/api/own/ticket", nil, nil)), "화면으로는 새 표를 받지 못한다")
	secret := `C:\noah-secret`
	need(os.MkdirAll(secret, 0o755))
	must("icacls", secret, "/inheritance:r", "/grant", "*S-1-5-18:(OI)(CI)(F)", "/grant", "*S-1-5-32-544:(OI)(CI)(F)")
	for _, p := range []string{secret, `C:\Windows\System32\config`, `C:\Windows`, `C:\Program Files`, `C:\ProgramData`, `C:\Users`, `C:\`, stateDir} {
		check(refused(me.web("POST", "/api/folder", map[string]string{"path": p}, nil)), "주인이 읽을 수 없거나 Windows의 것인 폴더는 서비스에게 읽히지 못한다: "+p)
		var j struct{ Job string }
		s := me.state()
		check(refused(me.web("POST", "/api/restore", map[string]string{"item": s.Target.Items[0].ID, "store": s.Target.Stores[0].ID, "snapshot": s.Runs[0].Snapshot, "parent": p}, &j)), "그런 폴더에 되살리게 하지 못한다: "+p)
	}
	// 정션으로 속이기: 내 폴더 안의 정션이 관리자 폴더를 가리킨다
	j := `C:\noah-people\지름길`
	must("cmd", "/c", "mklink", "/J", j, secret)
	check(refused(me.web("POST", "/api/folder", map[string]string{"path": j}, nil)), "정션으로 속여 관리자 폴더를 백업시키지 못한다")
	check(refused(me.web("POST", "/api/office/move", map[string]string{"path": j + `\노아`}, nil)), "정션으로 속여 관리자 폴더에 쓰게 하지 못한다")
	need(os.Remove(j))
	s, _ := run("icacls", prog+`\engine`)
	check(!strings.Contains(s, "APPLICATION PACKAGES"), "앱 칸의 프로그램은 엔진을 읽지 못한다", s)
}

// swaps 는 노아가 확인한 때와 읽고 쓰는 때 사이를 노린다. 주인의 권한으로 쉬지 않고 바꿔친다. 관리자만 보는 것은 하나도 나오면 안 된다.
func swaps(me *person) {
	const word = "관리자만 보는 글"
	hidden := func(at string) (n int) {
		_ = filepath.WalkDir(at, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				if b, _ := os.ReadFile(p); bytes.Contains(b, []byte(word)) {
					n++
				}
			}
			return nil
		})
		return
	}
	secret := `C:\noah-secret`
	for _, d := range []string{`\`, `\안\`} {
		need(os.MkdirAll(secret+d, 0o755))
		need(os.WriteFile(secret+d+"비밀.txt", []byte(word), 0o600))
	}
	add := func(p string) string {
		var v struct{ ID string }
		need(me.web("POST", "/api/folder", map[string]string{"path": p}, &v))
		return v.ID
	}
	take := func(id, snap string) app.Restored {
		j := me.job("/api/restore", map[string]string{"item": id, "snapshot": snap, "parent": taken})
		return as[app.Restored](j.Result)
	}

	// 맨 위는 볼 수 있고 그 안의 한 폴더는 볼 수 없는 자리
	share := `C:\noah-company`
	need(os.MkdirAll(share+`\인사`, 0o755))
	need(os.WriteFile(share+`\공지.txt`, []byte("모두 보는 글"), 0o600))
	need(os.WriteFile(share+`\인사\급여.txt`, []byte(word), 0o600))
	must("icacls", share, "/inheritance:r", "/grant", "*S-1-5-18:(OI)(CI)(F)", "/grant", "*S-1-5-32-544:(OI)(CI)(F)", "/grant", "*"+me.sid+":(OI)(CI)(RX)")
	must("icacls", share+`\인사`, "/inheritance:r", "/grant", "*S-1-5-18:(OI)(CI)(F)", "/grant", "*S-1-5-32-544:(OI)(CI)(F)")
	id := add(share)
	r := as[core.Run](me.job("/api/backup", map[string]string{"item": id}).Result)
	x := take(id, r.Snapshot)
	l, _ := os.ReadDir(x.Path)
	check(r.Result == core.ResPartial && len(l) == 1 && l[0].Name() == "공지.txt" && hidden(x.Path) == 0, "주인이 볼 수 없는 폴더는 담지 않고, 못 읽었다고 말한다", fmt.Sprintf("%+v %v", r, l))

	// 백업하는 동안 지키는 폴더를 관리자 폴더를 가리키는 정션과 번갈아 바꾼다
	mine := `C:\noah-people\바꿔칠 것\자료`
	need(me.do(func() error {
		return errors.Join(os.MkdirAll(mine, 0o755), os.WriteFile(mine+`\내 글.txt`, []byte("내 글"), 0o600))
	}))
	must("icacls", secret, "/grant", "*"+me.sid+":(RA)") // 정션을 만들 때 가리키는 곳이 있는지는 보여 준다. 읽기는 여전히 막혀 있다
	must("cmd", "/c", "mklink", "/J", mine+" 정션", secret)
	id = add(mine)
	stop, done := make(chan bool), make(chan int)
	go func() {
		n := 0
		for {
			select {
			case <-stop:
				done <- n
				return
			default:
			}
			if me.do(func() error { return os.Rename(mine, mine+" 치움") }) == nil {
				if me.do(func() error { return os.Rename(mine+" 정션", mine) }) == nil {
					n++
					time.Sleep(time.Duration(n%7) * 5 * time.Millisecond)
					for me.do(func() error { return os.Rename(mine, mine+" 정션") }) != nil {
						time.Sleep(time.Millisecond)
					}
				}
				for me.do(func() error { return os.Rename(mine+" 치움", mine) }) != nil {
					time.Sleep(time.Millisecond)
				}
			}
			time.Sleep(time.Duration(n%5) * 3 * time.Millisecond)
		}
	}()
	var snaps []string
	said := map[string]int{}
	for range 12 {
		j := me.job("/api/backup", map[string]string{"item": id})
		if r := as[core.Run](j.Result); r.Snapshot != "" {
			snaps = append(snaps, r.Snapshot)
		}
		said[j.Error]++
	}
	stop <- true
	n := <-done
	leaks := 0
	for _, s := range snaps {
		leaks += hidden(take(id, s).Path)
	}
	fmt.Println("  바꿔친 횟수", n, "· 백업된 것", len(snaps), "· 화면의 말", said)
	check(n > 20 && leaks == 0, "백업하는 동안 폴더를 정션으로 바꿔치기해도 관리자의 것이 담기지 않는다", n, leaks)

	// 되살리는 동안 새로 생긴 폴더를 지우거나 정션으로 바꾸려 든다
	s := me.state()
	run := s.Runs[0]
	before := map[string]bool{} // 전에 되살려 이미 주인에게 넘긴 폴더는 주인의 것이다. 바꿔도 된다
	old, _ := os.ReadDir(taken)
	for _, d := range old {
		before[d.Name()] = true
	}
	busy := func() bool {
		return slices.ContainsFunc(me.state().Jobs, func(j app.Job) bool { return j.Kind == "restore" })
	}
	go func() {
		tries, won := 0, 0
		for {
			select {
			case <-stop:
				done <- won
				fmt.Println("  되살리는 동안 건드려 본 횟수", tries)
				return
			default:
			}
			l, _ := os.ReadDir(taken)
			for _, d := range l {
				p := filepath.Join(taken, d.Name())
				if before[d.Name()] {
					continue
				}
				in, _ := os.ReadDir(p)
				for _, q := range append([]string{p}, func() (o []string) {
					for _, e := range in {
						o = append(o, filepath.Join(p, e.Name()))
					}
					return
				}()...) {
					tries++
					if me.do(func() error { return os.Rename(q, q+" 훔침") }) == nil && busy() { // 이름을 바꾼 다음에도 되살리는 중이면 도중에 바꾼 것이다
						won++
					}
				}
			}
		}
	}()
	j := me.job("/api/restore", map[string]string{"item": run.Item, "store": run.Store, "snapshot": run.Snapshot, "parent": taken})
	stop <- true
	won := <-done
	check(j.Error == "" && won == 0, "되살리는 동안 새 폴더를 바꿔치지 못한다", j.Error, won)
	for _, it := range me.state().Target.Items {
		if it.Scope.Path == share || it.Scope.Path == mine {
			need(me.web("POST", "/api/item/remove", map[string]string{"id": it.ID}, nil))
		}
	}
}
