package main

import (
	"archive/zip"
	"fmt"
	"html"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/packaging/windows/answer"
)

func unzip(from, to string) {
	z, err := zip.OpenReader(from)
	need(err)
	defer z.Close()
	for _, f := range z.File {
		p := filepath.Join(to, filepath.FromSlash(f.Name))
		if !filepath.IsLocal(f.Name) {
			need(fmt.Errorf("이상한 이름: %s", f.Name))
		}
		need(os.MkdirAll(filepath.Dir(p), 0o755))
		r, err := f.Open()
		need(err)
		w, err := os.Create(p)
		need(err)
		_, err = io.Copy(w, r)
		need(err)
		need(w.Close())
		_ = r.Close()
	}
}

// elsewhere 는 노아를 설치한 적이 없는 다른 PC다. 가진 것은 외장 디스크(사본)와 종이뿐이다. 종이에서 읽은 글자만 쓴다.
func elsewhere(zipFile, from string) {
	page, err := os.ReadFile(filepath.Join(from, "paper.html"))
	need(err)
	key, err := answer.Load(filepath.Join(from, "key.json"))
	need(err)
	words := html.UnescapeString(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(string(page), " "))
	var pw []string
	for _, m := range regexp.MustCompile(`[12]줄[\s\x{a0}]+((?:[2-9a-z]{4}\s+){4}[2-9a-z])\s`).FindAllStringSubmatch(words, -1) {
		pw = append(pw, m[1])
	}
	if len(pw) != 2 || !strings.Contains(words, `U:\노아`) {
		need(fmt.Errorf("종이에서 값을 읽지 못했다: 암호 %d줄", len(pw)))
	}
	store, err := filepath.Abs(from)
	need(err)
	disk := filepath.Join(store, "disk")
	need(os.MkdirAll(disk, 0o755))
	need(os.Rename(filepath.Join(store, "store"), filepath.Join(disk, "노아")))
	must("subst", "U:", disk) // 종이에 적힌 자리(U:\노아)에 외장 디스크를 꽂은 것과 같다

	part("종이를 보고 drc rescue", func() {
		d, err := os.MkdirTemp("", "rescue")
		need(err)
		unzip(zipFile, d)
		exe, _ := filepath.Glob(filepath.Join(d, "*", "drc.exe"))
		if len(exe) != 1 {
			need(fmt.Errorf("%v", exe))
		}
		into := `C:\되살린자료`
		x := exec.Command(exe[0], "rescue", "--into", into)
		x.Stdin = strings.NewReader(`U:\노아` + "\n" + pw[0] + "\n" + pw[1] + "\n")
		b, err := x.CombinedOutput()
		fmt.Printf("  %s\n", strings.ReplaceAll(string(b), "\n", "\n  "))
		got, _ := filepath.Glob(filepath.Join(into, "사무실 문서*"))
		if check(len(got) == 1, "종이의 값만으로 되살아난다", err, got) {
			g := key.Mark(got[0])
			fmt.Println("  채점:", g)
			check(g.Perfect(), "다른 PC에서 되살린 것이 정답지와 모두 같다", g)
		}
	})

	part("노아 없이 종이의 명령만으로", func() {
		_, cmds, ok := strings.Cut(words, "# 엔진을 받아")
		cmds, _, ok2 := strings.Cut(cmds, "Remove-Item \"$HOME\\noah\\c*\"")
		if !ok || !ok2 {
			need(fmt.Errorf("종이에 명령이 없다"))
		}
		plain := ""
		for _, l := range pw {
			f := strings.Fields(l)
			plain += strings.Join(f[:4], "")
		}
		pick := `(& $k --config-file "$HOME\noah\c" snapshot list --all --json | ConvertFrom-Json | Where-Object { $_.stats.fileCount -gt 50 } | Sort-Object startTime | Select-Object -Last 1).rootEntry.obj`
		if !strings.Contains(cmds, "no-overwrite-symlinks 번호") {
			need(fmt.Errorf("종이의 명령이 바뀌었다"))
		}
		cmds = strings.Replace(cmds, "no-overwrite-symlinks 번호", "no-overwrite-symlinks $id", 1)
		cmds = strings.Replace(cmds, "# 사본 목록", "$id = "+pick+"\n\"고른 번호: $id\"\n# 사본 목록", 1)
		script := filepath.Join(os.TempDir(), "paper.ps1") // 사람이 읽고 치는 것을 대신한다: 암호를 묻는 말에 종이의 글자로 답한다
		need(os.WriteFile(script, []byte("\ufefffunction Read-Host { param([Parameter(Position=0)]$p, [switch]$AsSecureString) ConvertTo-SecureString $env:PAPER -AsPlainText -Force }\n# 엔진을 받아"+cmds+"\n"), 0o600))
		x := exec.Command("powershell", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", script)
		x.Env = append(os.Environ(), "PAPER="+plain)
		b, err := x.CombinedOutput()
		said := string(b)
		fmt.Printf("  %.3000s\n", strings.ReplaceAll(said, "\n", "\n  "))
		check(strings.Contains(said, "성공"), "종이의 체크섬으로 엔진을 확인했다", err)
		home, _ := os.UserHomeDir()
		g := key.Mark(filepath.Join(home, "noah", "restored"))
		fmt.Println("  채점:", g)
		check(g.Perfect(), "노아 없이 되살린 것도 정답지와 모두 같다", g)
	})
}
