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
		// 이 정답지는 일부러 빠진 7개를 포함한다. 임의의 실패도, 전체 성공도 거절한다.
		// 명령 출력에는 시험 종이 내용이 들어갈 수 있어 진단 문구만 검사한다.
		result, err := x.CombinedOutput()
		text := string(result)
		partial := err != nil && x.ProcessState != nil && x.ProcessState.ExitCode() == 1 &&
			strings.Contains(text, "[확인 필요] 사무실 문서") && strings.Contains(text, "개는 비교하지 못했습니다") &&
			strings.Contains(text, "개는 백업할 때의 기록과 같다고 말할 수 없습니다") && !strings.Contains(text, "되살리지 못했습니다")
		check(partial, "누락된 합성 자료를 전체 성공으로 표시하지 않고 비교 제한을 알린다")
		got, _ := filepath.Glob(filepath.Join(into, "사무실 문서*"))
		if check(len(got) == 1, "종이의 값만으로 새 폴더 하나에 되살아난다") {
			g := key.Mark(got[0])
			fmt.Println("  채점:", g)
			check(g.Perfect(), "다른 PC에서 되살린 것이 정답지와 모두 같다", g)
		}
	})

	part("노아 없이 종이의 명령만으로", func() {
		_, rest, ok := strings.Cut(string(page), "<pre># 엔진을 받아")
		cmds, _, ok2 := strings.Cut(rest, "</pre>")
		cmds = html.UnescapeString(cmds)
		if !ok || !ok2 || !strings.Contains(cmds, "--no-overwrite-symlinks") || !strings.Contains(cmds, "--no-use-credential-manager") {
			need(fmt.Errorf("종이에 명령이 없다"))
		}
		plain := ""
		for _, l := range pw {
			f := strings.Fields(l)
			plain += strings.Join(f[:4], "")
		}
		dir, err := os.MkdirTemp("", "paper-")
		need(err)
		defer os.RemoveAll(dir)
		script := filepath.Join(dir, "paper.ps1")
		const reply = `[Console]::OutputEncoding = [Text.UTF8Encoding]::new($false)
function Read-Host {
 param([Parameter(Position=0)]$p,[switch]$AsSecureString)
 if($AsSecureString){return ConvertTo-SecureString ([Console]::In.ReadLine()) -AsPlainText -Force}
 return ($folders | Where-Object { $_.stats.fileCount -gt 50 } | Sort-Object startTime | Select-Object -Last 1).id
}
# 엔진을 받아`
		need(os.WriteFile(script, []byte("\ufeff"+reply+cmds+"\n"), 0600))
		x := powershell("-ExecutionPolicy", "Bypass", "-File", script)
		x.Stdin = strings.NewReader(plain + "\n")
		b, err := x.CombinedOutput()
		said := string(b)
		check(err == nil && strings.Contains(said, "성공"), "종이의 체크섬으로 엔진을 확인했다", err)
		home, _ := os.UserHomeDir()
		match := regexp.MustCompile(`(?m)^성공\. 작업 폴더는 (.+?)[\r]?$`).FindStringSubmatch(said)
		if len(match) != 2 || filepath.Dir(match[1]) != home || !regexp.MustCompile(`^noah-[0-9a-f]{32}$`).MatchString(filepath.Base(match[1])) {
			need(fmt.Errorf("전용 작업 폴더를 찾지 못했습니다"))
		}
		g := key.Mark(filepath.Join(match[1], "restored"))
		fmt.Println("  채점:", g)
		check(g.Perfect(), "노아 없이 되살린 것도 정답지와 모두 같다", g)
	})
}
