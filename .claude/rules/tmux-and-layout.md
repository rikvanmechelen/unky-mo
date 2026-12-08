---
paths:
  - "internal/tmux/**"
---

# tmux Layout & Gotchas

## Window/pane structure

```
tmux session "mo"
├── window 0: "mo" (main TUI — full screen)
├── window 1: "moma-apps-rails"
│   ├── pane 0: Claude Code session
│   ├── pane 1: sidebar (mo sidebar)
│   └── pane 2+: terminal splits (optional, via `t`)
├── window 2: "moma-apps-rails [2]"  (concurrent sibling — see Multi-session)
│   ├── pane 0: Claude Code session
│   └── pane 1: sidebar
├── window 3: "moma-go"
│   ├── pane 0: Claude Code session
│   └── pane 1: sidebar
├── window 4: "unky-mo@feature-auth" (worktree session)
│   ├── pane 0: Claude Code session
│   └── pane 1: sidebar
├── window 5: "unky-mo@feature-auth [debug-oauth]" (sibling renamed via /rename)
│   ├── pane 0: Claude Code session
│   └── pane 1: sidebar
└── ...
```

## Gotchas

- **`split-window` without `-c` does not inherit the target pane's cwd.** Modern tmux (3.2+) uses the session's launch directory instead. Always pass `-c <path>` explicitly when creating panes that need a specific cwd. See `internal/tmux/client.go:SplitWindow`.
- **Format strings in `-c` don't expand against the `-t` target.** `tmux split-window -t foo:bar -c "#{pane_current_path}"` expands the format against whatever pane tmux considers "current" server-wide (typically the most recently active pane of the attached client), **not** against the target pane. Always pass a literal path string to `-c`.
- **`tmux display-message -p ...` without `-t` uses the attached client's focused pane**, not the calling pane. From a subprocess (like `mo sidebar`), use `TMUX_PANE` for pane-specific queries: `tmux display-message -t "$TMUX_PANE" -p '#{window_name}'`. See `internal/tui/sidebar/model.go:NewModel`.
- **A bare session name is not a session target.** tmux reads `-t mo` as a window of the *current* session first (exact name, then name prefix), and mo web and the sidebar run inside tmux: from `mo-web`, whose window is named `mo` after its command when the login shell is bash (the GCP VM), `new-window -t mo` lands in `mo-web`. As a session, a bare name also matches by prefix (`has-session -t mo` is true with only `mo-web` alive). Use `tmux.SessionTarget(name)` (`=name:`) for every session-, window- or pane-scoped command aimed at a session. `TestIntegrationSessionTargetsIgnoreCurrentSession` runs the calls from inside such a session.
- **`display-message -t` falls back to the current pane** when its target doesn't resolve, instead of failing. Check the answer names what you asked for (`TUIPane` checks session and window index).
