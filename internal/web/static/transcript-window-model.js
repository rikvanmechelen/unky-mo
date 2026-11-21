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

if (typeof module === "object" && module.exports) {
  module.exports = { TRANSCRIPT_WINDOW, parentOf, isToolResultOnly, activeChain, stepsFor, estimateRows, toolResultsOf, tailStart, chunkBefore };
}
