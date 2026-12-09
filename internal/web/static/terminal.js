// Terminal drawer for the chat view (the browser side of the sidebar's
// terminal drawer) and the home screen (shells in the home directory, tied
// to no window: createTerminalDrawer's opts.api). Tabs list the window's terminals (the one shown in the
// tmux drawer, plus those parked in its mo-terms session); the output pane
// mirrors the selected one, colours and cursor included, via tmux
// capture-pane (nothing is attached; a parked terminal is resized to this view,
// see syncSize).
//
// Input has two modes. Live (the default, also on touch screens, with a
// row of Esc/Tab/Ctrl/arrow keys): every keystroke goes straight to the
// shell, so its own Tab completion, suggestions and history search work,
// and each keystroke's answer is the screen right after it. Line: a text
// box sends one line at a time, plus a Ctrl-C button. On a phone the
// drawer keeps itself above the keyboard (keepInView) and the cursor in
// view (followCursor); see the "Phones" helpers below.
// Uses el() from common.js.

const TERM_LIST_MS = 3000;
const TERM_OUTPUT_MS = 1000;

// The home screen's mo tab mirrors what a terminal attached to mo's tmux
// session shows: the TUI (window 0), or, once the TUI switched to a
// session's window, that window's Claude pane, as Claude Code draws it (for
// when the chat view's parsing falls short). tui is the output's report of
// the window in front ({active, name, away, attached}).
function tuiTab(tui) {
  if (!tui || !tui.away) {
    return { label: "mo", away: false, window: null, hint: "Keys go straight to the mo TUI, as if you were at its terminal." };
  }
  const name = String(tui.name || tui.active);
  return {
    label: "mo › " + (name.length > 34 ? name.slice(0, 33) + "…" : name),
    away: true,
    window: tui.active,
    hint: `This is Claude Code's own screen in ${name}, as a terminal shows it. Keys go straight to Claude.`,
  };
}

// tuiInputPath adds the window the browser is showing to a keys, input or
// interrupt path: the server types nothing when another one is in front.
function tuiInputPath(path, tui) {
  return tui && tui.active ? `${path}?view=${encodeURIComponent(tui.active)}` : path;
}
const TERM_LIVE_KEY = "mo.termLive";
// The output's height, set by dragging the drawer's top edge.
const TERM_HEIGHT_KEY = "mo.termHeight";
const TERM_HEIGHT_DEFAULT = 240;
const TERM_FONT_PX = 12; // .term-drawer__output's font size (style.css)
const TERM_HEIGHT_MIN = 80;
const TERM_TRANSCRIPT_MIN = 120; // the transcript keeps at least this much
// A parked terminal is sized to the drawer (columns for the width; rows
// never below this, so full-screen programs and prompts still have room
// and the scrollback fills the rest).
const TERM_MIN_ROWS = 24;
const TERM_MAX_COLS = 400;
const TERM_MAX_ROWS = 200;
const TERM_SIZE_DEBOUNCE_MS = 300;

// liveKeyName maps a keydown to the tmux key name a live terminal sends
// (the server allows the same set, liveKeyNames), or null to leave the key
// to the browser — printable text arrives through the input event instead,
// so keyboard layouts, dead keys and IMEs all work.
function liveKeyName(e) {
  if (e.isComposing || e.metaKey) return null; // Cmd shortcuts stay the browser's
  const mod = (e.ctrlKey ? "C-" : "") + (e.altKey ? "M-" : "") + (e.shiftKey && !e.ctrlKey && !e.altKey ? "S-" : "");
  const arrows = { ArrowUp: "Up", ArrowDown: "Down", ArrowLeft: "Left", ArrowRight: "Right" };
  if (arrows[e.key]) {
    // tmux takes one modifier on an arrow here; pick the first.
    return (mod ? mod.slice(0, 2) : "") + arrows[e.key];
  }
  if (e.ctrlKey && e.shiftKey) return null; // Ctrl+Shift+C/V etc.: the browser's copy and paste
  const plain = {
    Enter: e.altKey ? "M-Enter" : "Enter", Tab: e.shiftKey ? "BTab" : "Tab",
    Backspace: e.altKey || e.ctrlKey ? "M-BSpace" : "BSpace", Delete: "DC", Insert: "IC", Escape: "Escape",
    Home: "Home", End: "End", PageUp: "PPage", PageDown: "NPage",
  };
  if (plain[e.key]) return plain[e.key];
  if (/^F([1-9]|1[0-2])$/.test(e.key)) return e.key;
  if (e.ctrlKey && e.altKey) return null; // AltGr on Linux/Windows: a character, not a shortcut
  if (e.ctrlKey) {
    if (e.key === " ") return "C-Space";
    // e.code, not e.key: the letter's position, whatever the layout or Shift.
    const m = /^Key([A-Z])$/.exec(e.code);
    return m ? "C-" + m[1].toLowerCase() : null;
  }
  if (e.altKey) {
    // On a Mac, Option+letter types a symbol; e.code still names the key.
    const m = /^Key([A-Z])$/.exec(e.code) || /^Digit([0-9])$/.exec(e.code);
    if (m) return "M-" + m[1].toLowerCase();
    return ".,<>/?_-".includes(e.key) && e.key.length === 1 ? "M-" + e.key : null;
  }
  return null;
}

// ── Phones ────────────────────────────────────────────────────────────
// The live terminal's keyboard is a hidden textarea. It always holds
// SINK_PAD, so a phone keyboard has something to delete: Android keyboards
// often send no key event for Backspace, only the deletion, and none at all
// in an empty field.
const SINK_PAD = "\u00a0";

// sinkInput turns the textarea's value after an input event into
// keystrokes: text typed after the pad, Enter for a line break (a keyboard
// that types it rather than sending a key), Backspace for the pad deleted.
function sinkInput(value) {
  if (value === "") return [{ key: "BSpace" }];
  const typed = value.startsWith(SINK_PAD) ? value.slice(SINK_PAD.length) : value;
  const out = [];
  typed.split(/\r\n|\r|\n/).forEach((part, i) => {
    if (i > 0) out.push({ key: "Enter" });
    if (part) out.push({ text: part });
  });
  return out;
}

// keyboardScroll is how far to scroll the page so the box top..bottom (the
// terminal, viewport coordinates) sits in the visible part (the visual
// viewport, which a phone keyboard shrinks). The bottom, where the prompt
// and the keys row are, wins when it doesn't fit.
function keyboardScroll({ top, bottom, vvTop, vvHeight }) {
  const vvBottom = vvTop + vvHeight;
  if (bottom > vvBottom) return Math.round(bottom - vvBottom);
  if (top < vvTop) return Math.round(top - vvTop);
  return 0;
}

// scrollToShow is the scroll position that shows start..end (offsets in a
// scrolling box whose visible size is view), moving as little as it can.
function scrollToShow({ start, end, scroll, view, margin }) {
  if (start - margin < scroll) return Math.max(0, start - margin);
  if (end + margin > scroll + view) return end + margin - view;
  return scroll;
}

