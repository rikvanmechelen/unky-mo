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

## Server (as built)

- **`Syncer`** (`deps.go`, mocked): `Configured`, `Sessions(fetch)`, `Push(name, path, session)`, `Pull(name, session, path)`, `Transcript(path, session)` (the local copy's mtime), `Hostname`. The real one wraps `internal/sync`.
- **`GET /api/sessions/{w}/sync[?fetch=1]`**: the window's checkout (sync name from the window name, `tmux.SyncName`): `{configured, name, live: {sessionId, state, host, pushedAt}, sessions: [...], checkedAt, fetchError}`. `?fetch=1` pulls the sync repo at most once a minute.
- **`POST /api/sessions/{w}/sync`**: push the window's live session. **`POST /api/sessions/{w}/sync/pull`** `{sessionId}`: pull a session the listing has for this checkout; never the window's own live one; `ErrLocalNewer` → 409.
- **One push, pull or fetch at a time** (`syncState.busy`, 409 otherwise). The TUI and the sidebar write the same repo; git's own index lock is all that orders them against the web.

## Remaining work

Seven steps, each shippable alone, in this order: the first fixes a real risk in what's built, the next ones reuse one shared piece, the last ones need the earlier ones.

### Step 1: sync's git calls get a timeout (fixes what's built)

`internal/sync` runs `git pull` / `git push` with a bare `exec.Command` and no timeout. From the TUI that only stalls a goroutine; from the web it now holds `syncState.busy`, so a hung `git push` (a network that drops, an SSH prompt) blocks every sync on that server until it's restarted.

- `gitRun` goes through `moexec.Commander` (the repo's rule for shell-outs) with a **60 s timeout** and `WaitDelay`, and `GIT_TERMINAL_PROMPT=0` plus `GIT_SSH_COMMAND="ssh -o BatchMode=yes"` so git never waits on a prompt nobody sees.
- The package takes a `Commander` the way `internal/github` does: `sync.New(cmd)` with methods replacing the package functions, the package functions kept as thin wrappers over the default one, so `cmd/mo/sync.go`, the TUI and the sidebar change one line each.
- Tests: a mock `Commander` checks the argv and env of pull/push/commit; a command that never returns gives a timeout error and `busy` is released (the web's `TestSyncOneAtATime` gets a sibling where `Push` blocks past its deadline).

### Step 2: one status for the whole machine, `GET /api/sync`

Steps 3–6 all need "every synced session, and where it stands here", not just one window's checkout. Build it once.

- **Mapping a sync name to a checkout here**, the TUI's rule (`autoSyncPull`'s `pathFor`): `project` → that project's path (`ProjectLister`), `project@branch` → the worktree on that branch (`WorktreeReader.ListBranches`). No checkout → `elsewhere`. Cached per project with the worktree list's existing TTL.
- **`GET /api/sync[?fetch=1]`** → `{configured, checkedAt, fetchError, entries: [{name, project, branch, sessionId, title, host, pushedAt, state, here: bool, windowId?}]}`, newest push first. `state` adds `elsewhere` to the per-window states; `windowId` is set when the session is live in a window here (from the state file), so the browser can link straight to its chat. ETag'd: unchanged answers are a 304.
- `handleSyncStatus` (per window) becomes a filter over the same computation, so the states can't disagree between views.
- Tests: the mapping (main checkout, a worktree, a branch with no worktree, a project that doesn't exist here), `elsewhere`, `windowId` for a live session, the shared rate limit (a fetch from either endpoint counts), the 304.

### Step 3: resume from the chat page

Needed by the Files panel's Pull ("pulled, now what?") and by step 5.

- `POST /api/windows/{w}/sessions` takes `resume_id`, with the project launch's checks: the id's shape, the transcript must exist in the window's checkout (`History.TranscriptExists`), a session already live elsewhere is a 409 pointing at its window.
- `startSession`, `chooseMode` and `chatURL` move from `app.js` to `common.js`, so the chat page gets the same busy-window menu (switch / park and resume / alongside) as the dashboard. `globals.test.js` guards the move.
- The Files panel's other sessions get **Resume** once they're here (`current` or `ahead`, not live), and Pull turns into Resume after it succeeds.
- Tests: the window launch with `resume_id` (shape → 400, not in the checkout → 404, live elsewhere → 409, busy window → the choices, success reaching `SessionOps` with the id), `syncOthers` offering Resume.

### Step 4: the dashboard's Sessions table

- A narrow **sync column** after Branch: the icon in its state colour, with the push's age ("2h"), from `GET /api/sync` matched on each row's `session_id`. Nothing for a session that was never synced, so the column stays quiet until sync is used.
- Tapping it: **ahead** or never synced → push (`POST /api/sessions/{w}/sync`), with the button in its busy state; **current** → a small popover (pushed from where, when, "Sync again"); **behind** → the popover says to stop the session to pull, as the Files panel does.
- Polled with the dashboard's state poll but at most every 15 s (local, cheap), and `?fetch=1` when the page comes to the front, at most every 2 minutes.
- On a phone the column shrinks to the icon.
- Tests (Node): the column's cell for each state, matching rows by session id. Headless: the column, a push from it.

### Step 5: the project page

- **Each checkout's sessions** get the sync icon in their state colour next to the title, for the live and recent rows (`GET /api/sync` filtered on the checkout's sync name, matched on session id), plus synced sessions that aren't in the recent list (older than its five, or pulled but never resumed) as extra rows: "⇅ Index the archive · gcp · 10m · newer than here [Pull]".
- **Pull** on `behind`, **Resume** on anything here and not live.
- **From other machines**: a group under the checkouts for `elsewhere` entries of this project, one row per session (several per branch now): "feat/search · Index the archive · gcp · 10m [Pull & open]".
- **Pull & open** = `POST /api/sync/open {name, sessionId}`: the server checks the entry is in its listing and `elsewhere`; creates the worktree on that branch (fetching the branch first when it's only on the remote, as the reviewer view does; a branch on neither → 404 "the branch isn't on this machine's remote"); pulls into the new worktree; resumes there through the existing launch path (`NoSwitch`, busy-window 409s as usual). Any failure after the worktree exists leaves it (with a message saying so) rather than removing work.
- **Opening the project page pulls the sessions missing here**, the TUI's `autoSyncPull`: only ones with a checkout here and no local copy, never over an existing one. `POST /api/sync/fill {project}` (a POST: it writes transcripts), once per page open, rate-limited like a fetch.
- Tests: Go for `/api/sync/open` (not listed → 404, not `elsewhere` → 409, branch only on the remote fetched, neither → 404, the pull before the launch, the launch's 409s passed through) and `/api/sync/fill` (only missing ones, only with a checkout, never over a local copy); Node for the row building; headless for the page.

### Step 6: the "Synced sessions" overview

- A **Sync** link in the dashboard header, next to the machine chip and Devices, with a count badge for what's waiting (`behind` + `elsewhere`), from the same `GET /api/sync` the Sessions column polls.
- It opens a dialog (a full page on a phone) grouped by what needs doing, as sketched under UI section 4: **Waiting for you**, **Not synced since they changed**, **Up to date**. Each row's action goes to the right place: Open chat (live here), Resume, Pull, Pull & open, Sync.
- **Not set up**: the commands to run, nothing to click.
- Tests: Node for the grouping and the count; headless for the dialog, its actions and the phone layout.

### Step 7: removing and pruning

Every pushed session now stays in the sync repo until someone removes it.

- **`sync.Remove(name, sessionID)`**: `git rm` its directory (and the same session's legacy directory, if any), commit ("sync update", no names), push. Removing never touches local transcripts.
- **CLI**: `mo sync remove <name> <session-id>`, and `mo sync prune [--keep N] [--older-than 30d] [--dry-run]` per checkout (default: keep the newest 10 per checkout, drop anything older than 90 days), printing what it removes.
- **Web**: **Remove from sync** on the overview's rows (and the project page's synced-only rows), behind a confirm ("removes it from the sync repo for every machine; the copy here stays"), same 409-and-choices shape as the web's other destructive actions.
- **Automatic pruning: off by default.** `[sync] keep_per_checkout = N` in the config makes a push prune that checkout to its newest N. Deleting another machine's work as a side effect of a push is the kind of surprise that's better opted into (open question below).
- Tests: `Remove` and prune on a real repo (the legacy directory too, the other checkouts untouched, `--dry-run` writing nothing), the web's confirm and 409, the config's auto-prune on push.

### Order and size

| Step | Touches | Size |
|---|---|---|
| 1. Git timeouts | `internal/sync`, callers | small |
| 2. `GET /api/sync` | `handlers_sync.go` | medium |
| 3. Resume from chat | `handlers_launch.go`, `common.js`, `sync.js` | small |
| 4. Sessions column | `app.js`, CSS | small |
| 5. Project page | `handlers_sync.go`, `app.js` | large |
| 6. Overview dialog | `app.js` (or `sync-overview.js`), CSS | medium |
| 7. Remove and prune | `internal/sync`, `cmd/mo/sync.go`, web | medium |

Steps 1–3 are worth doing together; 4–7 can follow in any order after step 2.

## Decisions

- **Setup stays in the CLI.** The web says how; it never shows, takes or stores the key.
- **States, not timestamps.** The server decides `current`/`ahead`/`behind`/`elsewhere`; the browser draws them, in the same colours everywhere (green, amber, blue, grey).
- **Auto-pull only fills gaps** (as the TUI does); replacing an existing local copy is always a click, and never the session running in that window.
- **Removing from sync is always confirmed**, and never touches a local transcript.

## Open questions

- **Auto-prune default.** Off (as planned), or keep the newest 10 per checkout from the start? Off means the repo grows until someone runs `mo sync prune`; on means a push can quietly remove a session another machine pushed weeks ago.
- **Push automatically?** E.g. when a session ends, or goes idle after a turn. Convenient for laptop → GCP hand-offs, but every turn becomes a `git push`. A per-machine setting (`[sync] auto_push = "on-end"`) after step 7.
- **"Continue on <machine>".** With the Machines list in the launcher, a session could offer "Continue on gcp": push here, then open gcp's project page where it waits under "From other machines". After step 5.
