// Tests for static/transcript-window-model.js, run by `node --test`.
const test = require("node:test");
const assert = require("node:assert/strict");
const {
  parentOf, isToolResultOnly, activeChain, stepsFor, estimateRows, toolResultsOf, tailStart, chunkBefore,
  TRANSCRIPT_WINDOW, scrollSpeed, planLoad, loadIsUrgent, planRelease, chunkAfter, revealRange,
} = require("../static/transcript-window-model.js");

const prompt = (uuid, parentUuid, text = "hi") => ({ type: "user", uuid, parentUuid, message: { content: text } });
const reply = (uuid, parentUuid, blocks) => ({ type: "assistant", uuid, parentUuid, message: { content: blocks } });
const text = (t) => ({ type: "text", text: t });
const use = (id, name = "Bash") => ({ type: "tool_use", id, name, input: {} });
const result = (uuid, parentUuid, ...ids) => ({
  type: "user", uuid, parentUuid,
  message: { content: ids.map((id) => ({ type: "tool_result", tool_use_id: id, content: "out " + id })) },
  toolUseResult: { stdout: "x" },
});

test("parentOf follows a compaction boundary through logicalParentUuid", () => {
  assert.equal(parentOf({ parentUuid: "a" }), "a");
  assert.equal(parentOf({ parentUuid: null, logicalParentUuid: "b" }), "b");
  assert.equal(parentOf({}), null);
});

test("isToolResultOnly", () => {
  assert.ok(isToolResultOnly(result("r", "a", "t1", "t2")));
  assert.ok(!isToolResultOnly(prompt("p", null)));
  assert.ok(!isToolResultOnly({ type: "user", message: { content: [] } }));
  assert.ok(!isToolResultOnly({ type: "user", message: { content: [{ type: "tool_result" }, { type: "text", text: "x" }] } }));
});

test("activeChain walks from the leaf to the root and stops on a cycle", () => {
  const nodes = new Map([["a", null], ["b", "a"], ["c", "b"], ["x", "a"]]);
  assert.deepEqual([...activeChain(nodes, "c")], ["c", "b", "a"]);
  assert.deepEqual([...activeChain(nodes, "x")], ["x", "a"]);
  const loop = new Map([["a", "b"], ["b", "a"]]);
  assert.deepEqual([...activeChain(loop, "a")], ["a", "b"]);
  assert.equal(activeChain(nodes, null).size, 0);
});

test("stepsFor keeps the active branch's renderable lines in order", () => {
  const messages = [
    prompt("p1", null),
    reply("a1", "p1", [text("one"), use("t1")]),
    result("r1", "a1", "t1"),
    prompt("p2", "r1", "old branch"),
    prompt("p2b", "r1", "edited"),
    reply("a2", "p2b", [text("two")]),
  ];
  const nodes = new Map(messages.map((m) => [m.uuid, parentOf(m)]));
  const steps = stepsFor(messages, activeChain(nodes, "a2"));
  // The tool result fills t1's card from the index: it makes no step.
  assert.deepEqual(steps, [0, 1, 4, 5]);
});

test("stepsFor keeps lines without a uuid and drops lines that render nothing", () => {
  const messages = [
    prompt("p1", null),
    { type: "system", subtype: "x", content: "no uuid" },
    reply("a1", "p1", [{ type: "thinking", thinking: "" }]),
    reply("a2", "a1", [text("shown")]),
  ];
  const nodes = new Map([["p1", null], ["a1", "p1"], ["a2", "a1"]]);
  assert.deepEqual(stepsFor(messages, activeChain(nodes, "a2")), [0, 1, 3]);
});

test("estimateRows counts what renderMessage draws", () => {
  assert.equal(estimateRows(reply("a", null, [text("x"), use("t1"), use("t2"), { type: "thinking" }])), 3);
  assert.equal(estimateRows(reply("a", null, [{ type: "thinking" }])), 0);
  assert.equal(estimateRows(prompt("p", null, "hello")), 1);
  assert.equal(estimateRows(result("r", null, "t1")), 0);
  assert.equal(estimateRows({ type: "user", message: { content: [{ type: "tool_result" }, { type: "text", text: "and" }] } }), 1);
  assert.equal(estimateRows({ type: "user", message: { content: [{ type: "image", source: {} }] } }), 1);
  assert.equal(estimateRows({ type: "attachment", attachment: {} }), 1);
  assert.equal(estimateRows({ type: "system" }), 1);
  assert.equal(estimateRows({ type: "link" }), 0);
});