// fitFontSize is the font size that fits a pane of cols columns into width
// pixels, for a pane that keeps its own size (Claude's, or one a terminal
// shows): null when it fits at fontSize already, never below 7px (then it
// scrolls sideways).
function fitFontSize({ cols, width, fontSize, charWidth }) {
  if (!(cols > 0) || !(charWidth > 0) || cols * charWidth <= width) return null;
  const ratio = charWidth / fontSize;
  return Math.max(7, Math.floor((width / cols / ratio) * 10) / 10);
}

// keepRows: while typing on a touch screen, the keyboard takes the room,
// not a real resize. Keep the rows the terminal has, so the program in it
// doesn't redraw each time the keyboard opens and closes; the cursor is
// kept in view by scrolling instead.
function keepRows(size, prev, typing) {
  if (typing && prev && size.cols === prev.cols && size.rows < prev.rows) return { cols: size.cols, rows: prev.rows };
  return size;
}

// On a phone the open terminal is a bottom sheet: full height at first,
// its handle dragged down for a shorter one (the page shows above it),
// tapped or dragged below SHEET_MIN_PX to hide it. A height is stored as
// pixels, or null for full height.
const SHEET_MIN_PX = 160;

// sheetGesture says what a touch on the sheet's handle did: hide (a tap,
// or dragged below the minimum), or the new height (null: full).
function sheetGesture({ startH, endH, moved, vh }) {
  if (moved < 6 || endH < SHEET_MIN_PX) return { hide: true };
  if (endH >= vh - 24) return { hide: false, height: null };
  return { hide: false, height: Math.round(endH) };
}

// sheetHeight is the sheet's height for the visible height vh (the visual
// viewport, which the keyboard shrinks): the stored one, never taller than
// what's visible, nor shorter than the minimum unless that's all there is.
function sheetHeight(stored, vh) {
  const h = stored == null ? vh : Math.max(SHEET_MIN_PX, stored);
  return Math.round(Math.min(h, vh));
}

// ANSI colours 0-15, then the 6x6x6 cube and the gray ramp of 256 colours.
function ansi256(n) {
  if (n < 16) return `var(--ansi-${n})`;
  if (n < 232) {
    const c = n - 16, v = (x) => (x ? 55 + x * 40 : 0);
    return `rgb(${v(Math.floor(c / 36))},${v(Math.floor(c / 6) % 6)},${v(c % 6)})`;
  }
  const g = 8 + (n - 232) * 10;
  return `rgb(${g},${g},${g})`;
}

// sgr applies one SGR escape's parameters to the style state.
function sgr(st, params) {
  const p = params === "" ? [0] : params.split(/[;:]/).map((x) => parseInt(x, 10) || 0);
  for (let i = 0; i < p.length; i++) {
    const n = p[i];
    if (n === 0) Object.assign(st, { fg: null, bg: null, bold: false, dim: false, italic: false, underline: false, inverse: false, strike: false });
    else if (n === 1) st.bold = true;
    else if (n === 2) st.dim = true;
    else if (n === 3) st.italic = true;
    else if (n === 4) st.underline = true;
    else if (n === 7) st.inverse = true;
    else if (n === 9) st.strike = true;
    else if (n === 22) st.bold = st.dim = false;
    else if (n === 23) st.italic = false;
    else if (n === 24) st.underline = false;
    else if (n === 27) st.inverse = false;
    else if (n === 29) st.strike = false;
    else if (n >= 30 && n <= 37) st.fg = ansi256(n - 30);
    else if (n >= 90 && n <= 97) st.fg = ansi256(n - 90 + 8);
    else if (n >= 40 && n <= 47) st.bg = ansi256(n - 40);
    else if (n >= 100 && n <= 107) st.bg = ansi256(n - 100 + 8);
    else if (n === 39) st.fg = null;
    else if (n === 49) st.bg = null;
    else if (n === 38 || n === 48) {
      let color = null;
      if (p[i + 1] === 5) { color = ansi256(p[i + 2] & 255); i += 2; }
      else if (p[i + 1] === 2) { color = `rgb(${p[i + 2] & 255},${p[i + 3] & 255},${p[i + 4] & 255})`; i += 4; }
      if (n === 38) st.fg = color; else st.bg = color;
    }
  }
}

function styleCSS(st) {
  let fg = st.fg, bg = st.bg;
  if (st.inverse) { fg = st.bg || "var(--term-bg)"; bg = st.fg || "var(--term-text)"; }
  let css = "";
  if (fg) css += `color:${fg};`;
  if (bg) css += `background:${bg};`;
  if (st.bold) css += "font-weight:700;";
  if (st.dim) css += "opacity:0.6;";
  if (st.italic) css += "font-style:italic;";
  if (st.underline || st.strike) css += `text-decoration:${st.underline ? "underline " : ""}${st.strike ? "line-through" : ""};`;
  return css;
}

// cellWidth is how many terminal cells a character takes (tmux's cursor
// column counts cells): 0 for combining marks, 2 for wide East Asian
// characters and emoji, else 1. An approximation of wcwidth.
function cellWidth(ch) {
  const c = ch.codePointAt(0);
  if ((c >= 0x300 && c < 0x370) || (c >= 0x200b && c <= 0x200f) || (c >= 0xfe00 && c <= 0xfe0f)) return 0;
  if ((c >= 0x1100 && c <= 0x115f) || (c >= 0x2e80 && c <= 0xa4cf) || (c >= 0xac00 && c <= 0xd7a3) ||
      (c >= 0xf900 && c <= 0xfaff) || (c >= 0xfe30 && c <= 0xfe4f) || (c >= 0xff00 && c <= 0xff60) ||
      (c >= 0xffe0 && c <= 0xffe6) || (c >= 0x1f300 && c <= 0x1faff) || (c >= 0x20000 && c <= 0x3fffd)) return 2;
  return 1;
}

