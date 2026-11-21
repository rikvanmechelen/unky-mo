// Guards for style.css rules that performance depends on, run by `node --test`.
const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");

const css = fs.readFileSync(path.join(__dirname, "../static/style.css"), "utf8");

// rule returns the declarations of the first top-level rule whose selector
// list is exactly sel.
function rule(sel) {
  const re = new RegExp(`(?:^|\\})\\s*${sel.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}\\s*\\{([^}]*)\\}`, "m");
  const m = css.match(re);
  return m ? m[1] : null;
}

// Without containment every keystroke's composer resize relaid out the
// whole transcript: 145 ms a keystroke on a 1,900-row session (2026-11-20),
// 0.3 ms with it.
test(".chat-transcript is fully contained", () => {
  const decls = rule(".chat-transcript");
  assert.ok(decls, "no .chat-transcript rule");
  assert.match(decls, /\bcontain:\s*strict\b/);
});