test("toolResultsOf lists a user line's results with the line's toolUseResult", () => {
  const r = result("r", null, "t1", "t2");
  assert.deepEqual(toolResultsOf(r).map((x) => x.id), ["t1", "t2"]);
  assert.equal(toolResultsOf(r)[0].toolUseResult, r.toolUseResult);
  assert.equal(toolResultsOf(r)[1].block.content, "out t2");
  assert.deepEqual(toolResultsOf(prompt("p", null)), []);
  assert.deepEqual(toolResultsOf(reply("a", null, [use("t1")])), []);
});

test("tailStart picks where the last N rows begin", () => {
  const rows = [1, 1, 3, 1, 2, 1];
  assert.equal(tailStart(rows, 1), 5);
  assert.equal(tailStart(rows, 3), 4, "2 + 1 reaches 3");
  assert.equal(tailStart(rows, 4), 3);
  assert.equal(tailStart(rows, 5), 2, "a step bigger than what's left comes in whole");
  assert.equal(tailStart(rows, 100), 0, "fewer rows than the tail: everything");
  assert.equal(tailStart([], 10), 0);
  assert.equal(tailStart([0, 0, 1], 1), 2, "steps that draw nothing aren't pulled in");
});

test("chunkBefore picks the older steps to build above lo", () => {
  const rows = [1, 1, 3, 1, 2, 1];
  assert.equal(chunkBefore(rows, 4, 1), 3);
  assert.equal(chunkBefore(rows, 4, 4), 2, "1 + 3 reaches 4");
  assert.equal(chunkBefore(rows, 4, 100), 0, "not enough left: down to the first step");
  assert.equal(chunkBefore(rows, 0, 10), 0, "nothing above the first step");
  assert.equal(chunkBefore([0, 0, 1, 1], 3, 1), 2, "empty steps aren't pulled in for nothing");
});

test("scrollSpeed smooths px/ms, upward positive", () => {
  assert.equal(scrollSpeed(0, 100, 10), 3, "0.3 of the 10 px/ms just seen");
  assert.equal(scrollSpeed(3, 100, 10), 3 * 0.7 + 3);
  assert.ok(scrollSpeed(0, -100, 10) < 0, "down is negative");
  assert.equal(scrollSpeed(2, 50, 0), 2, "no time passed: unchanged");
});

test("planLoad: nothing far from the top at rest or scrolling down", () => {
  const W = TRANSCRIPT_WINDOW;
  assert.equal(planLoad({ distTop: 10 * 1000, viewport: 1000, speed: 0, avgRow: 40 }), 0);
  assert.equal(planLoad({ distTop: 10 * 1000, viewport: 1000, speed: -5, avgRow: 40 }), 0);
  assert.equal(planLoad({ distTop: 100, viewport: 0, speed: 0, avgRow: 40 }), 0, "hidden");
  assert.equal(W.loadAhead, 3);
});

test("planLoad: a slow read near the top builds a chunk", () => {
  const W = TRANSCRIPT_WINDOW;
  // within loadAhead viewports: enough rows for loadAhead viewports, at least chunkRows
  assert.equal(planLoad({ distTop: 2000, viewport: 1000, speed: 0, avgRow: 40 }), Math.max(W.chunkRows, 3000 / 40));
  assert.equal(planLoad({ distTop: 1000, viewport: 400, speed: 0.1, avgRow: 40 }), W.chunkRows);
});

test("planLoad: a fling builds ahead of where it will be, capped", () => {
  const W = TRANSCRIPT_WINDOW;
  // 8 px/ms reaches 5,000 px in 625 ms < leadMs: load although it's 5 viewports away
  const n = planLoad({ distTop: 5000, viewport: 1000, speed: 8, avgRow: 40 });
  assert.equal(n, Math.min(W.maxChunkRows, Math.ceil((3000 + 8 * W.leadMs) / 40)));
  assert.ok(n > W.chunkRows);
  assert.equal(planLoad({ distTop: 5000, viewport: 1000, speed: 100, avgRow: 40 }), W.maxChunkRows);
  assert.equal(planLoad({ distTop: 50000, viewport: 1000, speed: 8, avgRow: 40 }), 0, "too far to reach soon");
});

test("planLoad copes with no row height measured yet", () => {
  assert.equal(planLoad({ distTop: 0, viewport: 1000, speed: 0, avgRow: 0 }), Math.max(TRANSCRIPT_WINDOW.chunkRows, Math.ceil(3000 / 40)));
  assert.equal(planLoad({ distTop: 0, viewport: 1000, speed: 0, avgRow: NaN }), Math.max(TRANSCRIPT_WINDOW.chunkRows, Math.ceil(3000 / 40)));
});

