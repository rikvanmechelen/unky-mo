// Tests for static/transcript-window-model.js, run by `node --test`.
const test = require("node:test");
const assert = require("node:assert/strict");
const {
  parentOf, isToolResultOnly, activeChain, stepsFor, estimateRows, toolResultsOf, tailStart, chunkBefore,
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
