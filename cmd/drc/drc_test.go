package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"html"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// 이 시험은 진짜 실행 파일을 사람이 쓰는 대로 켠다.

type kit struct {
	t         *testing.T
	bin, home string
}

func build(t *testing.T) kit {
	t.Helper()
	if os.Getenv("DRC_TEST_KOPIA") == "" {
		t.Skip("NOT RUN: DRC_TEST_KOPIA에 엔진의 경로를 적어야 한다")
	}
	k := kit{t, filepath.Join(t.TempDir(), "bin"), t.TempDir()}
	for _, p := range []string{"drc", "drc-fetch", "drc-drill"} {
		if out, err := exec.Command("go", "build", "-o", filepath.Join(k.bin, p), "../"+p).CombinedOutput(); err != nil {
			t.Fatal(string(out))
		}
	}
	if err := os.Mkdir(filepath.Join(k.bin, "engine"), 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(os.Getenv("DRC_TEST_KOPIA"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(k.bin, "engine", "kopia"), b, 0o755); err != nil {
		t.Fatal(err)
	}
	return k
}

func (k kit) try(stdin string, args ...string) (string, error) {
	x := exec.Command(filepath.Join(k.bin, "drc"), args...)
	x.Env, x.Stdin = []string{"HOME=" + k.home, "PATH=/usr/bin:/bin"}, strings.NewReader(stdin)
	out, err := x.CombinedOutput()
	return string(out), err
}

func (k kit) run(args ...string) string {
	k.t.Helper()
	out, err := k.try("", args...)
	if err != nil {
		k.t.Fatalf("drc %v: %v\n%s", args, err, out)
	}
	return out
}

func tree(t *testing.T, root string) map[string]string {
	t.Helper()
	m := map[string]string{}
	if err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		if d.Type().IsRegular() {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			h := sha256.Sum256(b)
			m[rel] = hex.EncodeToString(h[:])
		} else {
			m[rel] = d.Type().String()
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return m
}

func sameTree(t *testing.T, want, got map[string]string) {
	t.Helper()
	if len(want) != len(got) {
		t.Errorf("수가 다르다: %d, %d", len(want), len(got))
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("다르다: %s", k)
		}
	}
}

var tags = regexp.MustCompile(`<[^>]*>`)

// text 는 종이에 보이는 글자뿐이다. 사람이 보는 것과 같다.
func text(page string) string { return html.UnescapeString(tags.ReplaceAllString(page, " ")) }

// block 은 종이의 명령 한 덩어리다.
func block(t *testing.T, page, id string) string {
	t.Helper()
	m := regexp.MustCompile(`(?s)<pre class="sh" id="` + id + `">(.*?)</pre>`).FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("종이에 %s 덩어리가 없다", id)
	}
	return html.UnescapeString(m[1])
}

// 종이의 줄이 저절로 꺾이면 어디까지가 한 줄인지 알 수 없다. 이음표 없이 꺾인 주소와 이름은 그대로 치면 안 된다.
func narrow(t *testing.T, page string) {
	t.Helper()
	all := regexp.MustCompile(`(?s)<pre[^>]*>(.*?)</pre>`).FindAllStringSubmatch(page, -1)
	if len(all) < 5 {
		t.Fatalf("명령 덩어리가 %d개뿐이다", len(all))
	}
	for _, m := range all {
		for _, l := range strings.Split(html.UnescapeString(m[1]), "\n") {
			w := 0
			for _, r := range l {
				if w++; r > 0x1100 {
					w++
				}
			}
			if w > 92 && !strings.HasPrefix(l, "  --") {
				t.Errorf("종이에서 꺾일 줄(%d칸): %s", w, l)
			}
		}
	}
}

func TestPaperAloneIsEnough(t *testing.T) {
	k := build(t)
	d := t.TempDir()
	src, disk := filepath.Join(d, "가게 자료"), filepath.Join(d, "외장'디스크")
	for n, v := range map[string]string{"주문/12월.csv": "1,사과\n2,배\n", "사진/a.jpg": strings.Repeat("jpg", 9999), "빈 파일": "", "-이상한 이름": "x"} {
		p := filepath.Join(src, filepath.FromSlash(n))
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(v), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(disk, 0o755); err != nil {
		t.Fatal(err)
	}
	want := tree(t, src)
	k.run("add", src)
	k.run("keep", filepath.Join(disk, "노아"))
	if out := k.run("backup"); !strings.Contains(out, "아직 되살려 보지 않았습니다") {
		t.Errorf("백업만 했는데 그 말이 없다:\n%s", out)
	}
	if out := k.run("drill"); !strings.Contains(out, "되살려 봤음") {
		t.Errorf("%s", out)
	}
	sheet := filepath.Join(d, "종이.html")
	k.run("paper", "--out", sheet)
	page, err := os.ReadFile(sheet)
	if err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(sheet); st.Mode().Perm() != 0o600 {
		t.Error("종이 파일을 남이 볼 수 있다")
	}
	if _, err := k.try("", "paper", "--out", sheet); err == nil {
		t.Error("있던 파일을 덮었다")
	}

	// 컴퓨터가 사라졌다: 원본, 노아의 설정과 기록, 암호 파일을 모두 없앤다. 남은 것은 외장 디스크와 종이뿐이다
	if err := os.RemoveAll(src); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(k.home); err != nil {
		t.Fatal(err)
	}
	k.home = t.TempDir()
	narrow(t, string(page))
	words := text(string(page))
	line := regexp.MustCompile(`[12]줄[\s\x{a0}]+((?:[2-9a-z]{4}\s+){4}[2-9a-z])\s`)
	var pw []string
	for _, m := range line.FindAllStringSubmatch(words, -1) {
		pw = append(pw, m[1])
	}
	at := regexp.MustCompile(`폴더\s+(/[^\n]*?노아)\s`).FindStringSubmatch(words)
	if len(pw) != 2 || at == nil {
		t.Fatalf("종이에서 값을 읽지 못했다: %v %v", pw, at)
	}

	t.Run("종이를 보고 치면 되살아난다", func(t *testing.T) {
		into := filepath.Join(t.TempDir(), "새 폴더")
		out, err := k.try(at[1]+"\n"+pw[0]+"\n"+pw[1]+"\n", "rescue", "--into", into)
		if err != nil || !strings.Contains(out, "모두 같습니다") {
			t.Fatalf("%v\n%s", err, out)
		}
		got, _ := filepath.Glob(filepath.Join(into, "가게 자료*"))
		if len(got) != 1 {
			t.Fatalf("%v", got)
		}
		sameTree(t, want, tree(t, got[0]))
		if out, err := k.try(at[1]+"\n"+pw[0]+"\n"+pw[1]+"\n", "rescue", "--into", into); err == nil {
			t.Errorf("차 있는 폴더에 되살렸다:\n%s", out)
		}
	})
	t.Run("한 글자를 잘못 치면 어느 줄인지 말한다", func(t *testing.T) {
		b := []byte(pw[1])
		if b[0]++; b[0] > '9' && b[0] < 'a' || strings.ContainsRune("ilo{", rune(b[0])) {
			b[0] = 'x'
			if pw[1][0] == 'x' {
				b[0] = 'y'
			}
		}
		out, err := k.try(at[1]+"\n"+pw[0]+"\n"+string(b)+"\n", "rescue", "--into", filepath.Join(t.TempDir(), "n"))
		if err == nil || !strings.Contains(out, "2번째 줄") {
			t.Errorf("%v\n%s", err, out)
		}
	})
	t.Run("노아 없이 종이의 명령만으로", func(t *testing.T) {
		noah := filepath.Join(k.home, "noah")
		_ = os.Mkdir(noah, 0o755)
		b, _ := os.ReadFile(os.Getenv("DRC_TEST_KOPIA")) // 받는 줄은 인터넷이 있어야 해서 받아 둔 같은 파일로 대신한다
		_ = os.WriteFile(filepath.Join(noah, "kopia"), b, 0o755)
		cmds := ""
		for _, id := range []string{"keys", "open", "get"} {
			cmds += block(t, string(page), id) + "\n"
		}
		m := regexp.MustCompile(`get 사본번호 (~/noah/1)<`).FindStringSubmatch(string(page))
		if m == nil {
			t.Fatal("폴더를 푸는 명령이 종이에 없다")
		}
		cmds += `get "$(k snapshot list --all | grep -A1 /i_ | grep -o ' k[0-9a-f]\{32\}' | tail -1 | tr -d ' ')" ` + m[1] + "\ncp -a ~/noah/1 ~/ok\n" + block(t, string(page), "end")
		x := exec.Command("/bin/bash", "-euc", "cd ~/noah\n"+cmds)
		x.Env = []string{"HOME=" + k.home, "PATH=/usr/bin:/bin"}
		plain := ""
		for _, l := range pw {
			f := strings.Fields(l)
			plain += strings.Join(f[:4], "")
		}
		x.Stdin = strings.NewReader(plain + "\n")
		if out, err := x.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s\n%s", err, cmds, out)
		}
		sameTree(t, want, tree(t, filepath.Join(k.home, "ok")))
		if left, _ := filepath.Glob(filepath.Join(noah, "c*")); len(left) > 0 {
			t.Errorf("열쇠가 든 파일이 남았다: %v", left)
		}
	})
	t.Run("상태 폴더에 암호가 새지 않는다", func(t *testing.T) {
		k := kit{t, k.bin, t.TempDir()}
		src := filepath.Join(d, "둘째")
		_ = os.Mkdir(src, 0o755)
		_ = os.WriteFile(filepath.Join(src, "a"), []byte("a"), 0o644)
		k.run("add", src)
		k.run("keep", filepath.Join(disk, "둘째"))
		k.run("backup")
		k.run("drill")
		state := filepath.Join(k.home, ".local/share/drc")
		secret, err := os.ReadFile(filepath.Join(state, "secrets", "data.password"))
		if err != nil {
			t.Fatal(err)
		}
		_ = filepath.WalkDir(k.home, func(p string, e fs.DirEntry, err error) error {
			if err == nil && e.Type().IsRegular() && !strings.HasSuffix(p, "secrets/data.password") {
				if b, _ := os.ReadFile(p); bytes.Contains(b, secret) {
					t.Errorf("암호가 있다: %s", p)
				}
			}
			return nil
		})
	})
}

// 옛 버전이 만든 DB의 사본을 지금 버전이 되살린다. 견준 결과만 믿지 않고, 켜서 만들 때 적어 둔 답과 다시 맞춰 본다.
func TestOldDatabaseSamples(t *testing.T) {
	all, _ := filepath.Glob("../../contracts/samples/*/db/paper.txt")
	pg := os.Getenv("DRC_TEST_PG")
	if len(all) == 0 || pg == "" {
		t.Skip("DB 표본이나 PostgreSQL이 없다")
	}
	k := build(t)
	for _, p := range all {
		d := filepath.Dir(p)
		t.Run(filepath.Base(filepath.Dir(d)), func(t *testing.T) {
			repo, into := filepath.Join(t.TempDir(), "repo"), filepath.Join(t.TempDir(), "out")
			if err := os.CopyFS(repo, os.DirFS(filepath.Join(d, "repo"))); err != nil {
				t.Fatal(err)
			}
			pw, _ := os.ReadFile(p)
			out, err := k.try(repo+"\n"+string(pw), "rescue", "--into", into, "--pg", pg)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			at, _ := filepath.Glob(filepath.Join(into, "*", "data"))
			if len(at) != 1 {
				t.Fatalf("%v\n%s", at, out)
			}
			s, err := os.MkdirTemp("", "s")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(s)
			if b, err := exec.Command(filepath.Join(pg, "pg_ctl"), "-D", at[0], "-l", filepath.Join(s, "log"), "-o", "-c unix_socket_directories="+s, "-w", "start").CombinedOutput(); err != nil {
				t.Fatalf("%v %s", err, b)
			}
			defer exec.Command(filepath.Join(pg, "pg_ctl"), "-D", at[0], "-m", "immediate", "-w", "stop").Run()
			c := exec.Command(filepath.Join(pg, "psql"), "-XAtq", "-h", s, "-p", "5433", "-U", "postgres", "-d", "shop")
			c.Env = append(os.Environ(), "PGPASSWORD=sample-root")
			c.Stdin = strings.NewReader(`select count(*), sum("금액"), md5(string_agg(o::text, ',' order by id)) from "주문" o; select count(*) from dup`)
			got, err := c.CombinedOutput()
			if want, _ := os.ReadFile(filepath.Join(d, "want.txt")); err != nil || string(got) != string(want) {
				t.Fatalf("%v 되살린 것 %s, 만들 때 %s", err, got, want)
			}
		})
	}
}

// MariaDB와 MySQL의 표본(0.6부터)도 같다. 되살린 다음 알려 준 명령으로 켜서, 만들 때 적어 둔 답과 맞춰 본다.
func TestOldMySamples(t *testing.T) {
	for _, kind := range []string{"mariadb", "mysql"} {
		all, _ := filepath.Glob("../../contracts/samples/*/" + kind + "/paper.txt")
		db, tool := os.Getenv("DRC_TEST_"+strings.ToUpper(kind)), os.Getenv("DRC_TEST_XTRABACKUP")
		if len(all) == 0 || db == "" || kind == "mysql" && tool == "" {
			t.Log("NOT RUN: 표본이나 프로그램이 없다: " + kind)
			continue
		}
		k := build(t)
		for _, p := range all {
			d := filepath.Dir(p)
			t.Run(kind+"/"+filepath.Base(filepath.Dir(d)), func(t *testing.T) {
				repo, into := filepath.Join(t.TempDir(), "repo"), filepath.Join(t.TempDir(), "out")
				if err := os.CopyFS(repo, os.DirFS(filepath.Join(d, "repo"))); err != nil {
					t.Fatal(err)
				}
				pw, _ := os.ReadFile(p)
				out, err := k.try(repo+"\n"+string(pw), "rescue", "--into", into, "--"+kind, db, "--xtrabackup", tool)
				if err != nil {
					t.Fatalf("%v\n%s", err, out)
				}
				cmd := regexp.MustCompile(`(?s)DB를 켜는 명령[^\n]*\n\s*(.*?) &\n\s*(.*?) -u root -p`).FindStringSubmatch(out)
				if cmd == nil {
					t.Fatal(out)
				}
				x := exec.Command("bash", "-c", "exec "+cmd[1])
				if err := x.Start(); err != nil {
					t.Fatal(err)
				}
				defer func() { _ = x.Process.Kill(); _ = x.Wait() }()
				q := "set group_concat_max_len=1000000; select count(*), sum(`금액`), md5(group_concat(concat_ws(0x2c,id,`손님`,`금액`) order by id)) from shop.`주문`; select count(*) from shop.dup"
				var got []byte
				for range 300 {
					c := exec.Command("bash", "-c", cmd[2]+" -u root --default-character-set=utf8mb4 -BN")
					c.Stdin = strings.NewReader(q)
					if got, err = c.Output(); err == nil {
						break
					}
					time.Sleep(100 * time.Millisecond)
				}
				if want, _ := os.ReadFile(filepath.Join(d, "want.txt")); err != nil || string(got) != string(want) {
					t.Fatalf("%v 되살린 것 %s, 만들 때 %s", err, got, want)
				}
			})
		}
	}
}

// 옛 버전이 만든 사본을 지금 버전이 열고 되살린다.
func TestOldSamples(t *testing.T) {
	all, _ := filepath.Glob("../../contracts/samples/*/paper.txt")
	if len(all) == 0 {
		t.Skip("아직 표본이 없다")
	}
	k := build(t)
	for _, p := range all {
		d := filepath.Dir(p)
		t.Run(filepath.Base(d), func(t *testing.T) {
			repo, into := filepath.Join(t.TempDir(), "repo"), filepath.Join(t.TempDir(), "out")
			if err := os.CopyFS(repo, os.DirFS(filepath.Join(d, "repo"))); err != nil {
				t.Fatal(err)
			}
			pw, _ := os.ReadFile(p)
			out, err := k.try(repo+"\n"+string(pw), "rescue", "--into", into)
			if err != nil || !strings.Contains(out, "모두 같습니다") {
				t.Fatalf("%v\n%s", err, out)
			}
			at, _ := filepath.Glob(filepath.Join(into, "표본 자료*"))
			if len(at) != 1 {
				t.Fatalf("%v", at)
			}
			want, _ := os.ReadFile(filepath.Join(d, "want.txt"))
			got := tree(t, at[0])
			n := 0
			for _, l := range strings.Split(strings.TrimSpace(string(want)), "\n") {
				h, name, _ := strings.Cut(l, "  ")
				if n++; got[name] != h {
					t.Errorf("다르다: %s", name)
				}
			}
			if n < 5 {
				t.Errorf("표본이 비었다: %d", n)
			}
		})
	}
}
