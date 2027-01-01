package app

import (
	"encoding/base64"
	"errors"
	"html/template"
	"strings"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/paper"
)

// 공통의 종이에서 3번(노아로)과 4번(노아 없이)은 리눅스의 명령이다. 그대로 인쇄하면 정작 필요한 날에 아무것도 되지 않는다. 그 두 칸만 바꿔 끼운다.
const (
	from3 = "<section><h2>3. 노아로 되살리기"
	from5 = "<section><h2>5. 연락할 사람"
)

var paperWindows = template.Must(template.Must(paperPage.Clone()).New("windows").Funcs(template.FuncMap{
	// PowerShell은 둥근 따옴표도 따옴표로 읽는다. 폴더 이름 속의 따옴표가 명령을 끊지 못하게 모두 두 번 적는다
	"ps": func(s string) string {
		for _, q := range []string{"'", "‘", "’", "‚", "‛"} {
			s = strings.ReplaceAll(s, q, q+q)
		}
		return "'" + s + "'"
	},
}).Parse(forWindows(paperHTML)))

func forWindows(page string) string {
	head, rest, ok := strings.Cut(page, from3)
	_, tail, ok2 := strings.Cut(rest, from5)
	if !ok || !ok2 { // 공통의 종이가 바뀌었다. 리눅스의 명령이 든 종이를 내주지 않는다
		panic(errors.New("복구 종이의 틀이 바뀌었습니다"))
	}
	return head + sheet34 + from5 + tail
}

// MakePaperWindows 는 공통의 종이와 같은 값으로, Windows에서 칠 수 있는 명령을 적은 종이를 만든다.
func (a *App) MakePaperWindows() (string, string, error) {
	_, p, err := a.MakePaper("")
	if err != nil {
		return "", "", err
	}
	code, err := encode(p)
	if err != nil {
		return "", "", err
	}
	var b strings.Builder
	err = paperWindows.Execute(&b, map[string]any{"P": p, "Lines": paper.Lines(p.Password), "QR": template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(code.PNG())), "Version": Version})
	return b.String(), p.ID, err
}

const sheet34 = `<section><h2>3. 노아로 되살리기</h2>
<ol><li>새 컴퓨터(Windows 64비트)에서 <code>https://github.com/hacknyang-back/Disaster-Recovery-Center-DRC/releases</code> 의 <code>noah-…-windows-amd64.zip</code>을 받아 풉니다. 설치하지 않아도 됩니다. (이 종이는 {{.Version}}으로 만들었습니다)</li>
<li>푼 폴더의 빈 곳을 Shift를 누른 채 오른쪽 단추로 눌러 PowerShell을 열고 <code>.\drc.exe rescue --into C:\되살린자료</code> 를 칩니다. 아직 없는 폴더 이름이어야 합니다. 묻는 대로 이 종이의 값을 넣습니다. QR을 휴대폰으로 읽어 나온 글을 파일로 옮겼으면 <code>--paper 그_파일</code>을 붙입니다.</li>
<li>노아가 가장 새 사본을 새 폴더에 되살리고, 백업할 때 적어 둔 기록과 하나씩 견줘 결과를 말합니다. 원래 자리로 옮기는 일은 사람이 합니다.</li></ol></section>

<section><h2>4. 노아 없이 되살리기 (Windows 64비트)</h2>
<p class="small">노아가 없어져도 엔진(Kopia)만으로 꺼낼 수 있습니다. 시작 메뉴에서 PowerShell을 열어 칩니다. 여기서는 노아가 하던 이름 확인과 비교를 하지 않습니다. 빈 줄로 나뉜 덩어리마다 한 번에 칩니다. 앞의 것이 안 되면 다음으로 넘어가지 마세요.</p>
<pre># 엔진을 받아 바뀌지 않았는지 확인합니다. "성공"이 나와야 합니다
New-Item -ItemType Directory "$HOME\noah" -ErrorAction Stop | Out-Null; Set-Location "$HOME\noah"
Invoke-WebRequest -UseBasicParsing {{.P.Engine.URL | ps}} -OutFile kopia.zip
if ((Get-FileHash kopia.zip -Algorithm SHA256).Hash -eq '{{.P.Engine.Archive}}') { '성공'; Expand-Archive kopia.zip x; $k = (Get-ChildItem x -Recurse -Filter kopia.exe).FullName } else { '받은 파일이 다릅니다. 멈추세요' }

# 암호는 화면에 보이지 않게 넣습니다
$s = Read-Host '자료 암호 32글자' -AsSecureString
$env:KOPIA_PASSWORD = (New-Object Net.NetworkCredential '', $s).Password
{{if eq .P.Store.Kind "folder"}}& $k --config-file "$HOME\noah\c" repository connect filesystem --readonly --no-persist-credentials --path {{.P.Store.Path | ps}}
{{else}}$k = Read-Host '열쇠 이름' -AsSecureString; $env:AWS_ACCESS_KEY_ID = (New-Object Net.NetworkCredential '', $k).Password; $v = Read-Host '열쇠 비밀값' -AsSecureString; $env:AWS_SECRET_ACCESS_KEY = (New-Object Net.NetworkCredential '', $v).Password
& $k --config-file "$HOME\noah\c" repository connect s3 --readonly --no-persist-credentials --endpoint {{.P.Store.Endpoint | ps}} --bucket {{.P.Store.Bucket | ps}} --prefix {{.P.Store.Prefix | ps}}{{if .P.Store.Region}} --region {{.P.Store.Region | ps}}{{end}}{{if .P.Store.Insecure}} --disable-tls{{end}}
{{end}}
# 사본 목록을 보고 되살릴 것의 번호(k로 시작)를 새 폴더에 풉니다. 위의 "들어 있는 것" 번호로 찾습니다
& $k --config-file "$HOME\noah\c" snapshot list --all
& $k --config-file "$HOME\noah\c" snapshot restore --no-overwrite-files --no-overwrite-directories --no-overwrite-symlinks 번호 "$HOME\noah\restored"

# 끝나면 이 컴퓨터에 남은 열쇠를 지웁니다
Remove-Item Env:KOPIA_PASSWORD, Env:AWS_ACCESS_KEY_ID, Env:AWS_SECRET_ACCESS_KEY -ErrorAction SilentlyContinue; Remove-Item "$HOME\noah\c*"</pre></section>

`
