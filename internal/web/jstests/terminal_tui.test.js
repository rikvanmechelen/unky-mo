// Tests for tuiFollow and tuiNeedsFront in static/terminal.js: the home
// screen's mo tab following the TUI to a session's window (its chat view).
const test = require("node:test");
const assert = require("node:assert/strict");
const { tuiFollow, tuiNeedsFront, TUI_FOLLOW_MS } = require("../static/terminal.js");

const away = (active, attached = false) => ({ active, away: true, attached });

test("tuiFollow opens the window the TUI switched to after a key from here", () => {
  assert.equal(tuiFollow("@0", away("@5"), 1000, 1500), "@5");
  // Switched between two sessions' windows.
  assert.equal(tuiFollow("@5", away("@7"), 1000, 1500), "@7");
  // Attached: the terminal moved too, and this browser follows as well.
  assert.equal(tuiFollow("@0", away("@5", true), 1000, 1500), "@5");
});

test("tuiFollow waits for a launch's switch, but not forever", () => {
  assert.equal(tuiFollow("@0", away("@5"), 1000, 1000 + TUI_FOLLOW_MS - 1), "@5");
  assert.equal(tuiFollow("@0", away("@5"), 1000, 1000 + TUI_FOLLOW_MS), null);
});

test("tuiFollow ignores what this browser didn't cause or can't see changing", () => {
  assert.equal(tuiFollow("@0", away("@5"), 0, 1500), null, "no key sent from here");
  assert.equal(tuiFollow("@5", away("@5"), 1000, 1500), null, "nothing changed");
  assert.equal(tuiFollow(null, away("@5"), 1000, 1500), null, "first look");
  assert.equal(tuiFollow("@5", { active: "@0", away: false, attached: false }, 1000, 1500), null, "back to the TUI");
  assert.equal(tuiFollow("@0", undefined, 1000, 1500), null);
  assert.equal(tuiFollow("@0", away("@5"), 2000, 1500), null, "a clock that went back");
});

test("tuiNeedsFront: detached and left on a session's window, with no switch pending", () => {
  assert.equal(tuiNeedsFront(away("@5"), 0, 1500), true);
  assert.equal(tuiNeedsFront(away("@5"), 1000, 1000 + TUI_FOLLOW_MS), true);
  assert.equal(tuiNeedsFront(away("@5"), 1000, 1500), false, "a switch from here may be under way");
  assert.equal(tuiNeedsFront(away("@5", true), 0, 1500), false, "an attached terminal is someone's view");
  assert.equal(tuiNeedsFront({ active: "@0", away: false, attached: false }, 0, 1500), false);
  assert.equal(tuiNeedsFront(undefined, 0, 1500), false);
});
