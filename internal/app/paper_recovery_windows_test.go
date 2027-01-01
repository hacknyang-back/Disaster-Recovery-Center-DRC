package app

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/paper"
	"html"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"
)

// 인쇄 화면의 실제 명령을 실행한다. 전용 합성 종이의 입력만 자동으로 답하고
// 이미 검증된 시험용 엔진을 제공한다. stdout/stderr와 비밀은 기록하지 않는다.
func checkPaperKopia(t *testing.T, printed string, sheet paper.Paper, bin, id string, want []byte) {
	host, _, err := net.SplitHostPort(sheet.Store.Endpoint)
	if err != nil || host != "127.0.0.1" || sheet.Store.Bucket != "noah-test" || sheet.Store.Prefix != "noah/test/" {
		t.Fatal("not local fixture")
	}
	_, tail, ok := strings.Cut(printed, "# 별도 PowerShell")
	commands, _, end := strings.Cut(tail, "</pre>")
	if !ok || !end {
		t.Fatal("missing recovery instructions")
	}
	where := t.TempDir()
	exe := filepath.Join(where, "kopia.exe")
	must(t, copyFile(bin, exe))
	// 질문에 대한 응답과 선택한 과거 사본의 번호는 익명 파이프로만 받는다.
	script := "$k = Join-Path $PWD 'kopia.exe'\nfunction Read-Host([string]$Prompt, [switch]$AsSecureString) {\n $answer = [Console]::In.ReadLine()\n if ($AsSecureString) {return (ConvertTo-SecureString $answer -AsPlainText -Force)}\n return $answer\n}\n# 별도 PowerShell"
	script += html.UnescapeString(commands)
	// 오류 본문에는 경로와 접속 정보가 들어갈 수 있어 중복 거부만 종료 번호로 구분한다.
	script = "trap { if ($_.Exception.Message -eq '이미 사용한 폴더입니다') { exit 23 }; if ($_.Exception.Message -eq '엔진을 확인하지 못했습니다') { exit 24 }; exit 1 }\n" + script
	invoke := func() int {
		var wide bytes.Buffer
		must(t, binary.Write(&wide, binary.LittleEndian, utf16.Encode([]rune(script))))
		c := exec.CommandContext(t.Context(), "powershell.exe", "-NoProfile", "-NonInteractive", "-EncodedCommand", base64.StdEncoding.EncodeToString(wide.Bytes()))
		c.Dir = where
		c.Env = []string{"Path=" + filepath.Join(os.Getenv("SystemRoot"), "System32"), "PATHEXT=.COM;.EXE;.BAT;.CMD", "SystemRoot=" + os.Getenv("SystemRoot"), "WINDIR=" + os.Getenv("WINDIR"), "USERPROFILE=" + where, "HOME=" + where, "LOCALAPPDATA=" + where, "APPDATA=" + where, "TEMP=" + where, "TMP=" + where, "KOPIA_CHECK_FOR_UPDATES=false"}
		c.Stdin = strings.NewReader(strings.Join([]string{sheet.Password, sheet.AccessKey, sheet.SecretKey, id, ""}, "\n"))
		b, e := c.CombinedOutput()
		for _, v := range []string{sheet.Password, sheet.AccessKey, sheet.SecretKey} {
			if v == "" || bytes.Contains(b, []byte(v)) {
				t.Fatal("secret in command output")
			}
		}
		if e != nil {
			if c.ProcessState == nil {
				t.Fatal("PowerShell unavailable")
			}
			return c.ProcessState.ExitCode()
		}
		return 0
	}
	must(t, os.Rename(exe, exe+".saved"))
	must(t, os.WriteFile(exe, []byte("synthetic"), 0600))
	if invoke() != 24 {
		t.Fatal("wrong engine not rejected before opening")
	}
	must(t, os.Remove(exe))
	must(t, os.Rename(exe+".saved", exe))
	if n := invoke(); n != 0 {
		t.Fatal("Kopia only recovery failed", n)
	}
	path := filepath.Join(where, "restored", "처음.bin")
	read := func() {
		got, e := os.ReadFile(path)
		if e != nil || sha256.Sum256(got) != sha256.Sum256(want) {
			t.Fatal("independent SHA-256")
		}
	}
	read()
	if invoke() != 23 {
		t.Fatal("Kopia duplicate accepted")
	}
	read()
}

func TestRecoveryPaperCommandIsolation(t *testing.T) {
	if strings.Count(sheet34, "{{.P.Engine.SHA256}}") < 2 || !strings.Contains(sheet34, "[guid]::NewGuid()") {
		t.Error("새 작업 경로와 실행 직전 엔진 대조 누락")
	}
	if strings.Contains(sheet34, "$k = Read-Host") {
		t.Error("읽기 열쇠가 Kopia 실행 경로를 덮어씀")
	}
	if strings.Contains(sheet34, "c*\"") {
		t.Error("다른 파일까지 정리할 수 있는 와일드카드")
	}
	for _, flag := range []string{"--no-use-credential-manager", "--no-persist-credentials", "--disable-file-logging", "--disable-content-log", "--readonly", "--no-overwrite-files", "--no-overwrite-directories", "--no-overwrite-symlinks"} {
		if !strings.Contains(sheet34, flag) {
			t.Error("복구 명령 옵션 누락", flag)
		}
	}
}
