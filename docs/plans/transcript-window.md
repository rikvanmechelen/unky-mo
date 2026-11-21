# A windowed transcript in the chat view

Typing in the composer lags on long sessions (`kids_com [firmware]`, noticed
2026-11-20). The chat view keeps the whole active branch in the DOM: the
largest kids_com transcript is 72 MB / 8,426 lines, with 944 tool calls, 331
text replies and 4 compactions, every one of them a mounted row with its
(hidden) diff, highlighted command and markdown. Each keystroke runs
`autosize()` (`chat.js`), which sets `height: auto` and reads `scrollHeight`,
a forced layout in the flex column the transcript shares. While Claude works,
every live line also reads the transcript's `scrollHeight` (`isPinned`), so
there is always layout work pending for that read to flush.

The fix: keep about the **last 500 rows** in the DOM. Build older rows ahead
of the reader as they scroll up, and release them again when they scroll
back down.

## What we're building on

- `createTranscriptView` already keeps every parsed line in `messages` and
  the tree in `nodes`, and `rerenderActiveBranch()` rebuilds the DOM from that
  data. The DOM is never the only copy of the conversation, so releasing
  rows loses nothing.
- Rows are the transcript's top-level children: `.msg-user`,
  `.msg-assistant`, `.msg-system`, `.tool-card`, fold rows and envelope cards.
  Claude Code writes one content block per assistant line, so one line is
  almost always one row.
