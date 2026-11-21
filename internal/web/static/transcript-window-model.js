// The chat view's transcript window (docs/plans/transcript-window.md): which
// lines of the conversation are steps, how many rows each draws, and which
// of them are kept in the DOM. chat.js renders; this is the pure part.
//
// A step is one renderable line on the active branch. A tool result makes
// no step of its own: chat.js keeps every result in an index and fills a
// card from it when the card is built, so any step renders by itself, in
// any order.

// The window's sizes, in rows (a step's estimateRows) and viewport heights.
const TRANSCRIPT_WINDOW = {
  tailRows: 500, // mounted at the bottom
  chunkRows: 150, // built per load on scroll-up
  loadAhead: 3, // viewports: load when the mounted top is closer than this
  leadMs: 700, // …or when the scroll speed would reach it within this
  maxChunkRows: 400, // the most built per load (a fling)
  speedAlpha: 0.3, // smoothing of scrollSpeed
  fallbackRowPx: 40, // a row's height before any is measured
  releaseBeyond: 6, // viewports: steps further than this from the viewport are released
  maxRows: 1500, // the most kept mounted (scrolled far up, the bottom goes too)
};

// parentOf follows a compaction boundary (a new root) back to the
// conversation it summarises, so compacting doesn't hide earlier history.
function parentOf(msg) {
  return msg.parentUuid ?? msg.logicalParentUuid ?? null;
}

function isToolResultOnly(msg) {
  const c = msg.type === "user" && msg.message?.content;
  return Array.isArray(c) && c.length > 0 && c.every((b) => b.type === "tool_result");
}

// activeChain is the set of uuids from leaf back to the root (nodes maps a
// uuid to its parent), in that order.
function activeChain(nodes, leaf) {
  const chain = new Set();
  for (let u = leaf; u && !chain.has(u); u = nodes.get(u)) chain.add(u);
  return chain;
}

// estimateRows is how many transcript rows renderMessage draws for msg,
// worked out from the data alone (to pick a tail before rendering).
function estimateRows(msg) {
  switch (msg.type) {
    case "assistant":
      return (msg.message?.content || []).filter((b) => b.type === "text" || b.type === "tool_use").length;
    case "user": {
      const c = msg.message?.content;
      if (typeof c === "string") return 1;
      return (c || []).some((b) => b.type === "text" || b.type === "image") ? 1 : 0;
    }
    case "attachment":
    case "system":
      return 1;
    default:
      return 0;
  }
}

// stepsFor lists the indexes into messages of the active branch's steps, in
// transcript order. Lines without a uuid are always shown.
function stepsFor(messages, chain) {
  const steps = [];
  messages.forEach((m, i) => {
    if (m.uuid && !chain.has(m.uuid)) return;
    if (estimateRows(m) === 0) return;
    steps.push(i);
  });
  return steps;
}

// toolResultsOf lists the tool results a user line carries, each with the
// line's toolUseResult (Claude Code puts one per line).
function toolResultsOf(msg) {
  const c = msg.type === "user" && msg.message?.content;
  if (!Array.isArray(c)) return [];
  return c.filter((b) => b.type === "tool_result" && b.tool_use_id)
    .map((block) => ({ id: block.tool_use_id, block, toolUseResult: msg.toolUseResult }));
}

// tailStart is the first step of the shortest tail of steps that draws at
// least target rows (rows[i] is step i's estimate).
function tailStart(rows, target) {
  let sum = 0;
  for (let i = rows.length - 1; i >= 0; i--) {
    sum += rows[i];
    if (sum >= target) return i;
  }
  return 0;
}

// chunkBefore is where to start building older steps so that the ones
// before lo add at least target rows.
function chunkBefore(rows, lo, target) {
  let sum = 0;
  for (let i = lo - 1; i >= 0; i--) {
    sum += rows[i];
    if (sum >= target) return i;
  }
  return 0;
}

// chunkAfter is the end (exclusive) of the steps from `from` that add at
// least target rows.
function chunkAfter(rows, from, target) {
  let sum = 0;
  let k = from;
  while (k < rows.length && sum < target) sum += rows[k++];
  return k;
}

// revealRange is the steps to mount to show step k with about `around`
// rows on each side (the Overview jumping to an old turn).
function revealRange(rows, k, around) {
  return { from: chunkBefore(rows, k, around), to: chunkAfter(rows, k + 1, around) };
}

// scrollSpeed folds a scroll of dy px (upward positive) over dt ms into the
// smoothed speed, in px/ms.
function scrollSpeed(prev, dy, dt) {
  if (!(dt > 0)) return prev;
  const a = TRANSCRIPT_WINDOW.speedAlpha;
  return prev * (1 - a) + (dy / dt) * a;
}

// planLoad is how many rows to build above the mounted ones, or 0. distTop
// is how far the viewport's top is from the mounted top (scrollTop), speed
// the smoothed scrollSpeed, avgRow the mounted rows' average height.
function planLoad({ distTop, viewport, speed, avgRow }) {
  const W = TRANSCRIPT_WINDOW;
  if (!(viewport > 0)) return 0;
  const up = Math.max(0, speed || 0);
  const near = distTop < W.loadAhead * viewport;
  const soon = up > 0 && distTop / up < W.leadMs;
  if (!near && !soon) return 0;
  const row = avgRow > 0 ? avgRow : W.fallbackRowPx;
  const rows = Math.ceil((W.loadAhead * viewport + up * W.leadMs) / row);
  return Math.min(W.maxChunkRows, Math.max(W.chunkRows, rows));
}

// loadIsUrgent: the reader is about to reach the mounted top, so a build in
// progress finishes now instead of in idle slices.
function loadIsUrgent(distTop, viewport) {
  return viewport > 0 && distTop < viewport;
}

// planRelease is how many mounted steps to remove from the top (above)
// and the bottom (below). rows[i] is mounted step i's row estimate, box(i)
// its {top, bottom} in the same coordinates as viewTop/viewBottom; it's
// only asked for the steps near each end. Above, steps go while the
// tailRows stay; below, only while more than maxRows are mounted.
function planRelease({ rows, box, viewTop, viewBottom, viewport }) {
  const W = TRANSCRIPT_WINDOW;
  const count = rows.length;
  if (!(viewport > 0) || !count) return { above: 0, below: 0 };
  const far = W.releaseBeyond * viewport;
  let mounted = rows.reduce((a, b) => a + b, 0);
  let above = 0;
  while (above < count && mounted - rows[above] >= W.tailRows && box(above).bottom < viewTop - far) {
    mounted -= rows[above];
    above++;
  }
  let below = 0;
  while (below < count - above && mounted > W.maxRows && box(count - 1 - below).top > viewBottom + far) {
    mounted -= rows[count - 1 - below];
    below++;
  }
  return { above, below };
}

if (typeof module === "object" && module.exports) {
  module.exports = { TRANSCRIPT_WINDOW, parentOf, isToolResultOnly, activeChain, stepsFor, estimateRows, toolResultsOf, tailStart, chunkBefore, scrollSpeed, planLoad, loadIsUrgent, planRelease, chunkAfter, revealRange };
}
