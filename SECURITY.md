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

## Code signing policy

**Kit-chan v1.5.1 has no Windows Authenticode signature.** The Ed25519 signature covers the update manifest, which contains the executable's SHA-256 digest. You can compare the downloaded file with the checksum on the [release page](https://github.com/RyukoMatoiFan/kit-chan/releases/tag/v1.5.1).

SignPath integration is pending approval. The following credit applies only to future releases signed through the program.

> Free code signing provided by [SignPath.io](https://about.signpath.io/), certificate by [SignPath Foundation](https://signpath.org/).

[RyukoMatoiFan](https://github.com/RyukoMatoiFan) is the project owner, authorized author and committer, reviewer of outside contributions, and release signing approver.

- Review every outside contribution before merging, including changes to build scripts and workflows.
- Require multi-factor authentication for team access to GitHub and SignPath.
- Submit only Kit-chan's own executable from a verifiable automated build of a reviewed release tag. Enforce the Kit-chan product name and matching version metadata.
- Manually approve each signing request after checking the source revision, build and artifact. Decline requests that cannot be verified.

## Privacy policy

Kit-chan keeps settings, profile, chat history, logs and undo data under `%LocalAppData%\Kit-chan\`. Windows DPAPI protects saved API keys. Kit-chan sends no usage analytics or crash reports. To remove local data, choose **Remove Kit-chan from this PC** in the tray menu and select both the key and settings/history removal options.

- **Chat.** Requests go directly to the configured provider and may include conversation history, profile details, tool results, files, screenshots and optional window context. The API key authenticates requests. Check the relevant privacy policy for retention and processing details — [DeepSeek](https://cdn.deepseek.com/policies/en-US/deepseek-privacy-policy.html), [OpenRouter](https://openrouter.ai/privacy), [OpenAI](https://openai.com/policies/privacy-policy/), [Google](https://policies.google.com/privacy) or your chosen endpoint operator. Network diagnostics may contact the configured host.
- **Web lookups.** Online searches can send query terms to [DuckDuckGo](https://duckduckgo.com/privacy) or [Wikipedia](https://foundation.wikimedia.org/wiki/Policy:Privacy_policy).
- **Updates.** Official builds contact [GitHub](https://docs.github.com/en/site-policy/privacy-policies/github-general-privacy-statement) daily and on request to check for releases and download updates. Set `KITCHAN_NO_UPDATE=1` before launch to disable update checks.
