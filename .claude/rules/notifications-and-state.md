---
paths:
  - "internal/notify/**"
  - "internal/state/**"
  - "internal/status/**"
---

# Notifications & State

## Status detection flow

```
Claude hooks → status-hook.sh → Unix socket → status.Manager → Main TUI → state file → Sidebars
                                                    ↑
                                     fsnotify JSONL watcher (reconciliation)
```

- V2 hooks installed in `~/.claude/settings.json` with `# unky-mo` marker comment via `claude.InstallHooksV2`
- Hook events: `UserPromptSubmit`, `Stop`, `PreToolUse`, `PermissionRequest`, `SessionStart`, `SessionEnd`, `Notification` (idle_prompt/permission_prompt)
- `status.Manager` is the single source of truth for session status (active/idle/permission). The TUI reads from it via `statusMgr.Status(sessionID)`.
- fsnotify `status.Watcher` monitors JSONL files and triggers `ProcessJSONLChange` for reconciliation when hooks are missed.
- **The hook socket belongs to one TUI and heals itself.** `mo` refuses to start while a server answers on it (`notify.Answering`/`ErrAlreadyRunning`, before any tmux or settings side effect), and the 5s session tick runs `Server.Heal`, which re-binds when the socket file stopped being its own (deleted, or stale). Never `os.Remove` the socket path without checking it is this server's (`os.SameFile`), and keep `SetUnlinkOnClose(false)` on its listeners: Go's default unlinks the path on `Close`, whatever file is there by then.
- State file written atomically (temp + rename) on every 5s poll, on status change events, and after user actions that change state.

## State file schema

`internal/state/state.go` defines the shared JSON state written by the main TUI and polled by each sidebar every 1s. Path configurable via `Config.StateFilePath`, default `<state dir>/state.json` (`config.DefaultStateFilePath`; the state dir is `$XDG_STATE_HOME/unky-mo` or `~/.local/state/unky-mo`, 0700). The file is 0600.

- **`StateFile`**: `tmux_session` (string), `projects` ([]ProjectState), `updated_at` (time), `usage` (*UsageState, optional).
- **`ProjectState`** — one entry **per live Claude session**, plus one placeholder per zero-session known project. Concurrent siblings / renamed primaries produce separate entries, distinguished by `WindowID` (stable) / `WindowName` + `SessionID`. Key fields: `name`, `path`, `window_name`, `window_id` (stable tmux id, e.g. `@5` — survives renames), `status` (`"none"` | `"active"` | `"idle"` | `"permission"` | `"question"` | `"external"`), `pending_tool`/`pending_input` (the call a `question` or `permission` waits on, when known), `parent`, `section` (`"projects"` | `"external"`), `session_id`, `index` (0 = primary, 2+ = sibling ordinal, -1 = custom-title window).
- **`UsageState`**: `five_hour_pct`, `seven_day_pct` (ints 0–100), their `*_resets_at` timestamps, `fetched_at`, `stale`, `auth_error`.

### Key rules

- **Sidebars prefer `window_id` over `window_name`** when matching their own row so the "current window" highlight survives `/rename` and ordinal shuffling; they fall back to name equality when either side has no id.
- **Writer is the main TUI — no sidebar ever writes.** Re-written on every 5s session-refresh tick, on every notification event, and after any user action that changes state.
- **Usage data is fetched by the main TUI only** (60s cadence); sidebars read it from the state file. Never add API calls to the sidebar.