test("loadIsUrgent within a viewport of the top", () => {
  assert.ok(loadIsUrgent(500, 1000));
  assert.ok(!loadIsUrgent(1500, 1000));
  assert.ok(!loadIsUrgent(0, 0), "hidden");
});

// steps of `rows` rows each, 100 px per row, stacked from y = 0
function stack(rowsList) {
  let y = 0;
  return rowsList.map((r) => { const b = { top: y, bottom: y + r * 100 }; y += r * 100; return b; });
}

test("planRelease drops steps far above the viewport, keeping the tail", () => {
  const W = TRANSCRIPT_WINDOW;
  const rows = new Array(W.tailRows + 300).fill(1); // 800 rows, 100 px each
  const boxes = stack(rows);
  const asked = [];
  const box = (i) => { asked.push(i); return boxes[i]; };
  const viewport = 1000;
  const viewTop = boxes[boxes.length - 1].bottom - viewport; // at the bottom
  const r = planRelease({ rows, box, viewTop, viewBottom: viewTop + viewport, viewport });
  assert.equal(r.above, 300, "down to tailRows");
  assert.equal(r.below, 0);
  assert.ok(asked.length < 310, "only the steps it releases (and one more) are measured");
});

test("planRelease keeps everything within releaseBeyond viewports (hysteresis with loadAhead)", () => {
  const W = TRANSCRIPT_WINDOW;
  const rows = new Array(W.tailRows + 300).fill(1);
  const boxes = stack(rows);
  const viewport = 1000;
  // The viewport's top is 5 viewports below the first step: past loadAhead, inside releaseBeyond.
  const viewTop = 5 * viewport;
  const r = planRelease({ rows, box: (i) => boxes[i], viewTop, viewBottom: viewTop + viewport, viewport });
  assert.equal(r.above, 0);
  assert.ok(W.releaseBeyond > W.loadAhead);
});

test("planRelease drops steps far below only past maxRows", () => {
  const W = TRANSCRIPT_WINDOW;
  const viewport = 1000;
  const under = new Array(W.maxRows).fill(1);
  const b1 = stack(under);
  assert.deepEqual(planRelease({ rows: under, box: (i) => b1[i], viewTop: 0, viewBottom: viewport, viewport }), { above: 0, below: 0 });
  const over = new Array(W.maxRows + 200).fill(1);
  const b2 = stack(over);
  const r = planRelease({ rows: over, box: (i) => b2[i], viewTop: 0, viewBottom: viewport, viewport });
  assert.deepEqual(r, { above: 0, below: 200 });
});

test("planRelease never drops the steps on screen, and does nothing hidden", () => {
  const rows = [400, 400, 400, 400]; // 1,600 rows in 4 big steps
  const boxes = stack(rows);
  const viewport = 1000;
  assert.deepEqual(planRelease({ rows, box: (i) => boxes[i], viewTop: 1000, viewBottom: 2000, viewport }), { above: 0, below: 1 }, "the step holding the viewport stays");
  assert.deepEqual(planRelease({ rows, box: (i) => boxes[i], viewTop: 0, viewBottom: 0, viewport: 0 }), { above: 0, below: 0 });
  assert.deepEqual(planRelease({ rows: [], box: () => null, viewTop: 0, viewBottom: 1000, viewport }), { above: 0, below: 0 });
});

test("chunkAfter is where steps from `from` add at least target rows", () => {
  const rows = [1, 1, 3, 1, 2, 1];
  assert.equal(chunkAfter(rows, 0, 1), 1);
  assert.equal(chunkAfter(rows, 1, 3), 3, "1 + 3 reaches 3: steps 1 and 2");
  assert.equal(chunkAfter(rows, 3, 100), 6, "not enough left: to the end");
  assert.equal(chunkAfter(rows, 6, 5), 6, "nothing after the last step");
});

test("revealRange mounts about `around` rows on each side of a step", () => {
  const rows = new Array(1000).fill(1);
  assert.deepEqual(revealRange(rows, 500, 150), { from: 350, to: 651 });
  assert.deepEqual(revealRange(rows, 10, 150), { from: 0, to: 161 }, "near the start");
  assert.deepEqual(revealRange(rows, 995, 150), { from: 845, to: 1000 }, "near the end");
});
