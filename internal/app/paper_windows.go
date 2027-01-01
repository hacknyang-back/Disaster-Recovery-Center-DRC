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
<li>특정 시점을 고르려면 먼저 <code>.\drc.exe rescue --list</code>를 실행하세요. <code>rescue --snapshot 번호 --into 새폴더</code>로 그 사본만 복원합니다. 번호를 지정하지 않으면 노아가 가장 새 사본을 새 폴더에 되살리고, 백업할 때 적어 둔 기록과 하나씩 견줘 결과를 말합니다. 원래 자리로 옮기는 일은 사람이 합니다.</li></ol></section>

<section><h2>4. 노아 없이 되살리기 (Windows 64비트)</h2>
<p class="small">노아가 없어져도 엔진(Kopia)만으로 꺼낼 수 있습니다. 시작 메뉴에서 PowerShell을 열어 칩니다. 여기서는 노아가 하던 이름 확인과 비교를 하지 않습니다. 아래 두 덩어리를 차례로 실행하세요. 같은 창에서 각 묶음을 마지막 닫는 괄호까지 한 번에 붙여 넣으세요. 앞의 것이 안 되면 다음으로 넘어가지 마세요.</p>
<pre># 엔진을 받아 바뀌지 않았는지 확인합니다. "성공"이 나와야 합니다
. {
  $ErrorActionPreference = 'Stop'
  $k = $null
  $work = Join-Path $HOME ('noah-' + [guid]::NewGuid().ToString('N'))
  New-Item -ItemType Directory $work | Out-Null
  Set-Location -LiteralPath $work
  Invoke-WebRequest -UseBasicParsing {{.P.Engine.URL | ps}} -OutFile kopia.zip
  if ((Get-FileHash kopia.zip -Algorithm SHA256).Hash -ne '{{.P.Engine.Archive}}') { throw '받은 파일이 다릅니다' }
  Expand-Archive -LiteralPath kopia.zip -DestinationPath x
  $files = @(Get-ChildItem x -Recurse -File -Filter kopia.exe)
  if ($files.Count -ne 1 -or (Get-FileHash -LiteralPath $files[0].FullName -Algorithm SHA256).Hash -ne '{{.P.Engine.SHA256}}') { throw '엔진을 확인하지 못했습니다' }
  $k = $files[0].FullName
  '성공. 작업 폴더는 ' + $work
}

# 별도 PowerShell 창을 닫지 말고 같은 창에서 이어서 실행합니다. 실패하면 새 창에서 처음부터 다시 시작합니다.
. {
$ErrorActionPreference = 'Stop'
if (!$k -or (Get-FileHash -LiteralPath $k -Algorithm SHA256).Hash -ne '{{.P.Engine.SHA256}}') { throw '엔진을 확인하지 못했습니다' }
$cfg = Join-Path $PWD 'connection.json'
$dest = Join-Path $PWD 'restored'
if ((Test-Path -LiteralPath $cfg) -or (Test-Path -LiteralPath $dest)) { throw '이미 사용한 폴더입니다' }
$flags = @("--config-file=$cfg", "--log-dir=$PWD", '--no-use-credential-manager', '--no-persist-credentials', '--disable-file-logging', '--disable-content-log', '--no-progress')
try {
  $s = Read-Host '자료 암호 32글자' -AsSecureString
  $env:KOPIA_PASSWORD = (New-Object Net.NetworkCredential '', $s).Password
{{if eq .P.Store.Kind "folder"}}  & $k @flags repository connect filesystem --override-hostname=drc --override-username=drc --readonly --no-check-for-updates --cache-directory "$PWD\cache" --path {{.P.Store.Path | ps}} | Out-Null
{{else}}  $access = Read-Host '열쇠 이름' -AsSecureString
  $env:AWS_ACCESS_KEY_ID = (New-Object Net.NetworkCredential '', $access).Password
  $secret = Read-Host '열쇠 비밀값' -AsSecureString
  $env:AWS_SECRET_ACCESS_KEY = (New-Object Net.NetworkCredential '', $secret).Password
  & $k @flags repository connect s3 --override-hostname=drc --override-username=drc --readonly --no-check-for-updates --cache-directory "$PWD\cache" --endpoint {{.P.Store.Endpoint | ps}} --bucket {{.P.Store.Bucket | ps}} {{if .P.Store.Prefix}}--prefix {{.P.Store.Prefix | ps}}{{end}}{{if .P.Store.Region}} --region {{.P.Store.Region | ps}}{{end}}{{if .P.Store.Insecure}} --disable-tls{{end}} | Out-Null
{{end}}  if ($LASTEXITCODE -ne 0) { throw '저장소 연결 실패' }
  $list = & $k @flags snapshot list --all --show-identical --max-results=0 --json
  if ($LASTEXITCODE -ne 0) { throw '목록을 열 수 없습니다' }
  $folders = @((($list -join ' ') | ConvertFrom-Json) | Where-Object { ($_.tags.'tag:kind' -eq 'folder' -or $_.tags.kind -eq 'folder') -and !$_.incomplete })
  if (!$folders.Count) { throw '폴더 사본을 찾을 수 없습니다' }
  $folders | Sort-Object startTime | Select-Object startTime, @{n='항목';e={$_.source.path}}, id | Format-List
  $id = Read-Host '원하는 항목과 시각의 id를 붙여 넣으세요'
  if ($id -notmatch '^[a-f0-9]{8,64}$' -or $folders.id -cnotcontains $id) { throw '목록의 번호만 넣으세요' }
  if (Test-Path -LiteralPath $dest) { throw '이미 사용한 복원 위치입니다' }
  & $k @flags snapshot restore --no-overwrite-files --no-overwrite-directories --no-overwrite-symlinks --no-ignore-permission-errors $id $dest | Out-Null
  if ($LASTEXITCODE -ne 0) { throw '복원이 끝나지 않았습니다' }
  '복원 위치 ' + $dest
  '새 폴더에 꺼냈습니다. 원본과 내용 및 권한이 같은지는 따로 확인하세요.'
} finally {
  Remove-Item Env:KOPIA_PASSWORD, Env:AWS_ACCESS_KEY_ID, Env:AWS_SECRET_ACCESS_KEY -ErrorAction SilentlyContinue
  Remove-Variable s, access, secret -ErrorAction SilentlyContinue
}
}</pre><p>작업 후 전용 창을 닫으세요. 이 폴더에는 접속 설정과 임시 자료, 복원한 자료가 남습니다. 다른 사람과 공유하지 마세요.</p></section>

`
