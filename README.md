<div align="center">
  <img src="docs/logo.png" width="180" height="180" alt="Kit-chan, a chibi girl with a baby blue whale" />

  <h1>Kit-chan</h1>

  <p><strong>A desktop assistant for Windows, written in Go using the Win32 API.</strong></p>

  <p>
    <a href="https://github.com/RyukoMatoiFan/kit-chan/releases/latest"><strong>Download</strong></a>
    ·
    <a href="https://github.com/RyukoMatoiFan/kit-chan/releases">Release notes</a>
    ·
    <a href="SECURITY.md">Security</a>
  </p>

  <p>
    <code>Windows 10/11 x64</code> · <code>Single EXE (~14 MB)</code> · <code>No admin rights</code> · <code>MIT</code>
  </p>
</div>

Kit-chan runs in a small window in the corner of your screen. You can ask questions, organize ongoing discussions into topics, read documents and `.xlsx` spreadsheets, search local files, and get on-screen help with Windows settings.

The whale-girl's name (Russian: **Китян**, *kee-TYAN*) is a pun on *кит* ("whale") and *-тян* (the Japanese diminutive suffix *-chan*).

Chat requires an API key ([DeepSeek](https://platform.deepseek.com/) by default, pay-as-you-go; OpenAI-compatible endpoints are also supported). Basic network and PC diagnostics work offline without a key. The interface uses native Win32 directly — no Electron, no WebView2, no Windows service, and no separate runtime.

<div align="center">
  <img src="docs/chat-preview.png" width="500" alt="Kit-chan answering a question about a monthly expenses spreadsheet inside a saved topic" />
</div>

## Features

- **Chat.** Streaming replies you can cancel, Markdown and color emoji rendering, large-text mode, and optional voice readout (Windows SAPI).
- **Topics.** Separate conversations that persist across sessions, each with an editable summary and search.
- **Files and spreadsheets.** Drop up to 5 files plus 1 image into the chat. Reads `.xlsx` workbooks without Microsoft Excel and detects legacy `Windows-1251` text files. File edits are written to a separate copy; the original file is not overwritten.
- **Local file search.** Searches folders you explicitly allow, checks Windows and Office Recent shortcuts (`.lnk`) without launching targets, and lists any folders it could not search. Search normalization is tuned for Russian and English (typos, wrong keyboard layout, transliteration, and word forms).
- **Folder access.** Grant folder access inside the conversation for the current chat or permanently, and revoke it anytime from the folder menu. System directories remain blocked.
- **On-screen help.** Capture a screenshot of the active monitor (Kit-chan excludes herself from the capture), paste images with `Ctrl+V`, or let the mascot point to the next control to click using UI Automation and optional Windows OCR.
- **Confirmations and undo.** Every file change requires a one-time confirmation bound to that exact file and content, and every turn can be undone.
- **Offline checks.** A 4-step network diagnostic, a read-only PC summary (Windows version, disk/memory, default printer), and shortcuts to Windows Settings.
- **Personal profile.** Optional local profile (name, formal/informal address, birthday, troubleshooting contact, and response preferences) editable directly inside the chat window via **About me / Profile**, plus a 3-step offline **Let's meet** setup with zero API calls.
- **Mascot.** Blinks, follows the cursor, transforms into a blue whale, sleeps when idle, and pauses in fullscreen apps. Includes Quiet Mode, a toggleable `F1` shortcut, and a system tray menu.

<div align="center">
  <img src="docs/welcome-preview.png" width="500" alt="Kit-chan start screen showing pinned topics, quick actions, and the Let's meet button in English" />
</div>

## Getting started

**Requirements:** Windows 10 or 11 (x64) · an API key for chat (DeepSeek by default; optional for offline diagnostics).

1. Download **`Kit-chan.exe`** from [GitHub Releases](https://github.com/RyukoMatoiFan/kit-chan/releases/latest) and run it.
2. Choose **Try now** for offline diagnostics, or **Set up connection** to enter your API key.
3. You can install Kit-chan into `%LocalAppData%\Kit-chan\` (with a Desktop shortcut and per-user startup in `HKCU\Run`) or run `Kit-chan.exe --portable`. Both modes share the same local settings and chat history.

> [!IMPORTANT]
> **Windows SmartScreen:** `Kit-chan.exe` is not signed with an Authenticode certificate, so Windows may show a *"Windows protected your PC"* warning on first download. You can compare its SHA-256 hash against `SHA256SUMS.txt` on the release page or build directly from source:
>
> ```powershell
> Get-FileHash .\Kit-chan.exe -Algorithm SHA256
> ```

<details>
<summary>Uninstalling Kit-chan</summary>

Right-click the mascot or tray icon and choose **Remove Kit-chan from this PC**. You can choose separately whether to remove the saved API key and whether to erase settings and history. Files set aside by Undo are restored or exported to a new folder on the Desktop before removal finishes.

</details>

## Privacy and permissions

[Code signing policy](SECURITY.md#code-signing-policy) · [Privacy policy](SECURITY.md#privacy-policy)

- **What gets sent.** Chat requests go directly from your PC to the configured API provider (DeepSeek by default) and are subject to that provider's data and retention policies. Before sending, the composer bar shows whether the request stays on your PC or includes text, specific files, or a screenshot.
- **What stays on your PC.** Settings, topics, chat history, rotating logs, and undo snapshots live in `%LocalAppData%\Kit-chan\`. Your API key is encrypted with Windows DPAPI.
- **Window context.** Optional active-window context tries to skip private browser windows, banking pages, UAC prompts, and password managers, and masks detected secret patterns. This detection is heuristic and not guaranteed.
- **Telemetry.** Kit-chan does not send usage analytics or crash reports. Local usage counters store only token/cost estimates and event codes. **About Kit-chan and diagnostics** copies a technical summary that excludes file paths, API keys, and chat text.

## Automatic updates

Official releases check GitHub Releases for updates once a day (and on demand via **Settings → Check for updates**). Kit-chan verifies the update manifest against an embedded **Ed25519** public key, checks the downloaded executable against the signed **SHA-256** digest, applies the update when idle or on the next launch, and rolls back automatically if the new version fails to start.

Ed25519 verifies the update manifest; the Windows executable itself is not Authenticode-signed. To disable update checks, set `KITCHAN_NO_UPDATE=1`. Development builds without an embedded public key do not check for updates.

<details>
<summary>Update verification details</summary>

1. Requests `https://api.github.com/repos/RyukoMatoiFan/kit-chan/releases/latest` (HTTPS enforced across all redirect hops) with conditional `ETag`/`304` requests.
2. Verifies `manifest.sig` over the raw bytes of `manifest.json` using the pinned Ed25519 public key, then verifies the SHA-256 digest of `Kit-chan.exe`.
3. Stages the new binary and replaces the executable atomically via a temporary helper and `ReplaceFileW` after 5 minutes of inactivity (with chat closed) or on the next startup.
4. Waits up to 60 seconds for the new process to signal UI readiness; abnormal exit restores `.old` and blocks the faulty version. Signed manifests also support an emergency `kill_switch` that clears staged updates and halts upgrades.

</details>

## Languages and configuration

Nine UI languages are built in (`en`, `ru`, `zh`, `ja`, `es`, `de`, `fr`, `pt`, `ko`). Kit-chan auto-detects the Windows UI language and can be switched from the tray menu.

<div align="center">
  <img src="docs/profile-preview.png" width="460" alt="Kit-chan built-in About me / Profile editor stored locally on the PC" />
</div>

<details>
<summary>Customizing translations (locales/*.json) and local profile (profile.json)</summary>

**Custom or overridden language:** Open the settings folder from the tray menu (**Settings → Open settings folder**) and add `locales\<code>.json` modeled after [`cmd/kit-chan/locales/en.json`](cmd/kit-chan/locales/en.json). Missing keys fall back to English.

**Local profile:** Open **Settings → About me / Profile** from the tray/mascot menu (or the chat menu), or click **Let's meet** on the welcome screen for a 3-step offline setup. Changes are saved locally to `%LocalAppData%\Kit-chan\profile.json` and apply immediately without restarting. You can also edit or pre-deploy [`docs/profile.example.json`](docs/profile.example.json) with:
- `user_name`: name used in greetings
- `address_form`: `"formal"` (default) or `"informal"`
- `birthday`: `"MM-DD"` date for an offline birthday greeting
- `user_notes`: short context note (up to 500 characters)
- `helper_label`: contact label shown in troubleshooting hints
- `language`: `"auto"` (default) or an explicit locale code

</details>

## Building from source

Requires **Go 1.22+** on Windows x64 (`CGO_ENABLED=0` for the release binary; a C compiler is only needed for `go test -race`).

```powershell
# Development build (updates disabled, outputs dist\Kit-chan.exe)
.\build.ps1

# Fast build without race tests
.\build.ps1 -SkipTests

# Run offline Russian evaluation corpus (215 cases)
go test -v -run TestRuEvalCorpus ./cmd/kit-chan
```

Forks and maintainers building signed releases with their own Ed25519 key pair should follow [`docs/RELEASING.md`](docs/RELEASING.md). Architecture notes live in [`PLAN.md`](PLAN.md).

## Limitations

- Independent open-source project maintained by one author.
- UI translations outside Russian and English have had less native-speaker review.
- Active-window privacy filtering and scam warnings are heuristic and cannot guarantee complete protection.
- Release binaries are not Authenticode-signed.

## License and attribution

Kit-chan is released under the [MIT License](LICENSE).

Kit-chan is an independent open-source project. It is not affiliated with, sponsored by, or endorsed by DeepSeek. All third-party trademarks belong to their respective owners.
