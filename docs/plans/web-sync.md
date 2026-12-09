# Session sync in the web

**Status:** 2026-12-08. **All eight remaining steps built** (see each step's "Built" note). Before that: the multi-session fix (one directory per session, below), and the chat view's **Session sync** section at the bottom of the Files panel plus a colour-coded mark on its rail tab, with Sync and Pull. Checked headless on a real sync repo (push, changed since, pull) and with canned answers for the states a second machine causes. Not built yet: the dashboard column, the project page and the "Synced sessions" dialog (UI sections 2-4).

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

Eight steps, each shippable alone. **Continuing a session on another machine is the main use case** (decided 2026-12-08), so after the groundwork (steps 1–3) it comes next, as step 4; the views that only show sync state follow. Pruning is **automatic** (decided the same day).

### Step 1: sync's git calls get a timeout (fixes what's built)

`internal/sync` runs `git pull` / `git push` with a bare `exec.Command` and no timeout. From the TUI that only stalls a goroutine; from the web it now holds `syncState.busy`, so a hung `git push` (a network that drops, an SSH prompt) blocks every sync on that server until it's restarted.

- **Built:** `gitRun` goes through `moexec.Commander` (the package's `commander`) with a **60 s timeout** (`gitTimeout`; the Commander's `WaitDelay` kills a child that ignores it). `TestGitRunTimesOut` runs it against a command that never returns.
- **Changed from the first draft:** no `GIT_TERMINAL_PROMPT` / `GIT_SSH_COMMAND`: the Commander can't pass environment variables, and forcing `core.sshCommand` would override a machine's own SSH setup. The timeout bounds a prompt as well. `mo sync init`'s clone keeps its plain `exec.Command`: it's CLI-only and shows git's progress and prompts on purpose.

### Step 2: one status for the whole machine, `GET /api/sync`

Steps 4–7 all need "every synced session, and where it stands here", not just one window's checkout. Build it once.

- **Mapping a sync name to a checkout here**, the TUI's rule (`autoSyncPull`'s `pathFor`): `project` → that project's path (`ProjectLister`), `project@branch` → the worktree on that branch (`WorktreeReader.ListBranches`). No checkout → `elsewhere`. Cached per project with the worktree list's existing TTL.
- **`GET /api/sync[?fetch=1]`** → `{configured, checkedAt, fetchError, entries: [{name, project, branch, sessionId, title, host, pushedAt, state, here: bool, windowId?}]}`, newest push first. `state` adds `elsewhere` to the per-window states; `windowId` is set when the session is live in a window here (from the state file), so the browser can link straight to its chat. ETag'd: unchanged answers are a 304.
- `handleSyncStatus` (per window) becomes a filter over the same computation, so the states can't disagree between views.
- **Built** (`handleSyncAll`, `syncEntries`, `syncCheckouts`; the fetch and its limit shared through `syncSessions`). Tests: the mapping (main checkout, a worktree, a branch with no worktree, a project not on this machine), `elsewhere`, a missing local copy as `behind`, `windowId` for a live session, one fetch a minute across both endpoints, not set up. **Not done:** the ETag/304 and caching the branch list; each poll lists the branches of the projects that have synced sessions (one `git` call each), cheap enough for a 15 s poll.

### Step 3: resume from the chat page

Needed by the Files panel's Pull ("pulled, now what?") and by steps 4 and 6.

- `POST /api/windows/{w}/sessions` takes `resume_id`, with the project launch's checks: the id's shape, the transcript must exist in the window's checkout (`History.TranscriptExists`), a session already live elsewhere is a 409 pointing at its window.
- `startSession`, `chooseMode` and `chatURL` move from `app.js` to `common.js`, so the chat page gets the same busy-window menu (switch / park and resume / alongside) as the dashboard. `globals.test.js` guards the move.
- The Files panel's other sessions get **Resume** once they're here (`current` or `ahead`, not live), and Pull turns into Resume after it succeeds.
- **Built.** `startSession`, `chooseMode` and `chatURL` went to `actions.js` (both pages load it, and it has `showDialog`) rather than `common.js`. Tests: `TestWindowLaunchResume` (alongside the live session, the already-running one handed back with nothing started, a bad id → 400, not in the checkout → 404), `syncOthers` offering Resume. Headless: Resume sends `resume_id` to the window launch and a busy window gets the dashboard's menu.