// termLinks finds the http(s) URLs in a line of terminal text, as
// [{start, end, url}] in string offsets. A URL is printable ASCII only, so
// a box border drawn right after it stays out, and trailing punctuation or
// a closing bracket the URL didn't open is left off.
function termLinks(text) {
  const links = [];
  const re = /\bhttps?:\/\/[!#-&(-;=?-_a-~]+/g;
  let m;
  while ((m = re.exec(text))) {
    let url = m[0];
    for (;;) {
      const c = url[url.length - 1];
      const open = { ")": "(", "]": "[", "}": "{" }[c];
      if (/[.,:;!?*_~]/.test(c)) url = url.slice(0, -1);
      else if (open && url.split(open).length < url.split(c).length) url = url.slice(0, -1);
      else break;
    }
    if (!/^https?:\/\/[^/?#]/.test(url)) continue;
    links.push({ start: m.index, end: m.index + url.length, url });
  }
  return links;
}

// screenLinks finds the links on a capture's plain lines, as one list per
// line in that line's own offsets. The capture keeps tmux's wraps (so the
// cursor lines up), so a line that fills all cols columns is read joined
// with the next one: a long URL continues across lines. Without cols, each
// line stands alone.
function screenLinks(lines, cols) {
  const out = lines.map(() => []);
  const cells = (s) => { let n = 0; for (const ch of s) n += cellWidth(ch); return n; };
  for (let first = 0; first < lines.length;) {
    let last = first, text = lines[first];
    const starts = [0];
    while (cols > 0 && last + 1 < lines.length && cells(lines[last]) >= cols) {
      starts.push(text.length);
      text += lines[++last];
    }
    for (const l of termLinks(text)) {
      for (let i = first; i <= last; i++) {
        const s = starts[i - first];
        const a = Math.max(l.start, s), b = Math.min(l.end, s + lines[i].length);
        if (a < b) out[i].push({ start: a - s, end: b - s, url: l.url });
      }
    }
    first = last + 1;
  }
  return out;
}

// termLinkEl is the anchor a terminal link is drawn in: always a new tab.
function termLinkEl(url) {
  return el("a", { class: "term-link", href: url, target: "_blank", rel: "noopener noreferrer" });
}

// linkedText is plain text with its URLs as links (a shell's output file).
function linkedText(text) {
  const frag = document.createDocumentFragment();
  let pos = 0;
  for (const l of termLinks(text)) {
    if (l.start > pos) frag.appendChild(document.createTextNode(text.slice(pos, l.start)));
    frag.appendChild(termLinkEl(l.url)).textContent = l.url;
    pos = l.end;
  }
  if (pos < text.length) frag.appendChild(document.createTextNode(text.slice(pos)));
  return frag;
}

// renderScreen turns a capture (text with tmux's SGR escapes, plus the
// cursor) into styled spans, URLs wrapped in links. Built as DOM nodes,
// never innerHTML. Blank lines below both the text and the cursor are left
// out.
function renderScreen(screen, showCursor) {
  const lines = (screen.text || "").split("\n");
  const plain = (l) => l.replace(/\x1b\[[0-9;:?]*[A-Za-z]/g, "").trim();
  let last = lines.length - 1;
  while (last > 0 && last > screen.cursorLine && plain(lines[last]) === "") last--;
  const frag = document.createDocumentFragment();
  const st = { fg: null, bg: null };
  // SGR (kept), any other CSI, OSC (hyperlinks, titles) and lone escapes (dropped).
  const esc = /\x1b(?:\[([0-9;:?]*)([A-Za-z])|\][^\x07\x1b]*(?:\x07|\x1b\\)?|.?)/g;
  const rows = []; // per line: [text, css] runs
  for (let li = 0; li <= last; li++) {
    const line = lines[li];
    const runs = [];
    let pos = 0, m;
    esc.lastIndex = 0;
    while ((m = esc.exec(line))) {
      if (m.index > pos) runs.push([line.slice(pos, m.index), styleCSS(st)]);
      if (m[2] === "m" && !m[1].includes("?")) sgr(st, m[1]);
      pos = esc.lastIndex;
    }
    if (pos < line.length) runs.push([line.slice(pos), styleCSS(st)]);
    rows.push(runs);
  }
  // Links are found in the lines' plain text; at is the offset in a line.
  const lineLinks = screenLinks(rows.map((runs) => runs.map((r) => r[0]).join("")), screen.cols);
  for (let li = 0; li <= last; li++) {
    const runs = rows[li], links = lineLinks[li];
    const cursorHere = showCursor && screen.cursorVisible && li === screen.cursorLine;
    let col = 0, placed = false, at = 0, next = 0, into = frag;
    for (const [text, css] of runs) {
      let chunk = "";
      const flush = () => {
        if (!chunk) return;
        const span = document.createElement("span");
        if (css) span.style.cssText = css;
        span.textContent = chunk;
        into.appendChild(span);
        chunk = "";
      };
      for (const ch of text) {
        if (into !== frag && at >= links[next - 1].end) { flush(); into = frag; }
        if (into === frag && next < links.length && at >= links[next].start) {
          flush();
          into = frag.appendChild(termLinkEl(links[next++].url));
        }
        at += ch.length;
        if (cursorHere && !placed && col >= screen.cursorCol) {
          flush();
          into.appendChild(el("span", { class: "term-cursor", text: ch }));
          placed = true;
          col += cellWidth(ch);
          continue;
        }
        chunk += ch;
        col += cellWidth(ch);
      }
      flush();
    }
    if (cursorHere && !placed) {
      if (screen.cursorCol > col) frag.appendChild(document.createTextNode(" ".repeat(screen.cursorCol - col)));
      frag.appendChild(el("span", { class: "term-cursor", text: " " }));
    }
    if (li < last) frag.appendChild(document.createTextNode("\n"));
  }
  return frag;
}

// opts: api(id) gives the terminals' base path (default: the window id's
// drawer), shells: false leaves out Claude's Bash shells, heightKey is
// where the output's height is remembered, startTUI is the path that
// starts the main TUI (the home screen: its pane is listed with tui set,
// and "Start mo" shows while it isn't).
function createTerminalDrawer(root, opts = {}) {
  const withShells = opts.shells !== false;
  const heightKey = opts.heightKey || TERM_HEIGHT_KEY;
  const tabsEl = el("div", { class: "term-drawer__tabs" });
  const newBtn = el("button", { class: "term-drawer__new", type: "button", text: "New terminal" });
  const toggleBtn = el("button", { class: "term-drawer__toggle", type: "button", text: "Hide" });
  const closeBtn = el("button", { class: "term-drawer__toggle", type: "button", text: "Close", title: "Close this terminal" });
  const fullBtn = el("button", { class: "term-drawer__toggle", type: "button", "aria-pressed": "false" });
  const startBtn = el("button", {
    class: "term-drawer__new", type: "button", text: "Start mo", hidden: "",
    title: "The mo TUI isn't running: start it in window 0 of its tmux session, where `mo` would",
  });
  // The mo tab showing a session's Claude pane: back to the TUI, or that
  // session's chat view.
  const backBtn = el("button", { class: "term-drawer__new", type: "button", text: "Back to mo", hidden: "", title: "Show the mo TUI again (window 0 of its tmux session)" });
  const chatLink = el("a", { class: "term-drawer__new", href: "/", text: "Open chat", hidden: "", title: "This session's chat view" });
  const errorEl = el("span", { class: "term-drawer__error" });
  const emptyEl = el("span", { class: "term-drawer__empty", text: "No terminals" });
  const outputEl = el("pre", { class: "term-drawer__output" });
  // The live terminal's keyboard: an offscreen textarea, so typed text
  // (any layout, IME or phone keyboard) arrives through its input event.
  const sink = el("textarea", {
    class: "term-drawer__sink", autocomplete: "off", autocapitalize: "off", autocorrect: "off", spellcheck: "false",
    enterkeyhint: "enter", rows: "1", "aria-label": "Terminal (keys go straight to the shell)",
  });
  sink.value = SINK_PAD;
  const hintEl = el("div", {
    class: "term-drawer__hint",
    text: "Keys go straight to the shell: Tab completes, ↑ and Ctrl-R search history. Select text to copy.",
    title: "The browser keeps Ctrl-W, Ctrl-T and Ctrl-N; use Alt-Backspace to delete a word.",
  });
  // A phone keyboard has no Tab, Esc, Ctrl or arrows: on touch screens a
  // row of them sits under the live terminal. Ctrl is sticky, applying to
  // the next letter typed (or arrow tapped).
  const ctrlKey = el("button", { class: "term-key", type: "button", text: "Ctrl", "aria-pressed": "false", title: "Ctrl for the next key" });
  const keysRow = el("div", { class: "term-drawer__keys" }, [
    ...[["Esc", "Escape"], ["Tab", "Tab"]].map(([label, key]) => el("button", { class: "term-key", type: "button", text: label, "data-key": key })),
    ctrlKey,
    ...[["↑", "Up"], ["↓", "Down"], ["←", "Left"], ["→", "Right"]].map(([label, key]) => el("button", { class: "term-key", type: "button", text: label, "data-key": key, "aria-label": key })),
    el("button", { class: "term-key", type: "button", text: "^C", "data-key": "C-c", "aria-label": "Ctrl-C" }),
  ]);
  const liveBtn = el("button", { class: "term-drawer__toggle", type: "button", title: "Send each key to the shell, or type a whole line first" });
  const input = el("input", { class: "term-drawer__input", type: "text", autocomplete: "off", spellcheck: "false", "aria-label": "Terminal command" });
  const ctrlC = el("button", { class: "term-drawer__ctrlc", type: "button", text: "Ctrl-C", title: "Interrupt the running command" });
  const form = el("form", { class: "term-drawer__line" }, [el("span", { class: "term-drawer__prompt", text: "$" }), input, ctrlC]);
  const body = el("div", { class: "term-drawer__body" }, [outputEl, sink, hintEl, keysRow, form]);
  const handle = el("div", {
    class: "term-drawer__handle", role: "separator", tabindex: "0",
    "aria-orientation": "horizontal", "aria-label": "Resize terminal",
    title: "Drag to resize, double-click to maximize",
  });
  // While the sheet is open the drawer leaves the page; this keeps its
  // bar's place, so the page doesn't move under it.
  const placeholder = el("div", { class: "term-drawer__place", hidden: "" });
  root.after(placeholder);
  root.replaceChildren(
    handle,
    el("div", { class: "term-drawer__bar" }, [tabsEl, emptyEl, startBtn, backBtn, chatLink, newBtn, el("span", { class: "term-drawer__spacer" }), errorEl, liveBtn, fullBtn, closeBtn, toggleBtn]),
    body
  );

  let windowID = null;
  let available = false; // the window has a state row — only then poll
  let terminals = [];
  let shells = []; // Claude's own Bash-tool shells: read-only tabs
  let selected = null; // tab key: a pane id (no "%"), or "s<pid>" for a shell
  let open = false; // collapsed until a tab, Show or New terminal opens it; the open tab or Hide collapses it
  let full = false; // full screen: the drawer covers the whole page
  let sheetOn = false; // a phone's bottom sheet (sheetMode): the open drawer, fixed over the page
  let sheetH = (() => { // its height: px, or null for full height
    try {
      const v = Number(localStorage.getItem(heightKey + ".sheet"));
      return v > 0 ? v : null;
    } catch { return null; }
  })();
  let tabsKey = null; // last rendered tab data — unchanged polls don't rebuild (keeps clicks)
  let listed = false; // the list has loaded once (Start mo waits for it)
  let wantTUI = false; // Start mo was pressed: open the TUI's tab once it's listed
  let lastOutput = null;
  let tuiView = null; // the mo tab's window in front, from its last output (tuiTab)
  let lastScreen = null; // the selected terminal's last capture, redrawn when focus moves
  let gen = 0; // bumped on window switch; stale responses are dropped
  let outSeq = 0; // bumped by each live keystroke batch; older polls are dropped
  let live = (() => {
    try {
      const v = localStorage.getItem(TERM_LIVE_KEY);
      if (v !== null) return v === "1";
    } catch {}
    return true;
  })();
  let ctrlArmed = false; // the keys row's sticky Ctrl
  let pending = []; // live keystrokes not sent yet
  let sending = false;

  const base = () => opts.api ? opts.api(windowID) : `/api/sessions/${encodeURIComponent(windowID)}/terminals`;

  function setError(msg) {
    errorEl.textContent = msg || "";
  }

  const isShell = (key) => typeof key === "string" && key.startsWith("s");
  const isTUI = (key) => terminals.some((t) => t.tui && t.id === key);

  // tabs merges the window's terminals and Claude's shells into one strip.
  function tabs() {
    return [
      ...terminals.map((t) => t.tui ? {
        key: t.id, label: tuiTab(tuiView).label, mark: " is-tui",
        title: (tuiTab(tuiView).away
          ? "A session's Claude pane, where the mo TUI switched to (Back to mo returns)"
          : "The running mo TUI (window 0 of its tmux session)") +
          (t.visible ? ": a terminal is attached to it, so it keeps that terminal's size" : ""),
      } : {
        key: t.id, label: t.name, mark: t.visible ? " is-visible" : "",
        title: `${t.cwd}${t.visible ? " — shown in the tmux drawer" : ""}`,
      }),
      ...shells.map((sh) => ({
        key: "s" + sh.id, label: `claude: ${sh.command}`, mark: " is-shell", output: sh.output,
        title: `Claude's Bash shell (read-only), started ${sh.started}`,
      })),
    ];
  }

  function render() {
    const all = tabs();
    const key = JSON.stringify([all, selected, open]);
    if (key !== tabsKey) {
      tabsKey = key;
      tabsEl.replaceChildren(...all.map((t) => {
        const tab = el("button", {
          class: "term-tab" + (t.key === selected ? " is-selected" : ""),
          type: "button",
          title: t.title,
        }, [
          el("span", { class: "term-tab__mark" + t.mark }),
          el("span", { class: "term-tab__label", text: t.label }),
        ]);
        tab.addEventListener("click", () => {
          // Tapping the open tab again collapses the drawer, like Hide.
          if (open && selected === t.key) {
            open = false;
            render();
            return;
          }
          selected = t.key;
          open = true;
          sentSize.delete(sizeKey(t.key));
          lastOutput = null;
          lastScreen = null;
          pending = [];
          render();
          focusInput();
          refreshOutput();
        });
        return tab;
      }));
    }
    // With no tabs the drawer is just its bar: nothing to show or hide.
    const any = all.length > 0;
    emptyEl.hidden = any;
    toggleBtn.hidden = !any;
    toggleBtn.textContent = open ? "Hide" : "Show";
    body.hidden = !open || !any;
    if (full && (body.hidden || sheetMode())) setFull(false);
    setSheet(sheetMode() && open && any);
    fullBtn.hidden = !any || sheetMode(); // a phone's open terminal is the sheet
    fullBtn.textContent = full ? (window.matchMedia("(max-width: 600px)").matches ? "Exit" : "Exit full screen") : "Full screen";
    fullBtn.title = full ? "Back to the page (Esc when the terminal doesn't have the keyboard)" : "Fill the window with the terminal";
    fullBtn.setAttribute("aria-pressed", String(full));
    handle.hidden = body.hidden || full;
    if (!body.hidden) applyHeight(height);
    const writable = !!selected && !isShell(selected); // shells are read-only
    form.hidden = !writable || live;
    hintEl.hidden = !writable || !live;
    const tuiNow = isTUI(selected) ? tuiTab(tuiView) : null;
    hintEl.textContent = tuiNow
      ? tuiNow.hint
      : "Keys go straight to the shell: Tab completes, ↑ and Ctrl-R search history. Select text to copy.";
    backBtn.hidden = !(tuiNow && tuiNow.away && opts.startTUI);
    chatLink.hidden = !(tuiNow && tuiNow.away);
    if (tuiNow && tuiNow.away) chatLink.href = `/chat?window=${encodeURIComponent(tuiNow.window)}`;
    startBtn.hidden = !opts.startTUI || !listed || terminals.some((t) => t.tui);
    keysRow.hidden = !writable || !live;
    sink.disabled = !writable || !live;
    outputEl.classList.toggle("is-live", writable && live);
    outputEl.classList.toggle("is-wrap", isShell(selected));
    closeBtn.hidden = !writable || isTUI(selected); // quit mo with its own keys
    liveBtn.hidden = !writable;
    const narrow = window.matchMedia("(max-width: 600px)").matches;
    liveBtn.textContent = live ? (narrow ? "Line" : "Line input") : (narrow ? "Live" : "Live keys");
    newBtn.textContent = narrow ? "+" : "New terminal";
    newBtn.setAttribute("aria-label", "New terminal");
    backBtn.textContent = narrow ? "Back" : "Back to mo";
    chatLink.textContent = narrow ? "Chat" : "Open chat";
    syncSize();
  }

  // focusInput puts the caret in the command line (or the live terminal)
  // once the drawer opens on a writable terminal, so typing works without
  // another click. Not on touch devices, where focusing would pop the
  // on-screen keyboard over the output.
  function focusInput() {
    if (!selected || isShell(selected) || body.hidden || window.matchMedia("(pointer: coarse)").matches) return;
    (live ? sink : input).focus({ preventScroll: true });
  }

  // Resizing: the drawer's top edge drags the output taller or shorter.
  // Only the browser's view changes; the tmux pane is never resized, the
  // capture's scrollback just fills the extra room.
  let height = (() => {
    try {
      const v = parseInt(localStorage.getItem(heightKey), 10);
      if (v >= TERM_HEIGHT_MIN) return v;
    } catch {}
    return TERM_HEIGHT_DEFAULT;
  })();

  // maxHeight is the tallest output that still leaves the transcript
  // TERM_TRANSCRIPT_MIN: the transcript is the flexible part, so whatever
  // it has above that minimum can go to the drawer.
  function maxHeight() {
    if (body.hidden) return Infinity;
    const transcript = root.parentElement && root.parentElement.querySelector(".chat-transcript");
    // No transcript (the home screen): most of the window.
    if (!transcript) return Math.max(TERM_HEIGHT_MIN, Math.round(window.innerHeight * 0.8));
    return Math.max(TERM_HEIGHT_MIN, outputEl.offsetHeight + transcript.clientHeight - TERM_TRANSCRIPT_MIN);
  }

  // applyHeight shows the output at h (clamped), staying at the bottom if
  // it was there. The stored preference is left alone, so a small window
  // doesn't shrink it for good.
  function applyHeight(h) {
    const pinned = outputEl.scrollHeight - outputEl.scrollTop - outputEl.clientHeight < 24;
    const clamped = Math.round(Math.max(TERM_HEIGHT_MIN, Math.min(h, maxHeight())));
    root.style.setProperty("--term-h", `${clamped}px`);
    if (pinned) outputEl.scrollTop = outputEl.scrollHeight;
    handle.setAttribute("aria-valuenow", String(clamped));
    return clamped;
  }

  function setHeight(h) {
    height = applyHeight(h);
    try { localStorage.setItem(heightKey, String(height)); } catch {}
    syncSize();
  }

  // Sizing: the columns and rows the output has room for, measured with a
  // probe line in the output's own font.
  const probe = el("span", { class: "term-drawer__probe", "aria-hidden": "true", text: "M".repeat(40) });
  body.appendChild(probe); // not in the output: showScreen replaces its children
  function gridSize() {
    const cs = getComputedStyle(outputEl);
    const charW = probe.getBoundingClientRect().width / 40;
    // The probe's line, not the output's: fitPane may have scaled the output.
    const lineH = probe.getBoundingClientRect().height || TERM_FONT_PX * 1.6;
    const w = outputEl.clientWidth - parseFloat(cs.paddingLeft) - parseFloat(cs.paddingRight);
    const h = outputEl.clientHeight - parseFloat(cs.paddingTop) - parseFloat(cs.paddingBottom);
    if (!(charW > 0) || !(w > 0)) return null;
    return {
      cols: Math.min(TERM_MAX_COLS, Math.floor(w / charW)),
      rows: Math.min(TERM_MAX_ROWS, Math.max(TERM_MIN_ROWS, Math.floor(h / lineH))),
    };
  }

  // syncSize tells the server how big this browser's view of the selected
  // terminal is, so its lines wrap at the drawer's width (a phone's 50
  // columns, a desktop's 200). Only the browser that is looking sends it,
  // and only when the size changed since it last did: with two devices open
  // the last one to look wins, and looking again (a tab click, the page
  // coming back to the front) takes the size back. A terminal shown in the
  // tmux window keeps its size (the answer says so) and scrolls sideways.
  const sentSize = new Map(); // sizeKey(pane) -> "<cols>x<rows>"
  // A terminal shown elsewhere keeps its size; when that changes (the TUI's
  // terminal detaches) the key changes, so the size is sent again.
  const sizeKey = (pane) => `${windowID}/${pane}/${(terminals.find((t) => t.id === pane) || {}).visible ? "v" : ""}`;
  async function syncSize() {
    if (!windowID || !available || !open || body.hidden || !selected || isShell(selected)) return;
    if (isTUI(selected) && tuiTab(tuiView).away) return; // Claude's pane: never resized from here
    const g = gen, pane = selected;
    const key = sizeKey(pane);
    const last = (sentSize.get(key) || "").split("x").map(Number);
    const measured = gridSize();
    if (!measured || measured.cols < 20) return;
    const size = keepRows(measured, last.length === 2 ? { cols: last[0], rows: last[1] } : null, coarse() && typing());
    const want = `${size.cols}x${size.rows}`;
    if (sentSize.get(key) === want) return;
    sentSize.set(key, want);
    try {
      const data = await call("POST", `${base()}/${pane}/size`, size);
      if (g === gen && pane === selected && data.resized) refreshOutput();
    } catch (err) {
      sentSize.delete(key);
      if (g === gen) setError(err.message);
    }
  }
  let sizeTimer = null;
  function syncSizeSoon() {
    clearTimeout(sizeTimer);
    sizeTimer = setTimeout(syncSize, TERM_SIZE_DEBOUNCE_MS);
  }

  // The sheet's handle: drag for a shorter (or full) sheet, tap or drag it
  // down out of the way to hide it (sheetGesture).
  function dragSheet(e) {
    const startY = e.clientY;
    const vv = window.visualViewport;
    const vh = () => Math.round(vv ? vv.height : window.innerHeight);
    const startH = root.getBoundingClientRect().height;
    let endH = startH, moved = 0;
    const move = (ev) => {
      moved = Math.max(moved, Math.abs(ev.clientY - startY));
      endH = startH + startY - ev.clientY;
      root.style.setProperty("--term-sheet-h", `${Math.round(Math.max(48, Math.min(endH, vh())))}px`);
    };
    const done = () => {
      handle.removeEventListener("pointermove", move);
      handle.removeEventListener("pointerup", done);
      handle.removeEventListener("pointercancel", done);
      const g = sheetGesture({ startH, endH, moved, vh: vh() });
      if (g.hide) {
        open = false;
        render();
        return;
      }
      sheetH = g.height;
      try {
        if (sheetH == null) localStorage.removeItem(heightKey + ".sheet");
        else localStorage.setItem(heightKey + ".sheet", String(sheetH));
      } catch {}
      fitViewport();
      syncSizeSoon();
    };
    handle.addEventListener("pointermove", move);
    handle.addEventListener("pointerup", done);
    handle.addEventListener("pointercancel", done);
  }

  handle.addEventListener("pointerdown", (e) => {
    if (e.button !== 0) return;
    e.preventDefault();
    handle.setPointerCapture(e.pointerId);
    if (sheetOn) return dragSheet(e);
    const startY = e.clientY;
    const startH = outputEl.offsetHeight;
    document.body.classList.add("is-resizing-term");
    const move = (ev) => applyHeight(startH + startY - ev.clientY);
    const done = () => {
      handle.removeEventListener("pointermove", move);
      handle.removeEventListener("pointerup", done);
      handle.removeEventListener("pointercancel", done);
      document.body.classList.remove("is-resizing-term");
      setHeight(outputEl.offsetHeight);
    };
    handle.addEventListener("pointermove", move);
    handle.addEventListener("pointerup", done);
    handle.addEventListener("pointercancel", done);
  });

  // Double-click toggles between the default and the tallest height.
  handle.addEventListener("dblclick", () => {
    if (sheetOn) return;
    const max = maxHeight();
    setHeight(outputEl.offsetHeight >= max - 1 ? TERM_HEIGHT_DEFAULT : max);
  });

  handle.addEventListener("keydown", (e) => {
    const step = e.shiftKey ? 80 : 20;
    const cur = outputEl.offsetHeight;
    let h = null;
    if (e.key === "ArrowUp") h = cur + step;
    else if (e.key === "ArrowDown") h = cur - step;
    else if (e.key === "Home") h = maxHeight();
    else if (e.key === "End") h = TERM_HEIGHT_MIN;
    if (h === null) return;
    e.preventDefault();
    setHeight(h);
  });

  // A smaller window takes room back from the drawer; a larger one gives
  // the stored height back.
  window.addEventListener("resize", () => { if (!body.hidden) applyHeight(height); render(); syncSizeSoon(); keepInViewSoon(); });

  function showScreen(screen) {
    lastScreen = screen;
    const showCursor = live && !isShell(selected);
    const key = JSON.stringify([screen, showCursor, document.activeElement === sink]);
    if (key === lastOutput) return;
    // Follow new output only if already scrolled to the bottom.
    const pinned = outputEl.scrollHeight - outputEl.scrollTop - outputEl.clientHeight < 24;
    lastOutput = key;
    fitPane(screen);
    outputEl.replaceChildren(renderScreen(screen, showCursor));
    if (pinned) outputEl.scrollTop = outputEl.scrollHeight;
    if (document.activeElement === sink) followCursor();
  }

  // keepsSize: the selected pane keeps its own size (resizing it from here
  // is refused): a session's Claude pane in the mo tab, or a terminal a
  // tmux window shows.
  const keepsSize = (pane) => (isTUI(pane) && tuiTab(tuiView).away) || !!(terminals.find((t) => t.id === pane) || {}).visible;

  // fitPane shrinks the font for such a pane when it's wider than the view
  // (fitFontSize), so its lines aren't cut off on a phone.
  function fitPane(screen) {
    let size = null;
    if (keepsSize(selected) && screen && screen.cols) {
      const cs = getComputedStyle(outputEl);
      const width = outputEl.clientWidth - parseFloat(cs.paddingLeft) - parseFloat(cs.paddingRight);
      size = fitFontSize({ cols: screen.cols, width, fontSize: TERM_FONT_PX, charWidth: probe.getBoundingClientRect().width / 40 });
    }
    outputEl.style.fontSize = size ? `${size}px` : "";
  }

  // followCursor keeps the cursor in view while typing: a program that
  // draws the whole screen (a TUI, Claude Code) may have it anywhere, and
  // the keyboard leaves only part of the rows visible.
  function followCursor() {
    const c = outputEl.querySelector(".term-cursor");
    if (!c) return;
    const o = outputEl.getBoundingClientRect(), r = c.getBoundingClientRect();
    const lineH = r.height || 19;
    outputEl.scrollTop = scrollToShow({ start: r.top - o.top + outputEl.scrollTop, end: r.bottom - o.top + outputEl.scrollTop, scroll: outputEl.scrollTop, view: outputEl.clientHeight, margin: lineH });
    outputEl.scrollLeft = scrollToShow({ start: r.left - o.left + outputEl.scrollLeft, end: r.right - o.left + outputEl.scrollLeft, scroll: outputEl.scrollLeft, view: outputEl.clientWidth, margin: r.width * 4 });
  }

  // queueKeys adds live keystrokes and sends them; while a batch is in
  // flight, new ones collect and go together, in order.
  function queueKeys(items) {
    for (const it of items) {
      const prev = pending[pending.length - 1];
      if (it.text && prev && prev.text) prev.text += it.text;
      else pending.push(it);
    }
    sendKeys();
  }

  async function sendKeys() {
    if (sending || !pending.length || !selected || isShell(selected)) return;
    const g = gen, pane = selected;
    const batch = pending;
    pending = [];
    sending = true;
    const seq = ++outSeq;
    try {
      const keys = batch.filter((k) => !k.paste);
      const paste = batch.filter((k) => k.paste).map((k) => k.paste).join("");
      if (keys.length) {
        const data = await call("POST", inputPath(pane, "keys"), { keys });
        if (g === gen && pane === selected && seq === outSeq) showScreen(data);
      }
      if (paste) {
        const data = await call("POST", inputPath(pane, "keys"), { paste });
        if (g === gen && pane === selected && seq === outSeq) showScreen(data);
      }
      setError("");
      outputEl.scrollTop = outputEl.scrollHeight;
      // A command may still be printing: look again soon rather than in a second.
      if (batch.some((k) => k.key === "Enter")) setTimeout(refreshOutput, 250);
    } catch (err) {
      if (g === gen) setError(err.message);
      if (g === gen && isTUI(pane)) setTimeout(refreshOutput, 0); // another window may be in front
    } finally {
      sending = false;
      if (g === gen) sendKeys(); else pending = [];
    }
  }

  // setTUIView takes the mo tab's window in front from its output; the tab
  // label, hint and buttons follow it.
  function setTUIView(tui) {
    const was = JSON.stringify(tuiView);
    tuiView = tui || null;
    if (JSON.stringify(tuiView) === was) return;
    lastOutput = null; // draw again, fitted for the new window
    render();
  }

  // inputPath is where keys, a line or Ctrl-C go; the mo tab names the
  // window it shows, and a 409 means another one is in front now.
  const inputPath = (pane, what) => {
    const path = `${base()}/${pane}/${what}`;
    return isTUI(pane) ? tuiInputPath(path, tuiView) : path;
  };

  async function call(method, path, payload) {
    const res = await fetch(path, {
      method,
      headers: payload ? { "Content-Type": "application/json" } : undefined,
      body: payload ? JSON.stringify(payload) : undefined,
    });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(data.error || `request failed (${res.status})`);
    return data;
  }

  async function refreshList() {
    if (!windowID || !available || document.visibilityState !== "visible") return;
    const g = gen;
    try {
      const [list, shellList] = await Promise.all([
        call("GET", base()),
        // No live session (yet) means no shells, not an error.
        withShells ? call("GET", `/api/sessions/${encodeURIComponent(windowID)}/shells`).catch(() => []) : [],
      ]);
      if (g !== gen) return;
      terminals = list || [];
      shells = shellList || [];
      listed = true;
      const tui = wantTUI && terminals.find((t) => t.tui);
      if (tui) {
        wantTUI = false;
        selected = tui.id;
        open = true;
        lastOutput = null;
        setTimeout(refreshOutput, 0);
      }
      const all = tabs();
      if (!all.some((t) => t.key === selected)) {
        selected = (terminals.find((t) => t.visible) || terminals[0] || {}).id || (all[0] || {}).key || null;
        lastOutput = null;
      }
      setError("");
      render();
    } catch (err) {
      if (g === gen) setError(err.message);
    }
  }

  async function refreshOutput() {
    if (!windowID || !available || !selected || !open || document.visibilityState !== "visible") return;
    const g = gen, pane = selected;
    const shell = isShell(pane) ? shells.find((sh) => "s" + sh.id === pane) : null;
    // The tab label is cut short; the output starts with the whole command.
    const header = shell ? `$ ${shell.command}\n\n` : "";
    if (isShell(pane) && !(shell || {}).output) {
      outputEl.textContent = header + "This shell has no output file to show.";
      lastOutput = null;
      return;
    }
    const path = isShell(pane)
      ? `/api/sessions/${encodeURIComponent(windowID)}/shells/${pane.slice(1)}/output`
      : `${base()}/${pane}/output`;
    const seq = outSeq;
    try {
      const data = await call("GET", path);
      // A keystroke answered meanwhile carries a newer screen.
      if (g !== gen || pane !== selected || seq !== outSeq || sending) return;
      if (!isShell(pane)) {
        // The window in front first: it decides how the screen is drawn
        // (a session's Claude pane keeps its size, fitPane).
        if (isTUI(pane)) setTUIView(data.tui);
        showScreen(data);
        return;
      }
      if (data.text === lastOutput) return;
      const pinned = outputEl.scrollHeight - outputEl.scrollTop - outputEl.clientHeight < 24;
      lastOutput = data.text;
      outputEl.replaceChildren(linkedText(header + (data.text || "No output yet.")));
      if (pinned) outputEl.scrollTop = outputEl.scrollHeight;
    } catch (err) {
      if (g === gen) refreshList(); // the pane probably went away
    }
  }

  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    if (!selected || isShell(selected)) return;
    try {
      await call("POST", inputPath(selected, "input"), { text: input.value });
      input.value = "";
      setError("");
      outputEl.scrollTop = outputEl.scrollHeight;
      setTimeout(refreshOutput, 150);
    } catch (err) {
      setError(err.message);
    }
  });

  sink.addEventListener("keydown", (e) => {
    // Ctrl-C with text selected copies, as in a terminal emulator.
    if (e.ctrlKey && !e.shiftKey && !e.altKey && e.code === "KeyC" && String(window.getSelection())) return;
    // Ctrl-V pastes through the paste event below.
    if (e.ctrlKey && !e.shiftKey && !e.altKey && e.code === "KeyV") return;
    const key = liveKeyName(e);
    if (!key) return;
    e.preventDefault();
    e.stopPropagation(); // e.g. Ctrl-P is the shell's, not quick open's
    queueKeys([{ key }]);
  });
  // The textarea keeps SINK_PAD with the caret after it (sinkInput).
  function resetSink() {
    sink.value = SINK_PAD;
    try { sink.setSelectionRange(SINK_PAD.length, SINK_PAD.length); } catch {}
  }
  function fromSink() {
    const items = sinkInput(sink.value);
    resetSink();
    const keys = [];
    for (const it of items) {
      if (it.text) keys.push(...withCtrl(it.text));
      else { setCtrl(false); keys.push(it); }
    }
    if (keys.length) queueKeys(keys);
  }
  sink.addEventListener("input", (e) => {
    if (e.isComposing) return;
    fromSink();
  });
  sink.addEventListener("compositionend", fromSink);

  function setCtrl(on) {
    ctrlArmed = on;
    ctrlKey.classList.toggle("is-on", on);
    ctrlKey.setAttribute("aria-pressed", String(on));
  }
  // withCtrl turns typed text into keystrokes, applying an armed Ctrl to
  // its first letter (or space); anything else just disarms it.
  function withCtrl(text) {
    if (!ctrlArmed) return [{ text }];
    setCtrl(false);
    const c = text[0].toLowerCase();
    const key = c === " " ? "C-Space" : /[a-z]/.test(c) ? "C-" + c : null;
    if (!key) return [{ text }];
    return text.length > 1 ? [{ key }, { text: text.slice(1) }] : [{ key }];
  }
  // The keys row must not take focus from the sink, or the phone keyboard
  // would close: pointerdown is cancelled and the key sent on click. Nor
  // does it give the sink focus: the keyboard only opens when the output
  // is tapped.
  keysRow.addEventListener("pointerdown", (e) => { if (e.target.closest(".term-key")) e.preventDefault(); });
  keysRow.addEventListener("click", (e) => {
    const b = e.target.closest(".term-key");
    if (!b || sink.disabled) return;
    if (b === ctrlKey) {
      setCtrl(!ctrlArmed);
    } else {
      let key = b.dataset.key;
      if (ctrlArmed && /^(Up|Down|Left|Right)$/.test(key)) key = "C-" + key;
      setCtrl(false);
      queueKeys([{ key }]);
    }
  });
  sink.addEventListener("paste", (e) => {
    e.preventDefault();
    const text = (e.clipboardData && e.clipboardData.getData("text/plain")) || "";
    if (text) queueKeys([{ paste: text.replace(/\r\n?/g, "\n") }]);
  });
  // The cursor is solid while the terminal has the keyboard, hollow otherwise.
  const redraw = () => { if (lastScreen && !isShell(selected)) showScreen(lastScreen); };
  sink.addEventListener("focus", () => { resetSink(); outputEl.classList.add("is-focused"); redraw(); keepInViewSoon(); });
  input.addEventListener("focus", keepInViewSoon);
  sink.addEventListener("blur", () => { outputEl.classList.remove("is-focused"); redraw(); });
  // A click in the output gives the live terminal the keyboard, unless it
  // selected text (to copy) or opened a link.
  outputEl.addEventListener("mouseup", (e) => {
    if (e.target.closest(".term-link")) return;
    if (live && !sink.disabled && !String(window.getSelection())) sink.focus({ preventScroll: true });
  });

  liveBtn.addEventListener("click", () => {
    live = !live;
    try { localStorage.setItem(TERM_LIVE_KEY, live ? "1" : "0"); } catch {}
    pending = [];
    lastOutput = null;
    render();
    if (lastScreen) showScreen(lastScreen);
    focusInput();
  });

  ctrlC.addEventListener("click", async () => {
    if (!selected || isShell(selected)) return;
    try {
      await call("POST", inputPath(selected, "interrupt"));
      setTimeout(refreshOutput, 150);
    } catch (err) {
      setError(err.message);
    }
  });

  newBtn.addEventListener("click", async () => {
    if (!windowID) return;
    newBtn.disabled = true;
    try {
      const data = await call("POST", base());
      selected = data.id;
      open = true;
      lastOutput = null;
      await refreshList();
      focusInput();
      setTimeout(refreshOutput, 300); // give the shell a moment to print its prompt
    } catch (err) {
      setError(err.message);
    } finally {
      newBtn.disabled = false;
    }
  });

  backBtn.addEventListener("click", async () => {
    backBtn.disabled = true;
    try {
      await call("POST", `${opts.startTUI}/front`);
      setError("");
      refreshOutput();
    } catch (err) {
      setError(err.message);
    } finally {
      backBtn.disabled = false;
    }
  });

  // Start mo: only while its pane isn't listed; the server never starts a
  // second TUI. Its tab opens once the list shows it.
  startBtn.addEventListener("click", async () => {
    startBtn.disabled = true;
    try {
      await call("POST", opts.startTUI);
      setError("");
      wantTUI = true;
      for (const ms of [500, 1500, 3000, 6000]) setTimeout(refreshList, ms);
    } catch (err) {
      setError(err.message);
    } finally {
      startBtn.disabled = false;
    }
  });

  // Close kills the selected terminal (the sidebar's `x`), after the same
  // kind of confirmation the TUI asks for destructive actions.
  closeBtn.addEventListener("click", async () => {
    const pane = selected;
    const t = terminals.find((x) => x.id === pane);
    if (!t) return;
    const ok = await showDialog({
      title: `Close ${t.name}?`,
      text: "The shell and anything running in it are killed.",
      actions: [{ label: "Cancel" }, { label: "Close terminal", value: true, danger: true }],
    });
    if (!ok) return;
    try {
      await call("DELETE", `${base()}/${pane}`);
      setError("");
      if (selected === pane) { selected = null; lastOutput = null; }
      await refreshList();
      refreshOutput();
    } catch (err) {
      setError(err.message);
    }
  });

  // A phone keyboard covers the bottom of the page. While the terminal has
  // the keyboard, the page scrolls so the drawer (its prompt and keys row)
  // sits just above it, once, rather than the browser jumping to the hidden
  // textarea on the first keystroke. Full screen fits itself (fitViewport).
  const coarse = () => window.matchMedia("(pointer: coarse)").matches;
  const typing = () => document.activeElement === sink || document.activeElement === input;
  function keepInView() {
    // The keyboard took rows from the output: keep the cursor among those left.
    if (document.activeElement === sink && !body.hidden) followCursor();
    if (full || sheetOn || !coarse() || !typing() || body.hidden) return;
    const vv = window.visualViewport;
    const r = root.getBoundingClientRect();
    const dy = keyboardScroll({ top: r.top, bottom: r.bottom, vvTop: vv ? vv.offsetTop : 0, vvHeight: vv ? vv.height : window.innerHeight });
    if (dy) window.scrollBy(0, dy);
  }
  let keepTimer = null;
  function keepInViewSoon() {
    clearTimeout(keepTimer);
    keepTimer = setTimeout(keepInView, 60);
  }

  // Full screen: the drawer covers the page (position: fixed), the output
  // takes all the room, and the parked terminal is resized to it. Its height
  // follows the visual viewport, so a phone's keyboard doesn't cover the
  // prompt.
  function fitViewport() {
    const vv = window.visualViewport;
    if (!full && !sheetOn) {
      root.style.removeProperty("--term-vh");
      root.style.removeProperty("--term-vt");
      root.style.removeProperty("--term-sheet-h");
      document.documentElement.classList.remove("has-term-fullscreen");
      return;
    }
    const vh = Math.round(vv ? vv.height : window.innerHeight);
    root.style.setProperty("--term-vh", `${vh}px`);
    root.style.setProperty("--term-vt", `${Math.round(vv ? vv.offsetTop : 0)}px`);
    const h = sheetHeight(sheetH, vh);
    if (sheetOn) root.style.setProperty("--term-sheet-h", `${h}px`);
    // The page behind can't scroll while it's covered.
    document.documentElement.classList.toggle("has-term-fullscreen", full || (sheetOn && h >= vh));
  }

  // sheetMode: a phone (touch, narrow), where the open terminal is a sheet.
  const sheetMode = () => coarse() && window.matchMedia("(max-width: 600px)").matches;
  function setSheet(on) {
    if (on === sheetOn) return;
    sheetOn = on;
    // The bar's height in the page (it may wrap), measured before it leaves.
    if (on) placeholder.style.height = `${Math.round(root.querySelector(".term-drawer__bar").getBoundingClientRect().height)}px`;
    root.classList.toggle("is-sheet", on);
    placeholder.hidden = !on;
    fitViewport();
    syncSizeSoon();
  }
  function setFull(on) {
    if (on === full) return;
    full = on;
    root.classList.toggle("is-fullscreen", full);
    document.documentElement.classList.toggle("has-term-fullscreen", full);
    fitViewport();
  }
  if (window.visualViewport) {
    window.visualViewport.addEventListener("resize", () => { fitViewport(); syncSizeSoon(); keepInViewSoon(); });
    window.visualViewport.addEventListener("scroll", fitViewport);
  }

  fullBtn.addEventListener("click", () => {
    setFull(!full);
    if (full) open = true;
    render();
    if (!full && !body.hidden) applyHeight(height);
    focusInput();
    refreshOutput();
    syncSizeSoon();
  });

  // Esc leaves full screen, unless the terminal has the keyboard (then Esc
  // is the shell's).
  document.addEventListener("keydown", (e) => {
    if (!full || e.key !== "Escape" || e.defaultPrevented) return;
    if (document.activeElement === sink || document.activeElement === input) return;
    e.preventDefault();
    fullBtn.click();
  });

  toggleBtn.addEventListener("click", () => {
    open = !open;
    render();
    if (open) { focusInput(); refreshOutput(); }
  });

  document.addEventListener("visibilitychange", () => {
    // Another device may have resized the terminal meanwhile: take it back.
    if (document.visibilityState === "visible") sentSize.clear();
    refreshList();
    refreshOutput();
    syncSizeSoon();
  });
  every(TERM_LIST_MS, refreshList);
  setInterval(refreshOutput, TERM_OUTPUT_MS);

  return {
    // setAvailable is driven by the chat view's state poll: the drawer is
    // shown, and polls tmux, only while the window has a state row.
    setAvailable(ok) {
      if (ok === available) return;
      available = ok;
      root.hidden = !ok || !windowID;
      if (ok) refreshList().then(refreshOutput);
    },
    setWindow(id) {
      if (id === windowID) return;
      gen++;
      available = false;
      windowID = id;
      setFull(false);
      listed = false;
      wantTUI = false;
      terminals = [];
      shells = [];
      selected = null;
      open = false;
      lastOutput = null;
      lastScreen = null;
      pending = [];
      outputEl.textContent = "";
      input.value = "";
      setError("");
      root.hidden = true; // until setAvailable(true)
      render();
    },
  };
}

if (typeof module === "object" && module.exports) {
  module.exports = { termLinks, screenLinks, tuiTab, tuiInputPath, SINK_PAD, sinkInput, keyboardScroll, scrollToShow, fitFontSize, keepRows, sheetGesture, sheetHeight, SHEET_MIN_PX };
}