- What a row depends on beyond its own line:
  - a tool card is filled by a later `tool_result` line (`fillToolResult`
    looks it up in `toolCards`);
  - the "preview" (the newest diff/output auto-opened, `previewToolCard`)
    assumes cards are rendered oldest first, with `seq` from a running
    counter (`cardSeq`);
  - `applyBashChange` decorates Bash cards once `bashChanges` knows them, and
    `bashChanges.subscribe` walks every card;
  - `subagents.decorateCard` keeps a card's status line in its own map (it
    already drops cards that are no longer connected);
  - `reveal(uuid)` (the Overview's "jump to turn") looks the prompt up in the
    DOM.
- `pendingHighlights` is a `WeakMap`, so released nodes don't leak through it.
- Three views use `createTranscriptView`: the chat, the subagent dialog
  (`subagents.js`) and the queued-messages dialog. The window applies to all
  three. The queued view is always tiny, so for it the window never matters.

## Decisions

- **Unit: a step.** A step is one renderable line on the active branch, plus
  the `tool_result`-only lines that fill its cards. It renders by itself, in
  any order: its results are found through a `toolUseId → result line` index
  instead of arriving next in the stream. A step usually makes one row, and an
  assistant line with N blocks makes N.
- **Each step renders into a `display: contents` wrapper** (`.t-step`,
  `data-step=i`), so the transcript's flex `gap` and every row style stay as
  they are, while a step's rows can be built off-DOM and later removed in one
  go. Positions are read from the wrapper's first and last element child,
  since `display: contents` has no box of its own.
- **Window sizes** (constants in `transcript-window-model.js`, tuned in step 5):
  - `TAIL_ROWS = 500`: what's mounted when you're at the bottom;
  - `LOAD_AHEAD = 3` viewports: start building when the top edge of what's
    mounted is closer than this, or when the scroll speed would reach it
    within `LOAD_LEAD_MS = 700`;
  - `RELEASE_BEYOND = 6` viewports: rows further than this from the viewport
    are released. The gap between 3 and 6 is the hysteresis that stops a
    back-and-forth scroll from building and releasing the same rows;
  - `MAX_ROWS = 1500`: the most ever mounted. Scrolling up far releases the
    *bottom* too, so the DOM stays bounded however far back you read.
- **The scrollbar grows as you scroll up**, as in Slack or iMessage. No spacer
  sized from remembered heights: those go stale whenever the width changes
  (rotation, rails, the Overview), and the spacer would be a second source of
  truth about where things are.
- **Scroll position is kept by hand.** `overflow-anchor: none` on the scroller.
  After a prepend or a removal above the viewport, `scrollTop` is shifted by
  the `scrollHeight` difference in the same task. Safari has no
  `overflow-anchor` at all, and Chrome's automatic anchoring on top of a manual
  shift would move things twice.
- **No `content-visibility: auto` on rows.** Its estimated sizes change when a
  row first renders, and without browser anchoring that change would move the
  page. Windowing does the same job without the estimates.
- **What's lost:** the browser's find-in-page (Ctrl+F) only searches mounted
  rows. A `<details>` paste you opened comes back closed after a release; a
  tool card you opened comes back open (step 1). A search box over `messages`
  can replace Ctrl+F later if it's missed.

## Steps

0. Quick wins for typing, independent of windowing: contain the transcript,
   cheaper autosize, debounced draft save.
1. Step model and per-step rendering, with everything still mounted (a
   refactor that leaves behavior unchanged).
2. Mount only the tail on replay and on a branch switch; load older steps when
   the top comes into view, keeping the scroll position.
3. Predictive loading: scroll speed, chunks built in idle time, iOS momentum.
4. Release: above when scrolling down, below when scrolled far up, plus "Jump
   to latest" and live lines while the bottom isn't mounted.
5. `reveal`, the subagent dialog, tuning against kids_com, docs.

Each step gets a "Step N in detail" section here before it's built, and its
own commit.

### Baseline (before step 0)

Measured on `kids_com [firmware]` and the 72 MB session, headless Chrome over
CDP like `transcript-load.md`'s probe: DOM node count after `caught-up`; time
from switch to shown; a trace of 50 keystrokes in the composer, idle and while
Claude streams (per-keystroke main-thread time, longest frame); scroll
frame times through 3,000 px. The same probe runs after steps 0, 2 and 4.

Measured 2026-11-20, headless Chrome 156 at 1400×1000 against a scratch `mo web`
(`probe.mjs`: "typing" is one keystroke's `input` handlers plus the layout it
forces; "streaming" adds a row to the transcript before each keystroke, as a
live line does):

| session | rows | DOM nodes | shown | keystroke idle (avg / p90) | keystroke streaming | scroll frame p90 |
|---|---|---|---|---|---|---|
| kids_com [app] (72 MB) | 1,563 | 31,834 | 2.2 s | 87 / 102 ms | 87 / 105 ms | 17 ms |
| kids_com [firmware] | 1,875 | 39,035 | 1.5 s | 146 / 186 ms | 145 / 180 ms | 145 ms |

## Step 0 in detail: quick wins for typing

**Built, and smaller than planned.** Injecting each rule into the live page
first showed containment is the whole fix: with `.chat-transcript { contain:
strict }` a keystroke on firmware went from 146 ms to 0.3 ms (2 ms while
streaming), and its scroll frames from 145 ms to 17 ms (vsync). `text-wrap:
pretty` made no difference. So only the `contain` rule was built, with a guard
in `jstests/style.test.js`; the autosize and draft-save changes below were
dropped (both are now inside 0.3 ms a keystroke). `overflow-anchor: none`
moves to step 2, where the manual scroll shift needs it.

| session | keystroke idle | keystroke streaming | scroll frame p90 |
|---|---|---|---|
| kids_com [app] | 0.6 ms (was 87) | 1.8 ms (was 87) | 17 ms |
| kids_com [firmware] | 0.3 ms (was 146) | 1.8 ms (was 145) | 17 ms (was 145) |

The original plan, for the record:

- `style.css`: `.chat-transcript { contain: strict; overflow-anchor: none; }`.
  `strict` (size + layout + paint + style) is safe because the scroller's size
  comes from the flex column, not its content. It keeps a composer resize from
  reaching into the transcript's layout. Check that the ghost, the dialog
  banners and the floating buttons over the transcript still draw (`contain:
  paint` clips overflow).
- `autosize()`: with `CSS.supports("field-sizing", "content")`, the textarea
  gets `field-sizing: content` (the cap stays in CSS's `max-height`) and
  `autosize` returns at once. Otherwise it keeps today's measurement, but only
  re-measures when the value grew past the last measured height or lost a
  line. Track `lastLen` and the line count from `\n`, and always re-measure on
  a width change (the ResizeObserver stays).
- `saveStoredDraft()` on `input` is debounced (300 ms). It is flushed on a
  session switch (`stashDraft`), on send, and on `pagehide` / `visibilitychange`
  to hidden, so a reload never loses typed text. `jstests/draft_model.test.js`
  is unchanged (the model is unchanged); a headless check types, reloads before
  300 ms after `pagehide`, and finds the text.
- Also drop `text-wrap: pretty` from `.msg-assistant` if the trace shows line
  breaking in the keystroke path; keep it if it doesn't.

## Step 1 in detail: steps, rendered one wrapper each

Nothing visible changes in this step: every step is still mounted. It moves the
rendering onto data so that steps 2–4 can render any range.

**As built** (it changed from the plan below in three ways):
- A step is exactly one line, `stepsFor` returns indexes into `messages`, and a
  line that draws nothing (a thinking-only reply, a result-only line) makes no
  step.
- Tool results don't belong to a step. `results` (`tool_use_id → {block,
  toolUseResult}`) holds every result seen; `appendToolUse` fills a card from it
  when the card is built, and `fillLiveResults` fills cards already built when a
  result arrives (`entry.resulted` stops a second fill). `renderMessage` no
  longer draws results at all, so any step renders by itself, in any order.
- `cardOpen` and `fromHistory` wait for the steps that need them (2 and 4).
- `seq` is `index + k / 1000` (line index, block index).

Checked against the previous commit's build on three live sessions (1,897,
1,563 and 138 rows): the same rows (a hash of each row's class and text
length), filled outputs, diff lines, error cards and previewed card.

The plan as written:

- New `static/transcript-window-model.js` (pure, tested in Node):
  - `stepsFor(messages, chain)` → the active branch's steps, in order:
    `{ key, lines: [msgIndex], rows }`. A `tool_result`-only line goes to the
    step whose line holds its `tool_use` (`toolUseId → step` map); link stubs
    make no step. Lines without a uuid (some system lines) are kept as steps
    too, keyed by arrival index. Today `rerenderActiveBranch` drops them; the
    old behavior was an accident, and the test says so.
  - `estimateRows(msg)`: text and tool_use blocks for an assistant line, 1 for a
    prompt, attachment or system line, 0 for a thinking-only line. It's used to
    pick a tail before anything is rendered (step 2).
  - `toolSeq`: a tool_use's position in transcript order, computed from the
    data. It replaces `cardSeq`, so a card built late (an older step loaded on
    scroll-up) never counts as "newer".
- `chat.js`:
  - Every `transcript.appendChild(...)` in the renderers goes to `sink`, a
    variable that `renderStep(i)` points at the step's wrapper. That covers
    `appendBubble`, `appendFoldRow`, `appendDescribed`, the teammate card and
    `appendToolUse`. Lines arriving live render into the last step's wrapper,
    or a new one.
  - `renderStep(i)` renders the step's lines in order. A `tool_result` line is
    passed through `fillToolResult` as today, since its card was just built in
    the same step.
  - Preview state moves to ids: `previewedId`, plus `cardOpen: Map<id, bool>`
    for cards you toggled yourself (set in the toggle's click handler).
    `setCardOpen` at build time applies `cardOpen` first, then the preview.
    `previewToolCard` takes a `fromHistory` flag that steps 2–3 set when
    rendering older steps: it then only opens a card whose id is
    `previewedId`, and never moves the preview.
  - `rerenderActiveBranch` becomes "rebuild `steps`, render them all".
- Tests: `jstests/transcript_window_model.test.js` covers the parallel tool
  call's result joining its step, a result for an unknown tool_use dropped (as
  today), a branch switch's steps, a compaction boundary followed through
  `logicalParentUuid`, row estimates, and `toolSeq` order. Headless: a long
  session renders the same rows as before (count `.chat-transcript__inner >
  .t-step > *` against the old child count on a fixture), and the newest diff
  is the one previewed.

## Step 2 in detail: mount the tail, load older steps on demand

**As built**, with three changes from the plan below:
- **Scroll anchoring is the browser's where it exists.** The plan's manual shift
  with `overflow-anchor: none` everywhere moved the page by 160 px on one load
  of firmware. The cause: a prompt with a pasted screenshot sizes its
  thumbnail when the `data:` image decodes, after the shift was measured.
  Chrome's and Firefox's own anchoring handles that and anything else that
  sizes late, so `keepAbove` leaves them to it. It shifts by hand only where
  there's no anchoring: in Safari, and at `scrollTop` 0, where nothing above
  the viewport is there to anchor to. In Safari a `ResizeObserver` on the rows
  just built (`followLateGrowth`, 5 s) adds any growth above the viewport.
- **No sentinel or `IntersectionObserver`.** A rAF-throttled scroll handler
  (`checkWindow`) loads while `scrollTop < loadAhead` viewports. That also
  covers a chunk shorter than the screen (it loops). An empty sentinel row
  would have added a flex `gap` at the top.
- **No "Start of the conversation" marker.** The first prompt reads as the
  start.

Checked headless on three live sessions, reading upward a viewport at a time
and jumping straight from the bottom to the top. Emulating Safari (overriding
`CSS.supports("overflow-anchor")`) and with browser anchoring, the row at the
top of the viewport moves under 1 px across every load. The idle app session,
fully loaded by scrolling, gives the old build's exact row fingerprint.
Firmware mounts 500 rows (14k DOM nodes, was 39k), and a keystroke while
streaming costs 0.8 ms (1.8 after step 0).

The plan as written:

- During the replay (`beginBatch` … `endBatch`), `onLine` only records lines:
  `nodes`, `messages`, the index. No DOM. This alone should cut a switch's
  main-thread time, which today builds the whole history hidden.
- `endBatch` builds `steps`, picks `lo = tailStart(steps, TAIL_ROWS)` from the
  row estimates, and renders `[lo, end)` into a fragment, inserted once and
  scrolled to the bottom as today. Rendering front to back keeps the preview
  logic right: the newest card is always in the tail.
- `state = { lo, hi }`, the mounted range. In step 2, `hi` is always the end.
- A sentinel row (`.t-top`, empty, before the first step) is watched by an
  `IntersectionObserver` with the scroller as root and `rootMargin` of 3
  viewports at the top. When it intersects and `lo > 0`, render about
  150 rows' worth of steps before `lo` (`fromHistory`) into a fragment, then:
  `const before = scroller.scrollHeight; inner.insertBefore(frag, firstStep);
  scroller.scrollTop += scroller.scrollHeight - before;`. Then `lo` moves.
- At `lo === 0` the sentinel shows "Start of the conversation" (the existing
  `msg-system` look), so the end of history reads as an end, not a stall.
- `isPinned()` is unchanged in this step, since the bottom is always mounted.
- Tests: Node tests for `tailStart` (exact, a step bigger than what's left,
  fewer rows than the tail). Headless on a synthetic 3,000-step session: about
  500 rows after `caught-up`; scrolling to the top loads in chunks with the row
  under the viewport's top staying put within 1 px across each insert; reaching
  step 0 shows the marker; the newest diff is still the preview, and an older
  diff loaded on scroll-up is closed.

## Step 3 in detail: predictive loading

**As built**, as planned below, with these details:
- `scrollSpeed`, `planLoad` and `loadIsUrgent` are in the model (Node tests).
  `checkWindow` runs once a frame at most. It starts a build when
  `planLoad` says so, and finishes it at once when `loadIsUrgent`.
- `startBuild` / `buildSome` / `insertBuild`: slices run in `requestIdleCallback`
  (a `setTimeout` loop with a 6 ms budget where there's none), and
  `cancelBuild` (on `mountTail` and `clear`) drops a build in progress.
- An insert sets `lastTop` afterwards, so the shift doesn't count as the
  reader's scroll speed.
- Only without browser anchoring does an insert wait for the scroll to
  settle (150 ms without a scroll event, or `scrollend`).

Measured headless on firmware: before, reading upward gave 50–60 ms long
tasks on three of ten loads; now there are none (`PerformanceObserver`
`longtask`). In an 8-second fling at 12 px/ms, at desktop size and at
390×844 and with Safari emulated, the reader never reached the mounted top
while history was still to come. The longest frame in a fling is 30–40 ms
whether or not anything is inserted, so it's the scrolling and painting
itself (headless, software rendering), not the window. A smaller
`maxChunkRows` (250) didn't change it, so it stays 400. The climb still
keeps the anchor row within 1 px.

The plan as written:

- `scrollSpeed`: on `scroll`, `v = Δpx / Δt` (upward positive), smoothed with an
  exponential moving average (α = 0.3) and reset to 0 after 150 ms without
  scroll events.
- `planLoad({ distTop, viewport, v, avgRow })` (pure, in the model) → rows to
  build, or 0:
  - load when `distTop < LOAD_AHEAD * viewport` or `distTop / v < LOAD_LEAD_MS`;
  - size `max(150, ceil((LOAD_AHEAD * viewport + v * LOAD_LEAD_MS) / avgRow))`,
    capped at 400;
  - `avgRow` = mounted height / mounted rows, measured after each mount.
  The observer from step 2 stays as a backstop; a rAF-throttled scroll handler
  calls `planLoad`.
- Built in slices: steps render into an off-DOM fragment in ~6 ms slices
  (`requestIdleCallback` with a deadline where it exists, else a `setTimeout(0)`
  loop with `performance.now()`; Safari has no `requestIdleCallback`), and the
  fragment is inserted in one go when complete. If `distTop` falls under one
  viewport while slices are pending, the rest are finished synchronously, so
  the reader never reaches a blank top.
- iOS: writing `scrollTop` during momentum scrolling stops the momentum. The
  insert waits for `scrollend` (or 120 ms without scroll events where
  `scrollend` is missing) unless `distTop < 1` viewport. The 3-viewport lead
  means most inserts happen at rest. This needs checking on a real phone (see
  step 5).
- Tests: `planLoad` and the speed smoothing in Node (at rest far from the top →
  0; slow read near the top → 150; a fling → larger, capped; zero speed;
  viewport 0 → 0). Headless: a scripted fling (`scrollBy` over 300 ms) through a
  3,000-step session never shows the top marker before `lo === 0`, and no
  frame over 50 ms during the scroll.

## Step 4 in detail: release, both ways

**As built**, as planned below, plus:
- `planRelease` reads step boxes through a `box(i)` callback, so a check only
  measures the steps it releases and one more at each end. `release()` runs at
  most every 250 ms from `checkWindow` (when nothing is being built) and when
  scrolling settles. Each step wrapper keeps its cards' ids (`wrap.cards`), so
  a release drops exactly those from `toolCards`.
- Builds go both ways (`startBuild(rows, up)`). Downward builds append with no
  shift.
- **Steps that arrived while the bottom wasn't mounted** (`unseenFrom`) are
  built as live lines when you scroll down to them, not as history. Without
  that, the newest diff wasn't opened as the preview until "Jump to latest".
- **The preview by id** (`previewedId`): a rebuilt card that was the preview
  opens as one again. `cardOpen` keeps the cards opened or closed by hand.
- **Staying at the bottom while rows finish sizing.** A `ResizeObserver` on the
  transcript scrolls back to the bottom while `stuck`. Only the reader
  scrolling up clears `stuck`; a scroll event that lands after the content grew
  doesn't. With Safari emulated, a screenshot decoding in the tail had left
  the view 44–111 px short of the bottom after a load and after "Jump to
  latest". This also helps the old non-windowed case in real Safari.
- After a mount without browser anchoring, `followLateGrowth` covers the
  mounted rows too. `endBatch` now shows the transcript before mounting, so the
  heights it records are real.

Checked headless on a synthetic 600-turn session (2,400 rows, with
screenshots) served by a scratch `mo web` with its own `HOME`, so lines could
be appended live. The script (`release.mjs`), with and without browser
anchoring:
- climbing to the first prompt never mounts more than 1,500 rows;
- two turns appended meanwhile show "6 new · Jump to latest ↓";
- scrolling back down ends at about 500 rows, at the bottom, with the new
  turns' diff as the preview;
- a card opened by hand at the top is open again when rebuilt;
- "Jump to latest" lands at the bottom with 500 rows;
- a turn appended at the bottom stays pinned and takes the preview.
Firmware: 499 rows, 13k DOM nodes, a keystroke 0.3 ms idle and 0.6 ms while
streaming.

The plan as written:

- `planRelease({ steps' top/bottom, viewportTop, viewportBottom, mountedRows })`
  (pure) → `{ dropAbove: k, dropBelow: k }`:
  - above: steps whose bottom is more than `RELEASE_BEYOND` viewports above the
    viewport, only while `mountedRows > TAIL_ROWS`;
  - below: steps whose top is more than `RELEASE_BEYOND` viewports below the
    viewport, only while `mountedRows > MAX_ROWS`.
  Run from the scroll handler at most every 250 ms and at `scrollend`; reading
  a handful of boundary steps' rects is cheap on a clean layout.
- A release removes the wrappers and deletes their cards from `toolCards`
  (`cardOpen` and `previewedId` keep their state). A release above shifts
  `scrollTop` like an insert. Nothing is released while a text selection
  touches a step (`getSelection().containsNode(wrapper, true)`) or a card in it
  has focus.
- Back at the bottom (pinned, `hi === end`), the window trims to `TAIL_ROWS`
  above the viewport; that's the "scroll down and it shrinks again".
- Scrolled far up (`hi < end`):
  - a second sentinel below the last step loads downward with the same
    `planLoad` (no scroll shift needed for appends);
  - `isPinned()` is false whenever `hi < end`;
  - a live line is recorded and indexed, not rendered; a result for an unmounted
    card is dropped (it renders when its step does);
  - a "Jump to latest" pill (with an unread count of new rows) shows over the
    transcript; clicking it remounts the tail and scrolls to the bottom.
- `bashChanges.subscribe` and `applyBashChange` only see mounted cards, which
  bounds their work automatically. `createBashChanges().diff` gets a small LRU
  (50 ids), so reopening a card on a rebuilt step doesn't refetch.
- Tests: `planRelease` in Node (hysteresis: a step just past `LOAD_AHEAD` is
  kept; the tail never drops below 500; the cap). Headless: scroll up 3,000
  steps, then back down: the DOM row count never exceeds `MAX_ROWS` plus one
  chunk, and is about 500 at the bottom; a card opened by hand far up, released
  and rebuilt, is open again; with the bottom unmounted, a live line raises the
  pill's count and "Jump to latest" shows it.

## Step 5 in detail: reveal, other views, tuning, docs

**As built**:
- **`reveal(uuid)`.** When the turn isn't mounted, it mounts `revealRange` (150
  rows each side, Node-tested with `chunkAfter`) as history: no card in it
  takes the preview, and the real newest diff keeps `previewedId`. Checked
  headless by calling `view.reveal` from a breakpoint in the chat's stream
  listener: an old prompt of the synthetic session is mounted with 191 rows,
  visible and flashed, and an unknown uuid returns false. A turn arriving
  meanwhile counts on "Jump to latest", which returns to the tail with the
  preview.
- **The subagent dialog** now batches like the chat: `beginBatch` on open,
  `endBatch` on the stream's `caught-up`, with the ghost in between. A
  synthetic 800-row subagent opens with 500 rows at the bottom and loads back
  to its first prompt on scroll.
- **Constants unchanged** after measuring (`maxChunkRows` 250 vs 400 made no
  difference).
- **Docs:** the reference's chat view entry, CLAUDE.md's reading list and
  `.claude/rules/testing.md`.
- **Still open: a real phone.** Momentum flings through history on iOS (the
  deferred insert), rotation mid-history, and a long-press selection across a
  release boundary. Safari was only emulated, by turning off
  `CSS.supports("overflow-anchor")` in headless Chrome.
- **Android (Pixel 11 Pro, Chrome 157, over adb):** firmware loads with 499
  rows and 13.3k nodes; a keystroke costs 2.2 ms median, 3.3 ms worst. The
  scripted fling, rotation and selection runs weren't finished (the screen
  slept); the user judged it good from using it.

### Where it ended up

| session | rows mounted | DOM nodes | keystroke idle | keystroke streaming | scroll p90 |
|---|---|---|---|---|---|
| kids_com [app] | 492 (was 1,563) | 17.6k (was 31.8k) | 0.2 ms (was 87) | 0.5 ms (was 87) | 17 ms |
| kids_com [firmware] | 499 (was 1,875) | 13.3k (was 39.0k) | 0.3 ms (was 146) | 0.6 ms (was 145) | 17 ms (was 145) |

The plan as written:

- `reveal(uuid)`: find the step on the active branch whose line has that uuid
  (false if none, as today). If mounted, scroll as today. Otherwise remount
  `[step − 150 rows, step + 150 rows)` (`hi < end`, so the pill shows), then
  scroll it to the center and flash it.
- Subagent dialog: the window runs with the dialog's body as scroller. While the
  dialog is closed (viewport 0), nothing loads or releases. Queued dialog:
  unchanged in effect (it never reaches 500 rows).
- Tune the constants against the 72 MB session and `kids_com [firmware]` with
  the baseline probe. Then check on a phone: momentum fling up through
  history, rotation mid-history (the shift uses heights after relayout), a
  long-press text selection across a release boundary.
- Docs:
  - `docs/reference.md`'s chat view bullet: the window, its constants, what's
    lost;
  - `.claude/rules/testing.md`'s web section: the model tests and the headless
    checks.
