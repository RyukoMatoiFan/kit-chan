# Kit-chan v1.5.0 architecture

Kit-chan uses native Win32 windows, a single Go executable and per-user storage. It runs without a background service or administrator privileges. The nine built-in dictionaries share the same UI keys. Optional local overrides fall back to English.

## Chat and files

The warm color palette, mini avatar and compact start screen share the same Win32 layout. The composer tray accepts up to five files and one image. The send hint uses the actual attachments to distinguish files, images and screenshots from text and local actions.

- `xlsx_windows.go` reads visible worksheets in pure Go and reports row limits and truncation. `text_format.go` detects older Windows text formats automatically and preserves the source format in edited copies.
- `folder_grant_windows.go` asks for access in the conversation and resumes the pending request after approval. Session grants expire on chat reset. Users can revoke saved or temporary grants in the folder panel. Drive roots and the user profile only allow temporary grants. System directories remain blocked.
- `chat.go` and `chat_turn_windows.go` show table and save progress. Waiting messages change at 10 and 40 seconds. Choosing Wait starts another 40 seconds. Stop uses the existing cancellation path.

## Components

- `mascot.go`, `artwork.go`, `anim.go`: Per-pixel alpha (`UpdateLayeredWindow` + alpha=1 hit pad), multi-DPI handling, idle vignettes, and blue whale transformation.
- `chat.go`, `bubble_windows.go`, `transcript_canvas_windows.go`, `dwrite_windows.go`, `markdown.go`: Rounded speech bubble, double-buffered GDI + DirectWrite chat canvas with native color emojis, basic Markdown formatting (bold, italic, inline code, fenced code blocks with Copy button, headings, lists, blockquotes), clean plain-text `Ctrl+C` selection, inline per-turn undo pills, header dragging, compact auto-growing composer with labeled `File` / `Screen` actions, file/image attachments, and `Ctrl+V` clipboard support.
- `topic_store.go`, `topic_notebook.go`, `topic_search.go`, `topic_prompt.go`, `topic_panels_windows.go`: Cross-session topics ("Notebooks") with three-layer local memory (topic metadata, editable living summary, and turn history) plus instant search and header topic switcher.
- `tray_windows.go`: System tray icon, `TaskbarCreated` recovery, single-instance IPC rescue, and nested settings menu.
- `api.go`, `keystore.go`, `profile.go`, `i18n.go`: DeepSeek SSE streaming, cancellation, retries, optional balance check, DPAPI key storage, optional `profile.json`, and localization engine.
- `screenshot_windows.go` handles active-monitor capture with `WDA_EXCLUDEFROMCAPTURE` and `SetWinEventHook`.
- `netdiag_windows.go`, `diag_windows.go`, `actions_windows.go`: Offline 4-step network diagnostics, safe read-only PC summary, and strict 1-click action whitelist.
- `settings.go`, `autostart_windows.go`, `updater.go`: Atomic settings, `HKCU` autostart + desktop shortcut installation, and GitHub Releases updater with Ed25519/SHA-256 verification and 60s health rollback.

## Search and chat

- `local_actions_windows.go` handles cancellation and topic changes before treating a reply as a search refinement. Quoted filenames stay literal. A complete quick scan with one match can answer a simple request locally.
- `ru_search_norm.go` keeps the original spelling alongside layout, transliteration and inflection variants. File categories map to extensions. Relative dates follow local calendar boundaries, with weeks starting on Monday.
- `recent_detective_windows.go` reads Windows and Office Recent shortcuts without launching them. It checks allowed targets against the filesystem and undo records. A missing target alone does not establish that the file was deleted.
- `SearchCoverage` records limits and skipped folders. When the scan is incomplete, the local report identifies the gap and offers a way to continue or refine an empty search. The chat uses the executor's partial results for the answer.
- `context_sense_windows.go` appends the app name to the current user message only. A reference to the current view can request Explorer selection through `IShellWindows` and visible text through UI Automation. Only verified selections can bind user paths. Clipboard access requires a separate cue. The collector checks window safety and identity and redacts outgoing text.
- `agent.go` starts in fast mode by default and can escalate for planning or recovery. `phrase_stream_gate.go` publishes complete preview snapshots at phrase boundaries. A late safety warning replaces the entire preview. Local facts come from tool results.
- `usage_tracker.go` records counters, fixed categories and timings. Missing observations stay distinct from zero elapsed time. The records omit conversation text, window titles and paths.

## User control and recovery

- The chat canvas supports keyboard navigation, confirmations and per-turn undo. Layout tests cover compact windows at multiple DPI settings and all built-in languages.
- The tool harness treats file, web, OCR and UI input as untrusted. Policy checks constrain local file operations and outbound requests. Offline scenarios and fuzz seeds exercise these boundaries.
- Visual Coach uses a shared session, live target resolution, native UI Automation and optional Windows OCR. Active coaching, reading, speech and pending confirmations prevent idle restarts.
- `confirmation_windows.go` checks proposed changes against user-supplied paths after untrusted input. Each single-use grant binds the turn and generation, operation, paths, source snapshot and intended content. A changed file or a replay requires fresh approval.
- The undo engine checks snapshots during recovery and restores to a free name on conflict. Uninstall resolves incomplete work and rescues files set aside before clearing the transaction store. Unrecognized payloads stop removal.

## Offline verification

`go test -v -run TestRuEvalCorpus .` runs 215 Russian examples against local fixtures and simulated provider responses. It checks search, context privacy, shortcuts, command routing, incomplete scans, action authorization, streaming, workbook limits, legacy text, multiple attachments, folder permissions and sharing hints. The local answer rate uses only the designated file request cases.

## Release lifecycle

1. A portable launch offers installation, chat or connection setup once. Installation checks Windows version metadata and preserves the previous executable, shortcut and startup entry until relaunch succeeds.
2. Each executable path has a separate check timestamp and ETag. A release must have a valid Ed25519 signature over the exact manifest bytes. The app saves the manifest and signature beside the verified download.
3. Before restart the app validates the staged files again. A helper copied from the running version waits for the parent, repeats validation, swaps files and watches the new process for one minute. An early failure restores the previous executable and records the blocked version.
4. The diagnostics panel separates local installation details from the shareable summary. The rotating log accepts only fixed event codes. An invalid settings file is preserved before resetting preferences.
