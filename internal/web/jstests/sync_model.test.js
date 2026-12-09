// Tests for static/sync.js's pure parts: the chat view's Sync section and
// the mark on the Files rail tab (docs/plans/web-sync.md).
const test = require("node:test");
const assert = require("node:assert/strict");
const { syncRail, syncHeadline, syncOthers, syncAge } = require("../static/sync.js");

const NOW = Date.parse("2026-12-08T12:00:00Z");
const at = (mins) => new Date(NOW - mins * 60000).toISOString();
const view = (live, sessions = []) => ({ configured: true, name: "unky-mo@feat/login", live, sessions, checkedAt: at(2) });

test("syncAge", () => {
  assert.equal(syncAge(at(0.2), NOW), "just now");
  assert.equal(syncAge(at(5), NOW), "5m ago");
  assert.equal(syncAge(at(150), NOW), "2h ago");
  assert.equal(syncAge(at(60 * 24 * 3), NOW), "3d ago");
  assert.equal(syncAge("", NOW), "");
});

test("syncRail: the live session's state, colour-coded", () => {
  assert.equal(syncRail(null), null);
  assert.equal(syncRail({ configured: false }), null);
  assert.equal(syncRail(view(null)), null, "no session in the window: no mark");
  assert.deepEqual(syncRail(view({ sessionId: "s", state: "current", host: "laptop", pushedAt: at(120) })), { state: "current", title: "Synced" });
  assert.deepEqual(syncRail(view({ sessionId: "s", state: "ahead" })), { state: "ahead", title: "Changed since it was synced" });
  assert.deepEqual(syncRail(view({ sessionId: "s", state: "behind", host: "gcp" })), { state: "behind", title: "A newer copy is in the sync repo" });
  assert.deepEqual(syncRail(view({ sessionId: "s", state: "unsynced" })), { state: "unsynced", title: "Not synced" });
});

test("syncRail: another session waiting to be pulled shows unless this one needs a push", () => {
  const waiting = [{ sessionId: "o", state: "behind", live: false }];
  assert.equal(syncRail(view({ sessionId: "s", state: "current" }, waiting)).state, "incoming");
  assert.equal(syncRail(view({ sessionId: "s", state: "unsynced" }, waiting)).state, "incoming");
  assert.equal(syncRail(view({ sessionId: "s", state: "ahead" }, waiting)).state, "ahead");
});

test("syncHeadline says where this session stands and what to do", () => {
  assert.deepEqual(syncHeadline(view({ sessionId: "s", state: "unsynced" }), NOW),
    { state: "unsynced", text: "Not synced yet", detail: "", action: "push", label: "Sync" });
  assert.deepEqual(syncHeadline(view({ sessionId: "s", state: "current", host: "laptop", pushedAt: at(120) }), NOW),
    { state: "current", text: "Synced", detail: "from laptop · 2h ago", action: "push", label: "Sync again" });
  assert.deepEqual(syncHeadline(view({ sessionId: "s", state: "ahead", host: "laptop", pushedAt: at(120) }), NOW),
    { state: "ahead", text: "Changed since it was synced", detail: "last synced from laptop · 2h ago", action: "push", label: "Sync" });
  // Newer elsewhere, but it's running here: no pull (the server refuses it too).
  assert.deepEqual(syncHeadline(view({ sessionId: "s", state: "behind", host: "gcp", pushedAt: at(10) }), NOW),
    { state: "behind", text: "A newer copy is in the sync repo", detail: "from gcp · 10m ago · stop this session to pull it", action: null, label: "" });
  assert.equal(syncHeadline(view(null), NOW).text, "No session in this window");
});

test("syncOthers: the checkout's other synced sessions: Pull when newer elsewhere, Resume when here", () => {
  const rows = syncOthers(view({ sessionId: "s", state: "current" }, [
    { sessionId: "s", title: "This one", host: "laptop", pushedAt: at(1), state: "current", live: true },
    { sessionId: "o", title: "Index the archive", host: "gcp", pushedAt: at(10), state: "behind", live: false },
    { sessionId: "p", title: "", host: "laptop", pushedAt: at(60 * 24), state: "current", live: false },
  ]), NOW);
  assert.deepEqual(rows, [
    { sessionId: "o", title: "Index the archive", meta: "gcp · 10m ago", state: "behind", action: "pull" },
    { sessionId: "p", title: "Untitled session", meta: "laptop · 1d ago", state: "current", action: "resume" },
  ]);
});

// ── Continue on another machine ───────────────────────────────────────
const { appMachines, machineLabel, pendingHandoffs } = require("../static/sync.js");
const A = "11111111111111111111111111111111", B = "22222222222222222222222222222222", C = "33333333333333333333333333333333";

