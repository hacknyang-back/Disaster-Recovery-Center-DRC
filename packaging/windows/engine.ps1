# 엔진(Kopia)을 공식 배포본에서 받아, 정해 둔 SHA-256과 같을 때만 푼다. 다르면 멈춘다.
param([Parameter(Mandatory)][string]$Into)
$ErrorActionPreference = 'Stop'
$pin = (Get-Content -Raw -Encoding utf8 "$PSScriptRoot\..\..\third_party\engine.json" | ConvertFrom-Json).'windows/amd64'
New-Item -ItemType Directory -Force $Into | Out-Null
$zip = Join-Path $Into 'kopia.zip'
[Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12
$ProgressPreference = 'SilentlyContinue'
Invoke-WebRequest -UseBasicParsing $pin.url -OutFile $zip
if ((Get-FileHash $zip -Algorithm SHA256).Hash -ne $pin.archive_sha256) { throw '받은 압축 파일의 SHA-256이 다릅니다' }
Expand-Archive -Force $zip (Join-Path $Into 'x')
$exe = Join-Path $Into 'kopia.exe'
Copy-Item -Force (Join-Path $Into "x\$($pin.member)") $exe
Copy-Item -Force (Join-Path $Into "x\$(Split-Path $pin.member)\LICENSE") (Join-Path $Into 'KOPIA-LICENSE.txt')
if ((Get-FileHash $exe -Algorithm SHA256).Hash -ne $pin.sha256) { throw '엔진의 SHA-256이 다릅니다' }
if ($env:GITHUB_ENV) { "DRC_TEST_KOPIA=$exe" | Out-File -Append -Encoding utf8 $env:GITHUB_ENV }
Write-Output "엔진 확인됨: $($pin.sha256)"