### Step 4: continue on another machine

The everyday case: a conversation started on the laptop, continued on the GCP machine from the phone (or the other way round). Today that's: sync on one, find the session on the other, pull, resume. This makes it one action on each side, and the second side doesn't depend on the browser getting there.

**On the machine you're leaving** (the chat view's Session sync section, and the project page's row menu):

```
SESSION SYNC                                checked 1m ago   Check now
⇅ Synced · 2h ago                                          [Sync again]
[Continue on gcp ▾]
```

- **Continue on…** lists the other machines the app knows (the launcher's list, `mo.hub`: names and aliases from the machine switcher), the one used last first. Machines that don't run sync can't be told apart from here; the target says so when it opens (below).
- Picking one: a dialog with the one decision that matters:

  ```
  ┌──────────────────────────────────────────────┐
  │ Continue "Fix login" on gcp?                 │
  │ It's synced now and opens there.             │
  │                                              │
  │ [Cancel]  [Keep it running here]             │
  │           [Stop it here and continue]        │
  └──────────────────────────────────────────────┘
  ```

  Stopping here is the default: two copies running on two machines diverge, and the next sync of either one would be "changed since" on both sides. Keeping it running is for a read-only look on the other side.
- Then: **push with a hand-off** (below), stop the session here if asked (the existing stop path), and **go to the target**: `/hub?machine=<id>&next=/continue?name=<sync name>&session=<id>`, through the launcher, which finds the machine's address (and its sign-in, for the GCP machine behind IAP) as for any machine switch. Inside the installed app's frame the page asks the shell instead (`mo-continue` message, like `mo-machines`), since the machine list lives in the shell's origin.

**The hand-off is part of the synced session.** `SessionMeta` gains optional fields, ignored by older mo versions (unknown JSON fields):

- `machine`: the pushing machine's id (`web.MachineID`, the one `hello` reports), so "from …" can use the machine's name from the launcher rather than the hostname.
- `handoff_to` + `handoff_at`: the machine asked to continue it.

A hand-off is cleared by the next push of that session (from anywhere), or when the target pulls it.

**On the machine you're arriving at:**

- **`/continue?name=…&session=…`**: a page (not an action: a GET never writes) that fetches the sync repo and shows what will happen, with one button:

  ```
  Continue "Fix login" from laptop
  unky-mo · feat/login · synced 1 min ago
  Checkout here: ~/workspace/unky-mo.worktrees/feat-login   (or: "a new worktree for feat/login")
                                                   [Continue here]
  ```

  **Continue here** = `POST /api/sync/continue {name, sessionId}`: the server checks the entry is in its listing; finds the checkout (`GET /api/sync`'s mapping) or creates the worktree (fetching the branch when it's only on the remote, as the reviewer view does; a branch on neither machine's remote → 404 "the branch isn't on this machine's remote"); pulls the session (never over a newer local copy: 409 with "the copy here changed after it was pushed", and Open chat for the local one); resumes it through the existing launch path (`NoSwitch`, the busy-window 409s and their menu as usual); then opens its chat. Any failure after the worktree exists leaves it (with a message saying so) rather than removing work. `POST /api/sync/open` (step 6's Pull & open) is the same call without a hand-off.
- **A hand-off waits for you even if the browser never got there**: the dashboard shows a banner above Sessions for hand-offs addressed to this machine: "laptop handed you **Fix login** · 3 min ago [Continue] [Dismiss]". Dismiss clears it here only (a local list of dismissed hand-offs; the synced session is untouched). The machine chip's badge and the step 7 overview's "Waiting for you" count them too.
- **Sync not set up on the target**: the `/continue` page says so with the commands to run; nothing is lost, the session is in the repo.
- **Push notification** (optional, later): the target machine can push a "laptop handed you Fix login" notification to its subscribed devices when a fetch finds a new hand-off for it, through the existing Web Push. Useful when you put the laptop away and pick up the phone.

**Built** (2026-12-08). Checked end to end with two scratch machines sharing one bare sync remote, the second with an isolated tmux server and a stand-in agent: A's Continue on… pushed with a hand-off, the launcher took the browser to B's `/continue`, Continue here pulled the session, cleared the hand-off and resumed it in B's tmux, landing on its chat; a hand-off pushed without the browser jump showed in B's dashboard banner, Dismiss hid it for good on that device. Found on the way and fixed:
- **sync's push never caught up with the remote**, so any push after another machine's was rejected (older than this work, but hand-offs make it the common case). `commitAndPush` now rebases on the remote and pushes again; on the same session's files the push being made wins (`pull --rebase -X theirs`: in a rebase "theirs" is the local commits). `TestPushCatchesUpWithTheRemote`, `TestPushOfTheSameSessionFromTwoMachinesTheLastWins`.
- **Continue here checked the session id only at the launch**, after the worktree, pull and hand-off were done: it's checked first now (`TestContinueHereChecksTheIDFirst`).
- The frame's side (`mo-machine-list`, `mo-open` through the installed app's shell) is unit-tested (`embed.test.js`'s `ask`, `hub_model.test.js`'s `frameMessage`/`machineList`), not run in a real shell.

