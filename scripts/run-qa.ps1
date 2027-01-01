[CmdletBinding()]
param(
    [switch]$Fast,
    [switch]$Full,
    [switch]$Fuzz,
    [switch]$BlackBox,
    [int]$FuzzSeconds = 5,
    [string]$ExePath = "dist\Kit-chan.exe"
)

$ErrorActionPreference = 'Stop'
$repo = Split-Path -Parent $PSScriptRoot
Set-Location $repo

if (-not ($Fast -or $Full -or $Fuzz -or $BlackBox)) {
    $Fast = $true
}

$bgRun = if ($env:KITCHAN_BG_RUN) { $env:KITCHAN_BG_RUN } else { (Get-Command bg-run.cmd -ErrorAction SilentlyContinue).Source }
$useBg = [bool]($bgRun -and (Test-Path -LiteralPath $bgRun))

function Invoke-Step {
    param([string]$Title, [scriptblock]$Body)
    Write-Host "`n=== $Title ===" -ForegroundColor Cyan
    $sw = [System.Diagnostics.Stopwatch]::StartNew()
    & $Body
    if ($LASTEXITCODE -ne 0) {
        throw "Step failed ($LASTEXITCODE): $Title"
    }
    $sw.Stop()
    Write-Host ("PASS: {0} ({1:N1}s)" -f $Title, $sw.Elapsed.TotalSeconds) -ForegroundColor Green
}

if ($Fast -or $Full) {
    Invoke-Step "Tier 2 · NTFS, Encoding, Zip-Bomb, Prompt-Injection & Fuzz Seeds" {
        go test -count=1 -run "TestWindowsFSEdgeCases|TestAdversarialPromptInjection|FuzzXLSXReader|FuzzTextDecodeCP1251|FuzzOpenFileNameMulti|FuzzRecentLnk|FuzzReplyCopyExtract|FuzzFolderGrantClassify" ./cmd/kit-chan
    }
    Invoke-Step "Tier 3 · Declarative QA Scenarios (Fault-Injection Mock SSE + -race)" {
        go test -race -count=1 -run "TestQAScenarios" ./cmd/kit-chan
    }
}

if ($Full) {
    Invoke-Step "Tier 1 · go vet + Full Test Suite (-race, -p 4)" {
        if ($useBg) {
            & $bgRun -- go vet -p 4 ./...
            if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
            & $bgRun -- go test -race -p 4 -count=1 ./...
        } else {
            go vet -p 4 ./...
            if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
            go test -race -p 4 -count=1 ./...
        }
    }
    Invoke-Step "Tier 4 · Native Windows E2E (Recycle, Explorer, Recent LNK, Vision)" {
        go test -tags e2e -count=1 -run "TestNative" ./cmd/kit-chan
        if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
        $env:KITCHAN_NATIVE_TEST = "1"
        try {
            go test -count=1 -run "TestNativeVisionFlow" ./cmd/kit-chan
        } finally {
            Remove-Item Env:KITCHAN_NATIVE_TEST -ErrorAction SilentlyContinue
        }
    }
}

if ($Fuzz) {
    $fuzzers = @(
        "FuzzXLSXReader",
        "FuzzTextDecodeCP1251",
        "FuzzOpenFileNameMulti",
        "FuzzRecentLnk",
        "FuzzReplyCopyExtract",
        "FuzzFolderGrantClassify"
    )
    foreach ($fz in $fuzzers) {
        Invoke-Step "Tier 2 Fuzz · $fz (${FuzzSeconds}s)" {
            go test -run="^$" -fuzz="^${fz}$" -fuzztime="${FuzzSeconds}s" ./cmd/kit-chan
        }
    }
}

if ($Fast -or $Full -or $BlackBox) {
    Invoke-Step "Tier 4 · Black-Box Release EXE + PrintWindow Pixel Oracle + Host Integrity Guard" {
        go run ./tools/qa -exe $ExePath -out "qa-artifacts" -soak 10
    }
}

Write-Host "`nALL REQUESTED QA TIERS PASSED (Host Integrity: CLEAN)" -ForegroundColor Green
