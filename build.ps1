param(
    [ValidatePattern('^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$')]
    [string]$Version = "1.5.1",
    [ValidatePattern('^[\w.-]+/[\w.-]+$')]
    [string]$UpdateRepo = "RyukoMatoiFan/kit-chan",
    [string]$UpdatePubKey = "",
    [switch]$SkipTests,
    [switch]$Release,
    [switch]$AllowDirty,
    [string]$SigningKeyPath,
    [Alias("AuthenticodeCert")]
    [string]$SignThumbprint,
    [ValidateNotNullOrEmpty()]
    [string]$OutDir = "dist"
)

$ErrorActionPreference = "Stop"
$oldCGO = $env:CGO_ENABLED
Push-Location $PSScriptRoot
try {
    if ($Release -and [string]::IsNullOrWhiteSpace($UpdatePubKey)) {
        throw "Release requires -UpdatePubKey"
    }
    if ($UpdatePubKey) {
        if ($UpdatePubKey -cnotmatch '^[a-fA-F0-9]{64}$' -and
            ($UpdatePubKey -cnotmatch '^[a-zA-Z0-9+/]{43}=?$' -or
             [Convert]::FromBase64String($UpdatePubKey.TrimEnd('=') + '=').Length -ne 32)) {
            throw "Invalid Ed25519 public key"
        }
    }
    if ($Release -and !$AllowDirty) {
        $dirty = git status --porcelain
        if ($LASTEXITCODE -ne 0 -or $dirty) { throw "Release requires a clean working tree or -AllowDirty" }
    }
    foreach ($part in $Version.Split('.')) { if ([int]$part -gt 65535) { throw "Invalid Windows version" } }
    go run ./tools/mkres -version $Version
    if ($LASTEXITCODE -ne 0) { throw "Resource generation failed" }
    go vet ./...
    if ($LASTEXITCODE -ne 0) { throw "go vet failed" }
    if (!$SkipTests) {
        go test -race -count=1 -timeout 30m ./...
        if ($LASTEXITCODE -ne 0) { throw "Tests failed" }
    }
    $outDirPath = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($OutDir)
    [IO.Directory]::CreateDirectory($outDirPath) | Out-Null
    $outExe = Join-Path $outDirPath "Kit-chan.exe"
    foreach ($name in 'manifest.sig','manifest.json','SHA256SUMS.txt') {
        $file = Join-Path $outDirPath $name
        if (Test-Path -LiteralPath $file -PathType Leaf) { Remove-Item -LiteralPath $file }
    }
    # Intentionally omit -s (keep Go symbol table) so AV heuristics do not flag
    # an unsigned stripped Go PE as a loader/packer.
    $ldflags = "-H=windowsgui -X main.appVersion=v$Version -X main.updateRepo=$UpdateRepo"
    if ($UpdatePubKey) { $ldflags += " -X main.updatePubKey=$UpdatePubKey" }
    $env:CGO_ENABLED = "0"
    go build -trimpath -ldflags $ldflags -o $outExe ./cmd/kit-chan
    if ($LASTEXITCODE -ne 0) { throw "Build failed" }
    if ($SignThumbprint) {
        signtool sign /sha1 $SignThumbprint /fd SHA256 $outExe
        if ($LASTEXITCODE -ne 0) { throw "Authenticode signing failed" }
    }
    $hash = (Get-FileHash -Algorithm SHA256 -LiteralPath $outExe).Hash.ToLowerInvariant()
    "$hash  Kit-chan.exe" | Set-Content -Encoding ascii -LiteralPath "$outDirPath\SHA256SUMS.txt"
    if ($Release) {
        $manifest = [ordered]@{version="v$Version"; sha256=$hash; file_name="Kit-chan.exe"}
        $manifest | ConvertTo-Json -Compress | Set-Content -Encoding ascii -LiteralPath "$outDirPath\manifest.json"
        if ($SigningKeyPath) {
            go run ./tools/signmanifest -key $SigningKeyPath -public $UpdatePubKey -manifest "$outDirPath\manifest.json" -out "$outDirPath\manifest.sig"
            if ($LASTEXITCODE -ne 0) { throw "Ed25519 signing failed" }
        } else {
            Write-Warning "Sign manifest.json offline before publishing."
        }
    }
    Write-Host "Built Kit-chan.exe v$Version SHA256=$hash"
} finally {
    $env:CGO_ENABLED = $oldCGO
    Pop-Location
}