**Fixed after use (2026-12-09): "Continue on…" said there were no other machines.** Its list came only from the launcher's storage for the page's own address (or from the installed app's shell, which an older launcher never answers, after a 3 s wait). Now each machine records itself in the sync repo (`sync.RegisterMachine`: id, name, addresses, in an encrypted `machines/` file that session readers and older versions skip); every page tells its server the address it was loaded from (`POST /api/sync/here`), so a sign-in proxy's public URL is in there too. "Continue on…" merges the launcher's machines (its names first) with `GET /api/sync/machines` (`mergeMachines`), asks the shell for at most 1.5 s, and passes the target's addresses to the launcher (`/hub?machine=&next=&addr=`, `mo-open`'s `addrs`), which adds them as candidates (`addCandidates`, core release 9) and, as always, sends nothing to one before its hello names the machine. The button shows a spinner and what it's doing ("Looking for machines…", "Syncing…", "Opening …"); in a frame whose shell doesn't act within 4 s it says the hand-off is pushed and what to do. Checked from a fresh browser whose launcher knew no machine: the other machine came from the sync repo and its `/continue` opened.

**Tests:** Go: the new meta fields round-trip and an older reader's JSON still parses; push with a hand-off, the hand-off cleared by a later push and by the target's pull, prune keeping a pending hand-off; `/api/sync/continue` (not listed → 404, checkout found vs worktree created, branch fetched or missing, `ErrLocalNewer` → 409, the launch's 409s passed through, success → window id); the dashboard banner's list (only hand-offs to this machine, dismissed ones out). Node: the machine list for "Continue on…" (this machine left out, last used first, aliases), the `mo-continue` frame message accepted only from the frame. Headless, with two scratch machines sharing one bare sync remote (as the launcher was tested): continue from A, land on B's `/continue`, resume; and the banner on B when the browser jump is skipped.

### Step 5: the dashboard's Sessions table

- A narrow **sync column** after Branch: the icon in its state colour, with the push's age ("2h"), from `GET /api/sync` matched on each row's `session_id`. Nothing for a session that was never synced, so the column stays quiet until sync is used.
- Tapping it: **ahead** or never synced → push (`POST /api/sessions/{w}/sync`), with the button in its busy state; **current** → a small popover (pushed from where, when, "Sync again"); **behind** → the popover says to stop the session to pull, as the Files panel does.
- Polled with the dashboard's state poll but at most every 15 s (local, cheap), and `?fetch=1` when the page comes to the front, at most every 2 minutes.
- On a phone the column shrinks to the icon.
- **Built** (`syncCell` in `sync.js`, `syncCellFor` in `app.js`): never synced shows a faint icon (tap = sync), so the column only stays empty when sync isn't set up. The details are a dialog rather than a popover. Tests: `syncCell` for each state. Headless: the column on a synced session, its details dialog.

### Step 6: the project page

- **Each checkout's sessions** get the sync icon in their state colour next to the title, for the live and recent rows (`GET /api/sync` filtered on the checkout's sync name, matched on session id), plus synced sessions that aren't in the recent list (older than its five, or pulled but never resumed) as extra rows: "⇅ Index the archive · gcp · 10m · newer than here [Pull]".
- **Pull** on `behind`, **Resume** on anything here and not live.
- **From other machines**: a group under the checkouts for `elsewhere` entries of this project, one row per session (several per branch now): "feat/search · Index the archive · gcp · 10m [Pull & open]".
- **Pull & open** = `POST /api/sync/open` (built in step 4) for an `elsewhere` entry.
- **Opening the project page pulls the sessions missing here**, the TUI's `autoSyncPull`: only ones with a checkout here and no local copy, never over an existing one. `POST /api/sync/fill {project}` (a POST: it writes transcripts), once per page open, rate-limited like a fetch.
- **Built.** Pull & open is `POST /api/sync/continue` (step 4's "Continue here"; no separate `/open`); Pull on the page is `POST /api/sync/pull` (any listed session with a checkout here, never a running one, never over a newer copy); the fill is `POST /api/sync/fill`, once a minute per project. Tests: `TestSyncPullAny`, `TestSyncPullAnyRefusesALiveSession`, `TestSyncFill` (only missing copies with a checkout here, once a minute); Node: `checkoutSync`, `elsewhereRows`. Headless on the second scratch machine: opening the project pulled the session it lacked, every synced row got its mark; the "From other machines" block drawn from an added entry.

### Step 7: the "Synced sessions" overview

- A **Sync** link in the dashboard header, next to the machine chip and Devices, with a count badge for what's waiting (`behind` + `elsewhere`), from the same `GET /api/sync` the Sessions column polls.
- It opens a dialog (a full page on a phone) grouped by what needs doing, as sketched under UI section 4: **Waiting for you**, **Not synced since they changed**, **Up to date**. Each row's action goes to the right place: Open chat (live here), Resume, Pull, Pull & open, Sync.
- **Not set up**: the commands to run, nothing to click.
- **Built** (`openOverview` in `app.js`, `overviewGroups`/`waitingCount` in `sync.js`). Resume and Pull & open both go through "Continue here" (`POST /api/sync/continue`), which finds the main checkout's branch for a session synced under the bare project name. A session newer elsewhere but running here waits with Open chat, and isn't counted in the badge. Tests: `overviewGroups` (groups, actions, newest first), `waitingCount`. Headless: the link's badge, the dialog's groups and actions, on desktop and full screen on a phone.

### Step 8: removing and pruning

Every pushed session now stays in the sync repo until someone removes it.

- **`sync.Remove(name, sessionID)`**: `git rm` its directory (and the same session's legacy directory, if any), commit ("sync update", no names), push. Removing never touches local transcripts.
- **CLI**: `mo sync remove <name> <session-id>`, and `mo sync prune [--keep N] [--older-than 30d] [--dry-run]`, printing what it removes, for a clean-up by hand.
- **Web**: **Remove from sync** on the overview's rows (and the project page's synced-only rows), behind a confirm ("removes it from the sync repo for every machine; the copy here stays"), same 409-and-choices shape as the web's other destructive actions.
- **Automatic pruning, on by default.** Every push prunes, in the same commit:
  - the pushed session's checkout to its **newest 10** sessions (`[sync] keep_per_checkout`, 0 = keep all),
  - and anything in the repo **older than 90 days** (`[sync] max_age_days`, 0 = never).
  - **Never pruned:** the session being pushed, and a session with a pending hand-off (step 4) younger than the age limit: someone asked for it to be continued.
  - The push's result says what it pruned ("synced; removed 2 old sessions"), so it's never silent: the TUI's status line, the CLI's output and the web's Sync result show it.
- Tests: `Remove` and prune on a real repo (the legacy directory too, other checkouts untouched by the per-checkout limit, `--dry-run` writing nothing), auto-prune on push (the limit, the age, the pushed session and a pending hand-off kept, 0 turning each off), the web's confirm and 409.
- **Built.** `sync.PushWith` prunes and returns `PushResult.Pruned`; `Remove`, `Prune`; `Limits` from `[sync] keep_per_checkout` / `max_age_days` (`config.SyncConfig`: unset = 10 / 90, 0 = off). The web's push answers `{"pruned": n}` and the Session sync section says it; the sidebar's status says "synced X (removed N old)"; `mo sync push` lists them. `POST /api/sync/remove` (409 + `["remove"]` until confirmed), Remove on the overview's rows. Headless: removing a session from the overview took it out of the repo and left the local copy.

### Order and size

| Step | Touches | Size |
|---|---|---|
| 1. Git timeouts | `internal/sync`, callers | small |
| 2. `GET /api/sync` | `handlers_sync.go` | medium |
| 3. Resume from chat | `handlers_launch.go`, `common.js`, `sync.js` | small |
| 4. Continue on another machine | `internal/sync` (meta), `handlers_sync.go`, `sync.js`, a `/continue` page, the dashboard banner, `embed.js`/`hub.js` (`mo-continue`) | large |
| 5. Sessions column | `app.js`, CSS | small |
| 6. Project page | `handlers_sync.go`, `app.js` | medium (Pull & open comes from step 4) |
| 7. Overview dialog | `app.js` (or `sync-overview.js`), CSS | medium |
| 8. Remove and auto-prune | `internal/sync`, `cmd/mo/sync.go`, config, web | medium |

Steps 1–4 in order deliver the main use case. 5–8 can follow in any order; 8 should land soon after 4, since every hand-off adds sessions to the repo.

## Decisions

- **Setup stays in the CLI.** The web says how; it never shows, takes or stores the key.
- **States, not timestamps.** The server decides `current`/`ahead`/`behind`/`elsewhere`; the browser draws them, in the same colours everywhere (green, amber, blue, grey).
- **Auto-pull only fills gaps** (as the TUI does); replacing an existing local copy is always a click, and never the session running in that window.
- **Removing from sync is always confirmed**, and never touches a local transcript.
- **Pruning is automatic** (on every push: newest 10 per checkout, nothing older than 90 days, both configurable), never prunes the pushed session or a pending hand-off, and always says what it removed.
- **Continuing on another machine is the main use case.** The hand-off is recorded in the synced session, so the target shows it even when the browser jump fails; stopping the session on the machine you leave is the default.

## Open questions

- **Push automatically?** E.g. when a session ends, or goes idle after a turn. With "Continue on…" covering the deliberate hand-off, this is only for keeping a copy safe. A per-machine setting (`[sync] auto_push = "on-end"`) after step 8, if still wanted.
- **The phone as the go-between.** From the phone, the chat view of the laptop's session could offer "Continue on gcp" too (it's the same page, served by the laptop). That works as designed when the phone can reach both machines; on cellular only the GCP machine answers, so the push happens on the laptop only while the phone still reaches it. Worth a probe once step 4 is built.
