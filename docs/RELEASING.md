# Publishing a Signed Release

Release builds embed an Ed25519 public key used to verify update manifests fetched from GitHub Releases. Development builds created with plain `.\build.ps1` leave the public key empty and disable online updates.

## Prerequisites

- Go 1.22+ on Windows x64
- GitHub CLI (`gh`) authenticated with release permissions for the target repository
- Clean Git working tree (or pass `-AllowDirty`)
- Local annotated tag `vX.Y.Z` pointing to `HEAD` and pushed to `origin`

## Dry Run and Key Generation

Run a local dry run first (use `-OutDir` if `dist\Kit-chan.exe` is currently running):

```powershell
.\release.ps1 -Version 1.5.0 -DryRun
```

The first run creates an Ed25519 key pair in `%USERPROFILE%\.kit-chan-release\` (outside the repository):

- `ed25519.key` — 32-byte private seed (keep offline and backed up; never commit)
- `ed25519.key.pub` — hex-encoded public key embedded into release binaries

Keep the same key pair for subsequent releases so existing installations can upgrade.

## Publish to GitHub Releases

1. Tag and push the commit you want to ship:

```powershell
git tag -a v1.5.0 -m "Kit-chan v1.5.0"
git push origin main v1.5.0
```

2. Build, sign, and upload all release artifacts (`Kit-chan.exe`, `manifest.json`, `manifest.sig`, `SHA256SUMS.txt`):

```powershell
.\release.ps1 -Version 1.5.0
```

Optional flags:
- `-Notes "..."` or `-NotesFile path` — custom release notes
- `-KeyDir path` — custom protected directory for Ed25519 keys outside the repository
- `-Repo owner/repo` and `-GhAccount user` — target repository and GitHub CLI account (the script restores the previous `gh` account on exit)
- `-SkipTests` — skip local `-race` test run when tests have already passed

## Forks and Offline Signing

- **Forks:** Generate your own Ed25519 key pair and pass `-Repo <your-org>/<your-repo>` to `release.ps1` (or `-UpdateRepo` and `-UpdatePubKey` to `build.ps1`).
- **Authenticode signing:** Pass `-SignThumbprint <sha1>` to `build.ps1` to apply Authenticode signing before the SHA-256 hash and manifest are computed.
- **Air-gapped signing:** Build with `.\build.ps1 -Release -UpdatePubKey $pubKey`, transfer `dist\manifest.json` to the signing machine, and run:

```powershell
go run ./tools/signmanifest -key $env:KIT_SIGNING_PATH -public $pubKey -manifest dist\manifest.json -out dist\manifest.sig
```

## Antivirus, SmartScreen, and Code Signing

- **Symbol table kept intentionally:** `build.ps1` intentionally omits `-s` from `-ldflags`. Unsigned stripped Go binaries (`-s`) frequently trigger static PE heuristics (e.g. `HEUR:Trojan.Win64.Generic`), whereas keeping symbols produces a clean static scan.
- **No hidden PowerShell self-delete:** Uninstallation moves the running `Kit-chan.exe` into `%TEMP%` via pure Win32 rename (`MoveFileExW`) and sweeps stale temp files on next launch instead of spawning hidden `powershell.exe` scripts.
- **Running `-race` tests under strict local AV:** `go test -race` automatically adds `-s -w` when linking temporary test binaries, which strict local AVs (such as Kaspersky) may quarantine. Run `CGO_ENABLED=0 go test -count=1 ./...` locally and rely on the Windows GitHub Actions workflow (`.github/workflows/qa-windows.yml`) for full `go test -race` and Tier 1–5 verification.
- **Free false-positive submission for unsigned releases:** After publishing a release, submit `Kit-chan.exe` to:
  - Kaspersky OpenTIP: `https://opentip.kaspersky.com/` (Reanalyze / false positive)
  - Microsoft Defender Security Intelligence: `https://www.microsoft.com/en-us/wdsi/filesubmission` (Software developer)
- **Authenticode signing (removes SmartScreen prompts):** Pass `-SignThumbprint <sha1>` to `build.ps1`, or enroll the public GitHub repository in free open-source code signing (such as SignPath Foundation) via GitHub Actions.
