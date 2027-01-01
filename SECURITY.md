# Security Policy

## Reporting a Vulnerability

If you discover a security issue in Kit-chan (for example, in the updater verification flow, file-action authorization, prompt-injection boundaries, or local credential storage), please report it privately via GitHub Security Advisories for `RyukoMatoiFan/kit-chan` instead of opening a public issue.

Include the affected version (`Kit-chan.exe --version`), reproduction steps, and expected vs. actual behavior.

## Security & Trust Architecture

### Signed Automatic Updates
- Release builds embed an Ed25519 public key at build time (`-UpdatePubKey`). Builds without a pinned key disable online updates automatically.
- Before staging any update from GitHub Releases, Kit-chan verifies:
  1. HTTPS-only transport on initial requests and every redirect hop.
  2. Ed25519 signature (`manifest.sig`) over the exact raw bytes of `manifest.json`.
  3. Constant-time `SHA-256` verification of the downloaded `Kit-chan.exe` against the signed manifest.
- Before applying a staged update, the helper binary re-verifies the Ed25519 signature and `SHA-256` digest, swaps the executable atomically via `ReplaceFileW`, and watches the new process for 60 seconds until the UI signals readiness. Abnormal exit triggers automatic rollback to `.old` and blocks the faulty version.
- Signed manifests support an emergency `kill_switch` flag that clears staged updates and halts upgrades.

### Local Data & Credential Protection
- API keys are encrypted locally using **Windows DPAPI** (`CryptProtectData` scoped to the current Windows user).
- No telemetry, crash dumps, or usage analytics are transmitted externally.
- Optional active-window context skips recognized private browser windows, banking pages, UAC prompts, and password managers, and redacts detected secret patterns before sending.
- File modifications require an explicit, single-use confirmation bound to exact paths and snapshots, backed by an atomic local Undo engine.

### Unsigned Windows Binaries
Community release binaries are currently not signed with a commercial Authenticode certificate. Always verify `SHA256SUMS.txt` (or build directly from source with `.\build.ps1`) if you require independent provenance.
