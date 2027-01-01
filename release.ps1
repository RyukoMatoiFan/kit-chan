param(
    [ValidatePattern('^[\w.-]+/[\w.-]+$')]
    [string]$Repo = "RyukoMatoiFan/kit-chan",
    [ValidateNotNullOrEmpty()]
    [string]$GhAccount = "RyukoMatoiFan",
    [ValidatePattern('^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$')]
    [string]$Version = "1.5.1",
    [ValidateNotNullOrEmpty()]
    [string]$KeyDir = (Join-Path $env:USERPROFILE ".kit-chan-release"),
    [ValidateNotNullOrEmpty()]
    [string]$OutDir = "dist",
    [switch]$DryRun,
    [switch]$SkipTests,
    [switch]$AllowDirty,
    [string]$Notes,
    [string]$NotesFile,
    [string]$RestoreGhAccount
)

$ErrorActionPreference = "Stop"
if ($Notes -and $NotesFile) { throw "Choose either -Notes or -NotesFile." }
if ($NotesFile) {
    $notesItem = Get-Item -LiteralPath $NotesFile
    if ($notesItem.PSIsContainer) { throw "Expected a release notes file." }
    $NotesFile = $notesItem.FullName
}

Push-Location $PSScriptRoot
try {
    $paths = $ExecutionContext.SessionState.Path
    $outDirPath = $paths.GetUnresolvedProviderPathFromPSPath($OutDir)
    $keyFolder = [IO.DirectoryInfo]::new($paths.GetUnresolvedProviderPathFromPSPath($KeyDir))
    # Check existing ancestors before creating anything, including through junctions.
    for ($dir = $keyFolder; $dir; $dir = $dir.Parent) {
        if ($dir.FullName.TrimEnd('\') -eq $PSScriptRoot.TrimEnd('\')) {
            throw "KeyDir must be outside the repository."
        }
        if ($dir.Exists -and ($dir.Attributes -band [IO.FileAttributes]::ReparsePoint)) {
            throw "Use a KeyDir without symbolic links or junctions."
        }
    }
    $keyPath = Join-Path $keyFolder.FullName "ed25519.key"
    foreach ($path in $keyPath, "$keyPath.pub") {
        if (Test-Path -LiteralPath $path) {
            $item = Get-Item -Force -LiteralPath $path
            if ($item.PSIsContainer -or ($item.Attributes -band [IO.FileAttributes]::ReparsePoint)) {
                throw "Signing keys must be regular files."
            }
        }
    }
    if (!(Test-Path -LiteralPath $keyPath)) {
        if (Test-Path -LiteralPath "$keyPath.pub") { throw "Restore the missing private key before signing." }
        $keyFolder.Create()
        go run ./tools/signmanifest -generate -key $keyPath
        if ($LASTEXITCODE -ne 0) { throw "Ed25519 key generation failed." }
    } elseif (!(Test-Path -LiteralPath "$keyPath.pub")) {
        throw "Missing ed25519.key.pub. Restore the matching public key. The private key was left untouched."
    }
    $pubKey = (Get-Content -Raw -LiteralPath "$keyPath.pub").Trim()
    & .\build.ps1 -Version $Version -UpdateRepo $Repo -UpdatePubKey $pubKey -Release -SigningKeyPath $keyPath -OutDir $OutDir -SkipTests:$SkipTests -AllowDirty:$AllowDirty

    $artifacts = foreach ($name in "Kit-chan.exe","manifest.json","manifest.sig","SHA256SUMS.txt") {
        $file = Get-Item -LiteralPath (Join-Path $outDirPath $name)
        if ($file.PSIsContainer -or !$file.Length) { throw "Invalid release artifact: $name" }
        $file.FullName
    }
    $actual = & $artifacts[0] --version | Out-String
    if ($LASTEXITCODE -ne 0 -or $actual.Trim() -cne "v$Version") { throw "Executable version mismatch." }
    $hash = (Get-FileHash -LiteralPath $artifacts[0] -Algorithm SHA256).Hash.ToLowerInvariant()
    $manifest = Get-Content -Raw -LiteralPath $artifacts[1] | ConvertFrom-Json
    if ($manifest.version -cne "v$Version" -or $manifest.sha256 -ne $hash -or
        $manifest.file_name -cne "Kit-chan.exe" -or
        (Get-Content -Raw -LiteralPath $artifacts[3]).Trim() -ne "$hash  Kit-chan.exe") {
        throw "Release manifest or checksum mismatch."
    }

    $publish = @("release", "create", "v$Version") + $artifacts + @("--repo", $Repo, "--title", "Kit-chan v$Version", "--verify-tag")
    if ($NotesFile) { $publish += @("--notes-file", $NotesFile) }
    elseif ($Notes) { $publish += @("--notes", $Notes) }
    else { $publish += "--generate-notes" }
    if ($DryRun) {
        Write-Host "Kit-chan v$Version (dry run)"
        foreach ($path in $artifacts) { Write-Host $path }
        Write-Host "SHA-256: $hash"
        Write-Host "Ed25519 public key: $pubKey"
        $quoted = foreach ($arg in $publish) { "'" + $arg.Replace("'", "''") + "'" }
        Write-Host ("gh " + ($quoted -join " "))
        return
    }

    $headSha = (git rev-parse HEAD).Trim()
    $tagSha = (git rev-parse "refs/tags/v$Version^{commit}" 2>$null)
    if ($LASTEXITCODE -ne 0 -or !$tagSha -or $tagSha.Trim() -ne $headSha) {
        throw "Tag v$Version must exist locally and point to HEAD ($headSha) before publishing. Create and push tag v$Version first."
    }

    $previousAccount = gh auth status --hostname github.com --active --json hosts --jq '.hosts | add | .[0].login // empty'
    if ($LASTEXITCODE -ne 0 -or !$previousAccount) { throw "Cannot identify the active GitHub account." }
    $restore = $RestoreGhAccount
    try {
        if ($previousAccount -ne $GhAccount) {
            if (!$restore) { $restore = $previousAccount }
            gh auth switch --hostname github.com --user $GhAccount
            if ($LASTEXITCODE -ne 0) { throw "GitHub account switch failed." }
        }
        gh @publish
        if ($LASTEXITCODE -ne 0) { throw "GitHub release creation failed." }
    } finally {
        if ($restore -and $restore -ne $GhAccount) {
            gh auth switch --hostname github.com --user $restore
            if ($LASTEXITCODE -ne 0) { throw "Failed to restore the GitHub account." }
        }
    }
} finally {
    Pop-Location
}