test("appMachines reads the launcher's list: the others, last used first, aliases first", () => {
  const raw = JSON.stringify({ last: C, machines: {
    [A]: { name: "laptop", candidates: [] },
    [B]: { name: "unky-mo", alias: "GCP", candidates: [] },
    [C]: { name: "desk", candidates: [] },
  } });
  assert.deepEqual(appMachines(raw, A), [{ id: C, name: "desk" }, { id: B, name: "GCP" }]);
  assert.deepEqual(appMachines(null, A), []);
  assert.deepEqual(appMachines("{not json", A), []);
  assert.deepEqual(appMachines(JSON.stringify({ machines: { "../x": { name: "evil" } } }), A), []);
});

test("machineLabel names the pushing machine as the launcher does, else by hostname", () => {
  const names = { [B]: "GCP" };
  assert.equal(machineLabel({ machine: B, host: "unky-mo" }, names), "GCP");
  assert.equal(machineLabel({ machine: C, host: "desk.local" }, names), "desk.local");
  assert.equal(machineLabel({ host: "laptop" }, names), "laptop");
});

test("pendingHandoffs: sessions handed to this machine, not running here, not dismissed", () => {
  const view = { machine: A, entries: [
    { sessionId: "s1", name: "p", title: "Fix login", handoffTo: A, handoffAt: at(5), machine: B, host: "gcp" },
    { sessionId: "s2", name: "p", title: "Other", handoffTo: C, handoffAt: at(5) },
    { sessionId: "s3", name: "p", title: "Running", handoffTo: A, handoffAt: at(1), windowId: "@4" },
    { sessionId: "s4", name: "q@x", title: "Older", handoffTo: A, handoffAt: at(60) },
    { sessionId: "s5", name: "p", title: "Dismissed", handoffTo: A, handoffAt: at(2) },
  ] };
  const got = pendingHandoffs(view, ["s5|" + at(2)]);
  assert.deepEqual(got.map((h) => h.sessionId), ["s1", "s4"]);
  assert.equal(got[0].key, "s1|" + at(5));
  assert.equal(got[0].href, "/continue?name=p&session=s1");
  assert.equal(got[1].href, "/continue?name=q%40x&session=s4");
  assert.deepEqual(pendingHandoffs({ entries: view.entries }, []), [], "this machine unknown: none");
  assert.deepEqual(pendingHandoffs(null, []), []);
});

// ── The dashboard's Sessions column (step 5) ───────────────────────────
const { syncCell } = require("../static/sync.js");

test("syncCell: the icon, a short age and what a tap does", () => {
  assert.equal(syncCell(null, false, NOW), null, "sync not set up: no cell");
  assert.deepEqual(syncCell(null, true, NOW), { state: "unsynced", label: "", title: "Not synced: tap to sync it", action: "push" });
  assert.deepEqual(syncCell({ state: "current", host: "laptop", pushedAt: at(120) }, true, NOW),
    { state: "current", label: "2h", title: "Synced from laptop, 2h ago", action: "details" });
  assert.deepEqual(syncCell({ state: "ahead", host: "laptop", pushedAt: at(5) }, true, NOW),
    { state: "ahead", label: "5m", title: "Changed since it was synced 5m ago: tap to sync it", action: "push" });
  assert.deepEqual(syncCell({ state: "behind", host: "gcp", pushedAt: at(0.1) }, true, NOW),
    { state: "behind", label: "now", title: "A newer copy from gcp is in the sync repo (just now): stop this session to pull it", action: "details" });
});

// ── The project page (step 6) ─────────────────────────────────────────
const { checkoutSync, elsewhereRows } = require("../static/sync.js");

const projView = { configured: true, entries: [
  { name: "unky-mo", project: "unky-mo", branch: "", sessionId: "m1", title: "Main one", host: "gcp", pushedAt: at(10), state: "behind", here: true },
  { name: "unky-mo", project: "unky-mo", branch: "", sessionId: "m2", title: "Recent", host: "laptop", pushedAt: at(60), state: "current", here: true },
  { name: "unky-mo@feat/login", project: "unky-mo", branch: "feat/login", sessionId: "w1", title: "Login", host: "laptop", pushedAt: at(5), state: "ahead", here: true, windowId: "@7" },
  { name: "unky-mo@feat/search", project: "unky-mo", branch: "feat/search", sessionId: "e1", title: "Search", host: "gcp", pushedAt: at(3), state: "elsewhere", here: false },
  { name: "other", project: "other", branch: "", sessionId: "x1", title: "X", host: "gcp", pushedAt: at(1), state: "elsewhere", here: false },
] };

test("checkoutSync: marks for listed sessions, extra rows for the checkout's other synced ones", () => {
  const main = checkoutSync(projView, "unky-mo", { branch: "main", isMain: true, listed: ["m2"] }, NOW);
  assert.deepEqual(main.marks, { m1: "behind", m2: "current" });
  assert.deepEqual(main.extra, [
    { sessionId: "m1", name: "unky-mo", title: "Main one", meta: "gcp · 10m ago · newer than here", state: "behind", action: "pull" },
  ]);
  const wt = checkoutSync(projView, "unky-mo", { branch: "feat/login", isMain: false, listed: ["w1"] }, NOW);
  assert.deepEqual(wt.marks, { w1: "ahead" });
  assert.deepEqual(wt.extra, []);
  assert.deepEqual(checkoutSync(null, "unky-mo", { branch: "main", isMain: true, listed: [] }, NOW), { marks: {}, extra: [] });
});

