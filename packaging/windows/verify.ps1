# From the project root on an isolated Windows test machine.
# See docs/windows/TO_VERIFY.md for the dependencies and C7 runner.
$ErrorActionPreference = 'Stop'
$work = Join-Path (Get-Location).Path 'build'
New-Item -ItemType Directory -Force -Path $work | Out-Null
go vet ./...
if ($LASTEXITCODE) { throw 'go vet' }
go vet -tags noahmeasure ./internal/app
if ($LASTEXITCODE) { throw 'go vet noahmeasure' }
$skip = go run ./packaging/windows/report -skip
if ($LASTEXITCODE -or !$skip) { throw 'skip list' }
# Windows PowerShell redirects native output as UTF-16. Keep the raw UTF-8 stream.
$argList = @('test','-count=1','-timeout','75m','-skip',('"' + $skip + '"'),'-json','./...')
$go = (Get-Command go.exe -CommandType Application | Select-Object -First 1).Source
$process = Start-Process -FilePath $go -ArgumentList $argList -WindowStyle Hidden -Wait -PassThru `
    -RedirectStandardOutput "$work\release05-suite.json" -RedirectStandardError "$work\release05-suite.err"
go run ./packaging/windows/report build/release05-suite.json
if ($LASTEXITCODE -or $process.ExitCode) { throw 'Windows regression' }
