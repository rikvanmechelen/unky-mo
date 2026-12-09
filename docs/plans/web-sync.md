# Session sync in the web

**Status:** 2026-12-08. Built: the multi-session fix (one directory per session, below), and the chat view's **Session sync** section at the bottom of the Files panel plus a colour-coded mark on its rail tab, with Sync and Pull. Checked headless on a real sync repo (push, changed since, pull) and with canned answers for the states a second machine causes. Not built yet: the dashboard column, the project page and the "Synced sessions" dialog (UI sections 2-4).

**Changed from the design below, after review:**
- The chat view's sync lives **at the bottom of the Files panel** (the right-hand panel), not as a chip in the chat bar. The panel's rail tab carries the mark: green synced, amber changed since the push, blue newer elsewhere (or another session of the checkout waiting to be pulled), grey not synced.
- **Several sessions per checkout** were fixed first, so the `replaced` state and its confirm are gone. Each pushed session has a directory of its own (`sessionDir`: HMAC of sync name + session id). Old one-per-checkout directories are still read, and older mo versions read the new ones.
- `behind` needs a push **from another machine**: a push doesn't touch the local file, so "local copy older than the push" is also what a push from here looks like.
- The window's own live session is never pulled over (409): Claude is writing to that transcript. The section says "stop this session to pull it".
- The chat page can't resume a session yet (the window launch takes no `resume_id`), so a pulled session is resumed from the dashboard for now.

## Goal

What the TUI and the sidebar do with `mo sync`, from the browser:

- **Sync** a session (the sidebar's `s`): push its transcript to the sync repo.
- **See synced sessions**: which sessions are in the sync repo, from which machine, how old.
- **See where each one stands**: up to date, changed here since the push, newer elsewhere, or not here at all. Then act on it: push, pull, or pull and open.

With an always-on GCP machine next to the laptop, this is how a conversation moves between them: push on one, pull and resume on the other.

## What sync is today

- `internal/sync`: an encrypted copy of one transcript per **sync name** (`project`, or `project@branch` for a worktree) in a private git repo (`~/.config/unky-mo/sync`). Metadata: session id, title, project name, hostname, push time.
- **One slot per checkout.** A push replaces whatever that checkout had in the repo, from any machine (the known gap in `.claude/rules/session-lifecycle.md`). The web has to say so before a push replaces another machine's session.
- **Push** (`sync.Push`): encrypt, commit, `git push`. **Pull** (`sync.Pull`): `git pull`, decrypt into `~/.claude/projects/…`, never over a local copy that changed after the push (`localNewer`).
- **Sidebar**: `s` pushes the window's live session. The footer says `synced`, or `sync ↑` once the local transcript is newer than the push (`ListLocal`, no network).
- **TUI project detail**: on open, `sync.List` (a `git pull`) and an automatic pull of every synced session missing locally. Synced rows get `⇅ <host> <age>`. A branch whose checkout doesn't exist here gets a "pull + create worktree + resume" row.
- Setup (`mo sync init <repo>`, `init-key`, `show-key`) is CLI only. It stays that way: the key decrypts every synced session, and it never goes near a browser.

## Where a session stands

Each synced entry, compared with this machine (the server works it out; the browser gets the state):

| State | Meaning | Rule | Shown as |
|---|---|---|---|
| `current` | The pushed copy is what's here | local transcript exists and isn't newer than the push (`localNewer` false) | **⇅ Synced** · laptop · 2h ago |
| `ahead` | Changed here since it was pushed | local transcript newer than the push | **↑ Not synced** · changed since the push 2h ago |
| `behind` | A newer copy is in the repo | local transcript older than the push, or missing, and the checkout exists | **↓ Newer on gcp** · 10 min ago |
| `elsewhere` | The checkout doesn't exist here | no local checkout for its sync name | **From gcp** · `feat/x` · 10 min ago |
| `replaced` | This checkout's slot holds another session | the live session's id ≠ the slot's | shown on the live session: **Sync replaces** "Fix login" from gcp |
| none | Never synced | no entry for the sync name | nothing, or a quiet **Sync** button |

"Newer" uses the same one-second slack as `localNewer`, and a pull stamps the file with the push time (`stampPulled`), so a pulled copy reads as `current`, not `ahead`.

**Freshness.** Knowing about `behind` and `elsewhere` needs a `git pull` of the sync repo (a network call, seconds). The server does it when a page that shows sync opens (at most once a minute), and on demand ("Check now"). Everything else (`current`/`ahead`) is local and cheap, recomputed on every poll. The UI always says when it last checked: "checked 3 min ago".

## The UI

Four places, from most used to least. Same colours as the status squares: sync states use semantic tokens only (`--green` current, `--yellow` ahead/behind, `--ink-3` elsewhere/none).

### 1. The chat view: this session's sync chip

In the chat bar, next to the status badge. One glance says whether this conversation is safe to pick up on the other machine.

```
┌───────────────────────────────────────────────────────────────────────┐
│ Dashboard   fix-login · unky-mo@feat/login     [⇅ Synced 2h]  ● idle  │
└───────────────────────────────────────────────────────────────────────┘
                                                 ▼ tap
                                  ┌───────────────────────────────────┐
                                  │ ⇅ Synced to the sync repo          │
                                  │ Pushed from laptop · 2h ago        │
                                  │ Up to date: nothing new since.     │
                                  │                                    │
                                  │ [Sync now]            checked 1m ago│
                                  └───────────────────────────────────┘
```

The chip's states:

- **Sync** (quiet outline): never synced. Tap = push.
- **⇅ Synced 2h** (green): `current`. Tap = the card above.
- **↑ Not synced** (yellow): `ahead`. Tap = push. The card says what changed: "12 new messages since the push 2h ago" (counted from the transcript after the pushed copy's line count, if cheap; otherwise just "changed since").
- **Sync replaces…** (yellow outline): `replaced`. Tap = a confirm, since a push throws away the other machine's session in this slot:

  ```
  ┌──────────────────────────────────────────────┐
  │ Sync this session?                            │
  │ unky-mo@feat/login already holds "Fix the     │
  │ login redirect" from gcp, pushed 10 min ago.  │
  │ Syncing replaces it there.                    │
  │                                               │
  │            [Cancel]  [Pull that one instead]  │
  │                      [Replace it]             │
  └──────────────────────────────────────────────┘
  ```

  The same shape as the web's other confirm menus (409 + choices, mirroring the TUI's).

Pushing shows "Syncing…" in the chip (a push is a `git push`: seconds), then the new state, or the error in the card ("git push: rejected, pull first", with **Check now**).

On a phone the chip shrinks to its glyph (⇅ / ↑ / ↓) in the chat bar.

### 2. The dashboard's Sessions table: a sync column

A narrow column after Branch: the glyph and age, coloured by state, with a title spelling it out. Tapping it does the obvious thing: push when `ahead` or unsynced, the card when `current`. You see at a glance which live sessions haven't been synced since they changed.

```
Status   Project     Window              Branch        Sync
● idle   unky-mo     unky-mo@feat/login  feat/login    ⇅ 2h
● busy   moma.org    moma.org            main          ↑ 40m
○ wait   status      status              main          ·
```

### 3. The project page: synced and incoming sessions per checkout

The project page already lists each checkout with its live and recent sessions (`renderCheckouts`). Sync adds:

- A **sync line under each checkout's head**, for its slot:

  ```
  feat/login  [Worktree]                          Overview  Remove…  [New session]
    ⇅ "Fix the login redirect" · pushed from gcp 10 min ago · ↓ newer than here   [Pull]
    ● idle   unky-mo@feat/login                   Open chat · Move… · Stop
    ⇅ Fix the login redirect          2h ago      Move… · Resume
      Tidy the session list           yesterday   Move… · Resume
  ```

  - `behind`: **Pull** (then **Resume** works on the fresh copy).
  - `current`: the line is quiet ("⇅ in sync · pushed from laptop 2h ago").
  - `ahead`: **Sync** to push.
- A **⇅ mark** on the recent row that is the synced session (as the TUI's project detail does).
- **Incoming sessions** for branches with no checkout here (`elsewhere`), in their own group under the checkouts:

  ```
  From other machines
    ⇅ feat/search · "Index the archive" · gcp · 10 min ago            [Pull & open]
  ```

  **Pull & open** = the TUI's `pullRemoteSessionAndLaunch`: create the worktree, pull, resume in it. If the branch doesn't exist locally, it's fetched first (as the reviewer view does for a remote branch), or the row says "branch not on this machine's remote".

Like the TUI, opening the project page fetches the sync repo (rate-limited) and **pulls sessions missing here by itself**. That's safe: `Pull` never writes over a newer local copy. It doesn't pull over an older existing copy on its own: that's what the `behind` line and its **Pull** are for.

### 4. "Synced sessions": everything in the repo

The overview, for when you just switched machines and want to know what's waiting. A **Sync** link in the dashboard header (next to Machines and Devices) opens a dialog, a full page on a phone:

```
┌─ Synced sessions ─────────────────────────────── checked 1m ago [Check now] ┐
│                                                                              │
│ Waiting for you                                                              │
│  ↓ unky-mo@feat/login   "Fix the login redirect"   gcp · 10m    [Pull]       │
│  ⇅ moma.org@feat/search "Index the archive"        gcp · 2h     [Pull & open]│
│                                                                              │
│ Not synced since they changed                                                │
│  ↑ unky-mo              "Sync in the web"          laptop · 3h  [Sync]       │
│                                                                              │
│ Up to date                                                                   │
│  ⇅ status               "Status page triggers"     laptop · 1d  Resume       │
│  ⇅ moma-go@fix/cache    "Cache headers"            gcp · 4d     Open chat    │
│                                                                              │
│ Sync repo: ~/.config/unky-mo/sync · key ✓                                    │
└──────────────────────────────────────────────────────────────────────────────┘
```

Grouped by what needs doing, not by project: **Waiting for you** (`behind`, `elsewhere`), **Not synced since they changed** (`ahead`), **Up to date** (`current`). Each row's action goes to the right place (**Open chat** when it's live here, **Resume** otherwise). The header link carries a count badge when something is waiting ("Sync 2"), from the same cheap status poll.

**Not set up** (no sync repo or no key on this machine): the dialog says exactly what to run, with nothing to click that could fail:

```
Sync isn't set up on this machine.
  mo sync init <private repo URL>     (once per machine)
  mo sync init-key                    (once, on one machine; then copy the key)
```

## Server

Following the usual rules: the browser never names a path, a session id it wasn't given, or a sync name; the server takes them from the state row or its own listing.

- **`internal/web` `Syncer` interface** (`deps.go`, mocked): `Configured() bool`, `Status(fetch bool) (SyncStatus, error)`, `Push(syncName, checkoutPath, sessionID string) error`, `Pull(syncName, checkoutPath string) error`. The real one wraps `internal/sync` through `exec.Commander` (its `git` calls move onto the seam, with a timeout).
- **`GET /api/sync`** → `{configured, checkedAt, entries: [{name, project, branch, title, host, pushedAt, sessionId, state, live: {windowId}?, here: bool}]}`. Local-only by default (cheap, ETag'd); `?fetch=1` does the `git pull`, at most once a minute per server (a second caller gets the cached result and its `checkedAt`). States as in the table above, worked out by the server from the state file and `claude.ProjectsDirForPath`.
- **`POST /api/sessions/{windowID}/sync`** → push that window's live session, its sync name and path from the state row (`syncProjectName`'s rule, moved into `ops`). Answers 409 with `{choices: ["replace", "pull"]}` when the slot holds another session (`replaced`) and the request didn't say `replace: true`.
- **`POST /api/sync/{name}/pull`** → pull one entry into its checkout here. `name` must be one `/api/sync` listed; 404 otherwise. 409 when the local copy is newer (`localNewer`), with the times, never forced.
- **`POST /api/sync/{name}/open`** → `elsewhere`: create the worktree (the existing `CreateWorktreeAndLaunch` path, `NoSwitch`), pull, resume. Same busy-window 409s as the other launches.
- **One sync at a time**: a server mutex around push/pull/fetch (the repo is one git checkout). A second request while one runs gets 409 "a sync is running".
- **The TUI stays the source of truth for nothing here**: sync state isn't in the state file; the web reads the sync repo itself (read-only for status, and the same `sync.Push`/`Pull` the sidebar uses for actions). Two writers on the sync repo (TUI and web) are serialized by git's own index lock; the web's mutex only covers the web.

## Steps

1. **Status, read-only.** `Syncer.Status`, `GET /api/sync`, the chat chip (states only, tap = card) and the Sessions table column. Tests: the state rules on a temp sync repo with fixture metadata and transcripts with set mtimes (`current`/`ahead`/`behind`/`elsewhere`/`replaced`/none), the fetch rate limit, not-configured.
2. **Push.** `POST /api/sessions/{w}/sync`, the chip's Sync, the `replaced` confirm. Tests: the sync name and path come from the state row, the 409 + choices, a running sync → 409, a push error surfaced.
3. **Project page.** The checkout sync line, ⇅ marks, **Pull**, the auto-pull of missing sessions on open, "From other machines" with **Pull & open**.
4. **Synced sessions dialog**, the header link with its count.
5. **Docs**, and the headless check on both machine shapes (laptop with a live TUI; the GCP VM).

## Decisions

- **Setup stays in the CLI.** The web says how; it never shows, takes or stores the key.
- **States, not timestamps.** The server decides `current`/`ahead`/`behind`; the browser draws them.
- **Auto-pull only fills gaps** (as the TUI does); replacing an existing local copy is always a click.
- **A push that replaces another machine's session is always confirmed.**

## Open questions

- **Several sessions per checkout.** The one-slot limit is the biggest rough edge: syncing a second conversation in the same checkout throws away the first. Fixing it means a sync name per session (`project@branch/<session id>`) and a migration. Worth doing before or with this, or live with the confirm?
- **Push automatically?** E.g. when a session goes idle after a turn, or when it ends. Convenient for laptop → GCP hand-offs, but every turn becomes a `git push`. A per-machine setting (`[sync] auto_push = "on-end"`) is a natural later step.
- **"Continue on <machine>".** With the Machines list in the launcher, a session's card could offer "Continue on gcp": push here, then open gcp's project page where the session waits under "From other machines". Nice, but only after the basics.
