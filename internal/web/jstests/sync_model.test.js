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
