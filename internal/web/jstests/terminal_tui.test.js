// Tests for the home screen's mo tab in static/terminal.js: it mirrors what
// a terminal attached to mo's session shows, the TUI or, after the TUI
// switched, a session's Claude pane.
const test = require("node:test");
const assert = require("node:assert/strict");
const { tuiTab, tuiInputPath } = require("../static/terminal.js");

const away = { active: "@5", name: "proj", away: true, attached: false };
const inFront = { active: "@0", name: "mo", away: false, attached: false };

test("tuiTab names the TUI, or the session window it switched to", () => {
  assert.deepEqual(tuiTab(inFront), { label: "mo", away: false, window: null, hint: "Keys go straight to the mo TUI, as if you were at its terminal." });
  assert.deepEqual(tuiTab(away), {
    label: "mo › proj", away: true, window: "@5",
    hint: "This is Claude Code's own screen in proj, as a terminal shows it. Keys go straight to Claude.",
  });
  // Not known yet (or mo's window can't be read): the TUI.
  assert.equal(tuiTab(undefined).label, "mo");
  assert.equal(tuiTab(null).away, false);
});

test("tuiTab caps a long window name in the label", () => {
  const t = tuiTab({ ...away, name: "x".repeat(80) });
  assert.ok(t.label.length <= 40, t.label);
});

test("tuiInputPath names the window the browser is showing", () => {
  assert.equal(tuiInputPath("/api/home/terminals/1/keys", away), "/api/home/terminals/1/keys?view=%405");
  assert.equal(tuiInputPath("/api/home/terminals/1/input", inFront), "/api/home/terminals/1/input?view=%400");
  // Nothing seen yet: no view, which the server accepts only for the TUI.
  assert.equal(tuiInputPath("/api/home/terminals/1/keys", null), "/api/home/terminals/1/keys");
});
