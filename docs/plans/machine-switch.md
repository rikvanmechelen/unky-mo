# Switching machines from the app, names and badges

**Status:** steps 1–4 built on main 2026-12-08 and checked in headless Chrome with two scratch machines (chip and badge on the three pages, light and dark, phone width; rename surviving a reload; "Open on start" going to the other machine, and falling back to this address when it's down). Step 5 is in `unky-mo-gcp`. Step 6 (device probes) is open. Builds on `pwa.md` (launcher, shell, IAP).

**Decided after the plan:** one "Open on start" machine, not a list. Badges have a color from a fixed set (`badge_color`: gray, blue, green, yellow, red, purple). `learnMachine` still moves `last` (the plan said only an explicit open should): with an explicit start machine, `last` is only the fallback, so changing it would have churned the existing behavior for nothing. `forwardDecision` answers `wait` while the start machine's search runs, and its `go` names the machine (`id`). The list now searches every machine when it's opened with `?stay`, so it shows which ones answer before one is picked.

## Goal

With an always-on GCP machine next to the laptop (`unky-mo-gcp`: behind IAP at a `run.app` URL, read-only credentials), I want to:

- **Get back to the launcher from any page** and open another machine, e.g. the GCP one, without retyping anything.
- **Choose which machine the app opens on start**, and keep the automatic reconnect for that choice.
- **Rename machines** in the launcher ("GCP" instead of the VM's hostname `unky-mo`).
- **See at a glance** that a machine is the read-only one, in the list and on its pages.

All from the web UI. Nothing here changes the TUI.

## What's in the way today

1. **No way back from the chat page.** The only "Machines" link is in the dashboard header (`index.html`). `chat.html` and `branch.html` have none, and the chat view is where the phone spends its time. (Inside the shell's frame, `embed.js` already turns any `/hub` link into `mo-machines`, so a link is all that's missing.)
2. **The app's own address always wins.** `forwardDecision` returns `own` whenever this address answers. `hub.last` only matters when it doesn't, and `learnMachine` resets `last` to the own machine on every start anyway. So the laptop-installed app opens the laptop every time it answers, whatever was chosen in the list.
3. **Names come from `hello.name`**, which is the hostname, and `learnMachine` overwrites the stored name on every probe. There's nowhere to keep a rename.
4. **A machine behind IAP can't be framed** (pwa.md "Behind a sign-in proxy"): IAP's cookie would be third-party. From the laptop-installed app, the GCP machine can only open top level or in a tab, which leaves the app.

Point 4 decides how the pieces fit together, so it comes first.

## Which install is "the app"

The two machines are not symmetric:

| Installed from | Opens the laptop | Opens GCP |
|---|---|---|
| the laptop's address (LAN IP / `.local`) | own address | leaves the app (tab / in-app browser): IAP can't be framed |
| the GCP `run.app` URL | in the shell's frame, when the laptop answers on this network | own address, from anywhere |

**Recommendation: make the `run.app` install the main app.** It's the stable origin pwa.md wanted ("a stable name"): it answers everywhere, its IAP cookie is first-party, and it frames the laptop with the shell we already have. The laptop install keeps working as it does today. Its switch to GCP is a top-level jump.

What this needs checked on devices (probe P1 below): the `run.app` origin is public, the laptop is a private address, so Chrome's **Local Network Access** applies. Expect a one-time "access devices on your local network" prompt for the probe fetches and the frame, and the iframe needs `allow="local-network-access"`. iOS Safari doesn't enforce LNA today as far as I know, but it has to be checked. If LNA blocks it, the GCP app falls back to "Open in a tab" for the laptop, like the reverse case.

## Design

### 1. A way back from every page

- A **machine chip** in the header of `index.html`, `chat.html` and `branch.html`: the machine's name (and badge, step 3), linking to `/hub?stay=1`. It replaces the dashboard's "Machines" text link. It also shows which machine you're on, which matters once switching is easy. The name comes from `/api/hub/hello`, fetched once per page (it's `no-store` and tiny).
- Framed, the click already becomes `mo-machines` (`embed.js`). Top level, it's a navigation to the launcher.
- **Manifest shortcut** (long-press on the app icon): `shortcuts: [{name: "Machines", url: "/hub?stay=1"}]`. That's a manifest change, so `mo_version` 1 → 2. Installed apps see the existing base warning until it's opened once from the install address (Android). iOS ignores shortcuts. A nice-to-have, not needed.

### 2. "Open on start": the launcher honors a chosen machine

- `mo.hub` gains `start: <machine id> | null`. `null` (the default) is today's behavior: own address first, then the last machine that answered.
- In the list, each machine row gets a **"Start here"** toggle (a star or radio). The chosen one shows "opens on start".
- `forwardDecision` gains `start`. In order:
  1. `stay` → stay.
  2. `start` is set, isn't the own machine, and `found[start]` answered → `go` / embed it.
  3. `own` answered → own (as today).
  4. `last` answered elsewhere → go (as today).
  5. Otherwise stay.
- `main()` therefore probes the `start` machine in parallel with the own address when `start` is another machine, instead of only when the own address is down. The own probe's answer is held until the `start` probe ends (≤ 2.5 s, usually much less on the LAN). Off the LAN, that's the cost of choosing a machine that isn't always reachable: at most 2.5 s more before the fallback opens. If that's too slow, a second step could remember "failed at this network" via `lastFail` and give it a short budget (≈ 800 ms) next time.
- A machine that needs a sign-in (`SIGNIN`) as `start`: from the app installed elsewhere it can't be framed, so it's not auto-opened (a navigation out of the app at every start would be worse). The list says "opens on start, but needs a sign-in here" and offers "Open in a tab".
- **Picking a machine in the list sets `last`**, and `learnMachine` stops moving `last` to the own machine. Only an explicit open does. That way "the machine I used last" means what it says.
- **Opening a machine that needs a sign-in** (GCP from the laptop install): "Open" does a top-level `location.assign(base + target)` rather than `window.open`. The standalone app shows it in its in-app browser with a way back. A browser tab simply moves there. "Open in a tab" stays as the second button.
- In the shell, the frame keeps working as today (`relocate` on `mo-lost`). `start` only affects what opens at launch.

### 3. Names and badges

Two layers, because some things are true of the machine and some are only what I call it on this device:

- **Server: `[web] name` and `[web] badge`** (config). `name` replaces the hostname in `hello` (default: the hostname, as today). `badge` is a short label (≤ 24 characters, letters, digits, spaces and `-`), e.g. `"read-only"`, sent as `hello.badge`. Both are additive fields: `HubProtocol` stays 1, and older launchers ignore `badge`. `unky-mo-gcp`'s `bootstrap-user.sh` writes `name = "GCP"` and `badge = "read-only"`, so every device sees it, including a fresh install.
  - `hello` is public (CORS `*`) on the LAN. A name and a badge are no more revealing than the hostname it already sends. Behind IAP it isn't public at all.
- **Launcher: rename on this device.** `mo.hub.machines[id].alias`, set from a "Rename" action on the row (inline text field, empty = back to the machine's own name). `learnMachine` keeps updating `name` from `hello` but never touches `alias`. The list shows `alias || name || id`. The badge is shown as a chip next to it.
  - Storage is per origin, so a rename made in the laptop-installed app doesn't show in the GCP-installed one. That's the main reason for the server-side `name`: set it once there, and renames are only needed for local taste.
- **Dashboard pages** show the server's `name` and `badge` in the machine chip (step 1). The chip can't show a launcher alias when top level (another origin's storage, or no shell). In the shell, `mo-auth` could pass the alias along so the frame shows it too. That's cheap but optional.
- **What "read-only" means here:** only a label. The GCP machine's read-only-ness lives in its credentials (read-only service account, read-only GitHub token), not in mo. The sessions there must stay fully interactive to be useful (answering questions, permission prompts), so a mo-level "refuse writes" mode would block exactly what that machine is for. It's not planned. If a "no destructive actions from this device" mode is wanted later, it would have to be enforced server side (a `[web]` flag checked in the handlers), never by a client-side mark, since the client mark protects nothing.

## Steps

1. **Machine chip + way back.** `[web] name` / `badge` in config (validated), `HubInfo.Badge`, `hello` fields. A small `machine-chip` script used by the three pages (fetches hello, renders name + badge, links `/hub?stay=1`). Replace the dashboard's "Machines" link.
   - Tests: Go: hello with and without name/badge, an invalid badge rejected at config load. Node: chip rendering helper (name fallback to hostname, badge escaping via `textContent`). Headless Chrome: each page shows the chip; framed, the chip opens the shell's list.
2. **Rename and badge in the launcher.** `alias` in `mo.hub` (`renameMachine(hub, id, alias)`), `learnMachine` leaves it alone, `displayName(m)`, badge chip in the row. `CORE_RELEASE` 5 → 6 (`TestCoreReleaseTable`).
   - Tests (`hub_model.test.js`): alias survives `learnMachine`, empty alias clears, `displayName` order, alias trimmed and capped.
3. **Open on start.** `start` in `mo.hub`, the "Start here" toggle, `forwardDecision` with `start`, `main()` probing `start` alongside the own address, explicit-open sets `last`, top-level open for sign-in machines. Core release bump (same release as step 2 if shipped together).
   - Tests: `forwardDecision` table (start up / down / sign-in / equals own / stay), `learnMachine` no longer moving `last`, the parallel probe with fake timers (own answers first but start wins within its timeout; start times out and own opens).
4. **Manifest shortcut** (optional): `shortcuts`, `mo_version` 2. Check the base warning shows and clears as pwa.md step 5 describes.
5. **unky-mo-gcp:** `bootstrap-user.sh` writes `name` / `badge`; `docs/unky-mo-changes.md` gets a row. Install the app from the `run.app` URL on the phone, set the laptop as "Start here".
6. **Device probes:**
   - **P1 (LNA):** the `run.app` app on Android Chrome probing and framing the laptop on the home LAN: is there a prompt, does `allow="local-network-access"` on the iframe suffice, does the permission stick. Same on iOS Home Screen.
   - **P2:** "Start here" = laptop, off the LAN: the GCP dashboard opens within ~3 s.
   - **P3:** from the laptop install, "Open" on GCP: the in-app browser shows IAP's sign-in, then the dashboard, and there's a way back.

## Decisions

- **The `run.app` install is the recommended main app**; the laptop install isn't removed or changed.
- **Badges are labels, not permissions.** No mo-level read-only mode.
- **Server name over local rename** for anything that should be the same on every device; local alias for the rest.
- **No new protocol version:** `hello` only gains optional fields.

## Open questions

- Is one "Start here" machine enough, or do you want an ordered list ("laptop if it answers, else GCP, else …")? One choice plus the existing fallback covers two machines. A list is a small change in `forwardDecision` if a third machine shows up.
- Should the badge get a color (e.g. a calm tone for read-only, a warm one for "prod")? That means a fixed set of badge kinds instead of free text.
- If P1 shows LNA blocks the frame from `run.app`, is "Open in a tab" for the laptop acceptable from the GCP app, or is the laptop install then still the main one at home?