test("checkoutSync: an extra row that's here (not live) can be resumed", () => {
  const v = { configured: true, entries: [{ name: "unky-mo", project: "unky-mo", branch: "", sessionId: "old", title: "Old", host: "laptop", pushedAt: at(600), state: "current", here: true }] };
  assert.equal(checkoutSync(v, "unky-mo", { branch: "main", isMain: true, listed: [] }, NOW).extra[0].action, "resume");
});

test("elsewhereRows: this project's sessions from branches with no checkout here", () => {
  assert.deepEqual(elsewhereRows(projView, "unky-mo", NOW), [
    { sessionId: "e1", name: "unky-mo@feat/search", branch: "feat/search", title: "Search", meta: "gcp · 3m ago" },
  ]);
  assert.deepEqual(elsewhereRows(null, "unky-mo", NOW), []);
});

// ── The "Synced sessions" overview (step 7) ────────────────────────────
const { overviewGroups, waitingCount } = require("../static/sync.js");

test("overviewGroups sorts by what needs doing, each row with the right action", () => {
  const v = { configured: true, entries: [
    { name: "p", project: "p", branch: "", sessionId: "b1", title: "Behind here", host: "gcp", pushedAt: at(5), state: "behind", here: true },
    { name: "p@x", project: "p", branch: "x", sessionId: "e1", title: "Elsewhere", host: "gcp", pushedAt: at(3), state: "elsewhere", here: false },
    { name: "p", project: "p", branch: "", sessionId: "a1", title: "Ahead live", host: "laptop", pushedAt: at(60), state: "ahead", here: true, windowId: "@3" },
    { name: "p", project: "p", branch: "", sessionId: "a2", title: "Ahead idle", host: "laptop", pushedAt: at(90), state: "ahead", here: true },
    { name: "q", project: "q", branch: "", sessionId: "c1", title: "", host: "laptop", pushedAt: at(600), state: "current", here: true },
    { name: "q", project: "q", branch: "", sessionId: "c2", title: "Live current", host: "laptop", pushedAt: at(700), state: "current", here: true, windowId: "@4" },
    { name: "p", project: "p", branch: "", sessionId: "b2", title: "Behind but running", host: "gcp", pushedAt: at(1), state: "behind", here: true, windowId: "@5" },
  ] };
  const g = overviewGroups(v, NOW);
  const brief = (rows) => rows.map((r) => `${r.sessionId}:${r.action}`);
  // Newest push first in each group. A session newer elsewhere but running
  // here waits too: open its chat (stop it, then pull).
  assert.deepEqual(brief(g.waiting), ["b2:chat", "e1:open", "b1:pull"]);
  assert.deepEqual(brief(g.changed), ["a1:push", "a2:resume"]);
  assert.deepEqual(brief(g.current), ["c1:resume", "c2:chat"]);
  assert.equal(g.waiting[1].where, "p · x");
  assert.equal(g.current[0].title, "Untitled session");
  assert.equal(g.waiting[2].meta, "gcp · 5m ago");
  assert.equal(waitingCount(v), 2);
  assert.equal(waitingCount(null), 0);
});

// ── "Continue on…": machines from every source ─────────────────────────
const { mergeMachines } = require("../static/sync.js");

test("mergeMachines: the launcher's (its names first), then the sync repo's, never this one", () => {
  const launcher = [{ id: C, name: "desk" }, { id: B, name: "My GCP" }];
  const registry = [
    { id: B, name: "unky-mo", addrs: ["https://g.run.app"] },
    { id: A, name: "laptop", addrs: ["https://laptop.local:7890"] },
    { id: "44444444444444444444444444444444", name: "pi", addrs: [] },
  ];
  assert.deepEqual(mergeMachines({ launcher, registry, self: A }), [
    { id: C, name: "desk", addrs: [] },
    { id: B, name: "My GCP", addrs: ["https://g.run.app"] },
    { id: "44444444444444444444444444444444", name: "pi", addrs: [] },
  ]);
  // Only the sync repo knows them (a page the launcher never ran on).
  assert.deepEqual(mergeMachines({ launcher: [], registry, self: A }).map((m) => m.name), ["unky-mo", "pi"]);
  assert.deepEqual(mergeMachines({ launcher: null, registry: null, self: A }), []);
  // Malformed entries are dropped.
  assert.deepEqual(mergeMachines({ launcher: [{ id: "x", name: "evil" }], registry: [{ id: B, addrs: "nope" }], self: A }), [{ id: B, name: B.slice(0, 8), addrs: [] }]);
});
