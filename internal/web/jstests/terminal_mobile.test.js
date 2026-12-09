// Tests for the terminal drawer's phone helpers in static/terminal.js:
// reading the hidden textarea a phone keyboard types into, keeping the
// terminal and its cursor in view when the keyboard opens, fitting a pane
// that keeps its own width, and not resizing the terminal for the keyboard.
const test = require("node:test");
const assert = require("node:assert/strict");
const { SINK_PAD, sinkInput, keyboardScroll, scrollToShow, fitFontSize, keepRows } = require("../static/terminal.js");

test("sinkInput reads what was typed after the pad", () => {
  assert.deepEqual(sinkInput(SINK_PAD + "ls"), [{ text: "ls" }]);
  assert.deepEqual(sinkInput(SINK_PAD), []);
  // Some keyboards type into the field instead of sending a key event.
  assert.deepEqual(sinkInput(SINK_PAD + "ls\n"), [{ text: "ls" }, { key: "Enter" }]);
  assert.deepEqual(sinkInput(SINK_PAD + "a\r\nb"), [{ text: "a" }, { key: "Enter" }, { text: "b" }]);
  assert.deepEqual(sinkInput(SINK_PAD + "\n"), [{ key: "Enter" }]);
});

test("sinkInput: the pad deleted is a Backspace (Android keyboards send no key event)", () => {
  assert.deepEqual(sinkInput(""), [{ key: "BSpace" }]);
  // A keyboard that replaced the pad along with typing: just the text.
  assert.deepEqual(sinkInput("x"), [{ text: "x" }]);
});

test("keyboardScroll brings the terminal's input row above the keyboard", () => {
  // Drawer 465..818 on a page whose visible part is 0..480: scroll 338 down.
  assert.equal(keyboardScroll({ top: 465, bottom: 818, vvTop: 0, vvHeight: 480 }), 338);
  // Already in view: nothing.
  assert.equal(keyboardScroll({ top: 100, bottom: 460, vvTop: 0, vvHeight: 480 }), 0);
  // Above the view (scrolled past it): back up to its top.
  assert.equal(keyboardScroll({ top: -50, bottom: 300, vvTop: 0, vvHeight: 480 }), -50);
  // Taller than the view: the bottom (the prompt, the keys) wins.
  assert.equal(keyboardScroll({ top: -50, bottom: 600, vvTop: 0, vvHeight: 480 }), 120);
  // iOS: the visual viewport is offset inside the layout viewport.
  assert.equal(keyboardScroll({ top: 400, bottom: 700, vvTop: 200, vvHeight: 400 }), 100);
});

test("scrollToShow scrolls just enough to show a span, with a margin", () => {
  assert.equal(scrollToShow({ start: 100, end: 120, scroll: 0, view: 200, margin: 8 }), 0);
  assert.equal(scrollToShow({ start: 300, end: 320, scroll: 0, view: 200, margin: 8 }), 128);
  assert.equal(scrollToShow({ start: 50, end: 70, scroll: 100, view: 200, margin: 8 }), 42);
  assert.equal(scrollToShow({ start: 5, end: 20, scroll: 100, view: 200, margin: 8 }), 0);
});

test("fitFontSize shrinks the font for a pane wider than the view, not below a floor", () => {
  // 49 columns fit at 12px (char 7.2px) in 358px: no change.
  assert.equal(fitFontSize({ cols: 49, width: 358, fontSize: 12, charWidth: 7.2 }), null);
  // 60 columns in 358px: 358 / 60 / 0.6 = 9.9px.
  assert.equal(fitFontSize({ cols: 60, width: 358, fontSize: 12, charWidth: 7.2 }), 9.9);
  // 150 columns would need 4px: stop at 7px and scroll sideways.
  assert.equal(fitFontSize({ cols: 150, width: 358, fontSize: 12, charWidth: 7.2 }), 7);
  assert.equal(fitFontSize({ cols: 0, width: 358, fontSize: 12, charWidth: 7.2 }), null);
});

test("keepRows doesn't shrink the terminal for a phone keyboard", () => {
  const prev = { cols: 49, rows: 36 };
  // Typing on a touch screen: the keyboard took the room, keep 36 rows.
  assert.deepEqual(keepRows({ cols: 49, rows: 24 }, prev, true), { cols: 49, rows: 36 });
  // Not typing (a real resize, or a desktop): as measured.
  assert.deepEqual(keepRows({ cols: 49, rows: 24 }, prev, false), { cols: 49, rows: 24 });
  // Taller, or another width (rotation): as measured.
  assert.deepEqual(keepRows({ cols: 49, rows: 40 }, prev, true), { cols: 49, rows: 40 });
  assert.deepEqual(keepRows({ cols: 90, rows: 12 }, prev, true), { cols: 90, rows: 12 });
  assert.deepEqual(keepRows({ cols: 49, rows: 24 }, null, true), { cols: 49, rows: 24 });
});

// Plain-text checks on the files: easy to undo by accident, and a desktop
// browser never shows the difference.
const fs = require("node:fs");
const path = require("node:path");
const read = (f) => fs.readFileSync(path.join(__dirname, "../static", f), "utf8");

test("the terminal's text boxes are 16px on a phone (or iOS zooms in on focus)", () => {
  const css = read("style.css");
  const sink = /\.term-drawer__sink \{([^}]*)\}/.exec(css);
  assert.ok(sink && /font-size: 16px/.test(sink[1]), "the hidden textarea needs font-size: 16px");
  const coarse = css.slice(css.indexOf("@media (pointer: coarse) {\n  .term-drawer__keys"));
  assert.match(coarse.slice(0, coarse.indexOf("\n}")), /\.term-drawer__input \{ font-size: 16px; \}/);
});

test("pages with a terminal let a phone keyboard resize the page", () => {
  for (const page of ["index.html", "chat.html"]) {
    assert.match(read(page), /<meta name="viewport" content="[^"]*interactive-widget=resizes-content/, page);
  }
});

// ── The phone's bottom sheet ──────────────────────────────────────────
const { sheetGesture, sheetHeight, SHEET_MIN_PX } = require("../static/terminal.js");

test("sheetGesture: a tap on the handle hides the sheet", () => {
  assert.deepEqual(sheetGesture({ startH: 844, endH: 842, moved: 3, vh: 844 }), { hide: true });
});

test("sheetGesture: a drag sets the height, full height is remembered as full", () => {
  assert.deepEqual(sheetGesture({ startH: 844, endH: 544, moved: 300, vh: 844 }), { hide: false, height: 544 });
  // Dragged (back) to the top, or near it: full height, whatever the screen.
  assert.deepEqual(sheetGesture({ startH: 544, endH: 830, moved: 286, vh: 844 }), { hide: false, height: null });
  assert.deepEqual(sheetGesture({ startH: 544, endH: 900, moved: 356, vh: 844 }), { hide: false, height: null });
});

test("sheetGesture: dragged below the minimum hides it, keeping the height it had", () => {
  assert.deepEqual(sheetGesture({ startH: 544, endH: SHEET_MIN_PX - 1, moved: 400, vh: 844 }), { hide: true });
});

test("sheetHeight: the stored height, never taller than what's visible above the keyboard", () => {
  assert.equal(sheetHeight(null, 844), 844);
  assert.equal(sheetHeight(544, 844), 544);
  assert.equal(sheetHeight(544, 480), 480); // the keyboard is up
  assert.equal(sheetHeight(100, 844), SHEET_MIN_PX); // an odd stored value
  assert.equal(sheetHeight(null, 120), 120); // a tiny landscape view: all of it
});
