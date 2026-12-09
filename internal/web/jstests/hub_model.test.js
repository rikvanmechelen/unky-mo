// Tests for static/hub-model.js, run by `node --test`.
const test = require("node:test");
const assert = require("node:assert/strict");
const {
  CORE_RELEASE, normalizeAddress, loadHub, saveHub, learnMachine, mergeAddrs, orderCandidates,
  probe, SIGNIN, autoSignin, findMachine, targetPath, forwardDecision,
} = require("../static/hub-model.js");

function memStorage() {
  const m = new Map();
  return { getItem: (k) => (m.has(k) ? m.get(k) : null), setItem: (k, v) => m.set(k, String(v)) };
}

const ID = "0123456789abcdef0123456789abcdef";
const OTHER = "fedcba9876543210fedcba9876543210";

test("CORE_RELEASE is a positive integer", () => {
  assert.ok(Number.isInteger(CORE_RELEASE) && CORE_RELEASE > 0);
});

test("normalizeAddress", () => {
  const ok = {
    "10.1.4.7": "https://10.1.4.7:7890",
    "10.1.4.7:8000": "https://10.1.4.7:8000",
    "https://Laptop.local:7890/": "https://laptop.local:7890",
    "laptop.local": "https://laptop.local:7890",
    " https://laptop.tail.ts.net ": "https://laptop.tail.ts.net",
    "[fd00::5]:7890": "https://[fd00::5]:7890",
    "http://localhost:7890": "http://localhost:7890",
  };
  for (const [input, want] of Object.entries(ok)) assert.equal(normalizeAddress(input), want, input);
  for (const bad of ["", "http://10.1.4.7:7890", "https://user:pw@laptop.local", "https://laptop.local/chat",
    "https://laptop.local:99999", "ftp://laptop", "not an address", "javascript:alert(1)", "https://laptop.local?x=1"]) {
    assert.equal(normalizeAddress(bad), null, bad);
  }
});

test("a hub round-trips through storage, and garbage loads as empty", () => {
  const s = memStorage();
  assert.deepEqual(loadHub(s), { machines: {}, last: null, start: null });
  s.setItem("mo.hub", "{not json");
  assert.deepEqual(loadHub(s), { machines: {}, last: null, start: null });
  const hub = learnMachine(loadHub(s), { machine: ID, name: "buttercup" }, "https://10.0.0.2:7890", 1000);
  saveHub(s, hub);
  assert.deepEqual(loadHub(s), hub);
});

test("learnMachine records the address that answered and the name", () => {
  let hub = { machines: {}, last: null };
  hub = learnMachine(hub, { machine: ID, name: "buttercup" }, "https://10.0.0.2:7890", 1000);
  hub = learnMachine(hub, { machine: ID, name: "buttercup2" }, "https://10.0.0.2:7890", 2000);
  const m = hub.machines[ID];
  assert.equal(m.name, "buttercup2");
  assert.deepEqual(m.candidates, [{ url: "https://10.0.0.2:7890", source: "learned", lastOk: 2000, lastFail: 0 }]);
  assert.equal(hub.last, ID);
  // A machine id that isn't 32 hex characters is ignored.
  assert.deepEqual(learnMachine(hub, { machine: "x", name: "evil" }, "https://1.2.3.4", 3000), hub);
});

test("mergeAddrs adds reported addresses once and never downgrades a learned one", () => {
  let hub = learnMachine({ machines: {}, last: null }, { machine: ID, name: "b" }, "https://10.0.0.2:7890", 1000);
  hub = mergeAddrs(hub, ID, ["https://10.0.0.2:7890", "https://buttercup.local:7890", "http://evil", "https://buttercup.local:7890"]);
  assert.deepEqual(hub.machines[ID].candidates.map((c) => [c.url, c.source]), [
    ["https://10.0.0.2:7890", "learned"],
    ["https://buttercup.local:7890", "reported"],
  ]);
  assert.deepEqual(mergeAddrs(hub, OTHER, ["https://x:1"]), hub, "unknown machine is left alone");
});

test("orderCandidates: last good first, then names, then IPs", () => {
  const m = {
    candidates: [
      { url: "https://192.168.1.20:7890", source: "reported", lastOk: 0, lastFail: 0 },
      { url: "https://buttercup.local:7890", source: "reported", lastOk: 0, lastFail: 0 },
      { url: "https://10.1.4.7:7890", source: "learned", lastOk: 500, lastFail: 0 },
      { url: "https://10.9.9.9:7890", source: "manual", lastOk: 900, lastFail: 0 },
    ],
  };
  assert.deepEqual(orderCandidates(m).map((c) => c.url), [
    "https://10.9.9.9:7890", "https://10.1.4.7:7890", "https://buttercup.local:7890", "https://192.168.1.20:7890",
  ]);
});

// fakeNet answers hello per URL: {machine} after delay ms, or rejects/never.
function fakeNet(table) {
  const timers = [];
  let now = 0;
  const env = {
    setTimeout: (fn, ms) => { const t = { at: now + ms, fn }; timers.push(t); return t; },
    clearTimeout: (t) => { const i = timers.indexOf(t); if (i >= 0) timers.splice(i, 1); },
    fetch: (url, opts) => new Promise((resolve, reject) => {
      const base = url.replace(/\/api\/hub\/hello$/, "");
      const row = table[base];
      if (opts && opts.signal) opts.signal.addEventListener("abort", () => reject(new Error("aborted")));
      if (!row || row.never) return;
      env.setTimeout(() => {
        if (row.fail) reject(new TypeError("Failed to fetch"));
        else if (row.signin) resolve({ type: "opaqueredirect", ok: false, status: 0 });
        else resolve({ ok: true, type: "cors", json: async () => ({ app: "unky-mo", machine: row.machine, name: "n", protocol: 1 }) });
      }, row.delay || 0);
    }),
    // advance runs timers due by now+ms, in order, letting promises settle.
    async advance(ms) {
      const end = now + ms;
      for (;;) {
        await new Promise((r) => setImmediate(r));
        timers.sort((a, b) => a.at - b.at);
        const t = timers[0];
        if (!t || t.at > end) break;
        timers.shift();
        now = t.at;
        t.fn();
      }
      now = end;
      await new Promise((r) => setImmediate(r));
    },
  };
  return env;
}

test("probe returns the hello, or null on failure or timeout", async () => {
  const net = fakeNet({ "https://a:1": { machine: ID, delay: 10 }, "https://b:1": { fail: true }, "https://c:1": { never: true } });
  const results = Promise.all(["https://a:1", "https://b:1", "https://c:1"].map((u) => probe(u, { ...net, timeoutMs: 2500 })));
  await net.advance(3000);
  const [a, b, c] = await results;
  assert.equal(a.machine, ID);
  assert.equal(b, null);
  assert.equal(c, null);
});

test("probe: a sign-in in front of an address is SIGNIN; cookies only to this origin, redirects not followed", async () => {
  const net = fakeNet({ "https://iap:1": { signin: true } });
  const seen = [];
  const fetch0 = net.fetch;
  net.fetch = (url, opts) => { seen.push(opts); return fetch0(url, opts); };
  const p = probe("https://iap:1", { ...net, timeoutMs: 2500 });
  await net.advance(10);
  assert.equal(await p, SIGNIN);
  assert.equal(seen[0].redirect, "manual");
  assert.equal(seen[0].credentials, "same-origin");
});

test("findMachine: an address asking for a sign-in is noted, not found", async () => {
  const machine = { candidates: [{ url: "https://iap:1", source: "learned", lastOk: 1, lastFail: 0 }, { url: "https://down:1", source: "reported", lastOk: 0, lastFail: 0 }] };
  const net = fakeNet({ "https://iap:1": { signin: true }, "https://down:1": { fail: true } });
  const signins = new Set();
  const found = findMachine(ID, machine, { ...net, headStartMs: 600, timeoutMs: 2500 }, signins);
  await net.advance(4000);
  assert.equal(await found, null);
  assert.deepEqual([...signins], ["https://iap:1"]);
  // signins is optional
  const net2 = fakeNet({ "https://iap:1": { signin: true } });
  const found2 = findMachine(ID, machine, { ...net2, headStartMs: 600, timeoutMs: 2500 });
  await net2.advance(4000);
  assert.equal(await found2, null);
});

test("autoSignin: at most once a minute by itself", () => {
  assert.equal(autoSignin(0, 1000), true);
  assert.equal(autoSignin(1000, 30000), false);
  assert.equal(autoSignin(1000, 61001), true);
  assert.equal(autoSignin(5000, 1000), true, "a clock that went back doesn't block it");
});

test("findMachine: the last good address gets a head start, a wrong machine is ignored", async () => {
  const machine = {
    candidates: [
      { url: "https://good:1", source: "learned", lastOk: 100, lastFail: 0 },
      { url: "https://imposter:1", source: "reported", lastOk: 0, lastFail: 0 },
      { url: "https://fast:1", source: "reported", lastOk: 0, lastFail: 0 },
    ],
  };
  const net = fakeNet({
    "https://good:1": { machine: ID, delay: 300 },
    "https://imposter:1": { machine: OTHER, delay: 1 },
    "https://fast:1": { machine: ID, delay: 1 },
  });
  const found = findMachine(ID, machine, { ...net, headStartMs: 600, timeoutMs: 2500 });
  await net.advance(3000);
  assert.equal(await found, "https://good:1", "head start wins while it answers within 600 ms");

  const net2 = fakeNet({
    "https://good:1": { never: true },
    "https://imposter:1": { machine: OTHER, delay: 1 },
    "https://fast:1": { machine: ID, delay: 1 },
  });
  const found2 = findMachine(ID, machine, { ...net2, headStartMs: 600, timeoutMs: 2500 });
  await net2.advance(4000);
  assert.equal(await found2, "https://fast:1");

  const net3 = fakeNet({ "https://imposter:1": { machine: OTHER } });
  const none = findMachine(ID, machine, { ...net3, headStartMs: 600, timeoutMs: 2500 });
  await net3.advance(4000);
  assert.equal(await none, null);
});

test("targetPath: the launcher stands in for the page that was asked for", () => {
  assert.equal(targetPath({ pathname: "/hub", search: "", hash: "" }), "/");
  assert.equal(targetPath({ pathname: "/hub", search: "?stay=1", hash: "" }), "/");
  assert.equal(targetPath({ pathname: "/chat", search: "?window=@3", hash: "#x" }), "/chat?window=@3#x");
});

test("forwardDecision", () => {
  const hub = learnMachine({ machines: {}, last: null }, { machine: ID, name: "b" }, "https://a:1", 1);
  // Own origin answers: go on to the page, unless asked to stay.
  assert.deepEqual(forwardDecision({ own: { machine: ID }, stay: false, found: null, hub }), { kind: "own" });
  assert.deepEqual(forwardDecision({ own: { machine: ID }, stay: true, found: null, hub }), { kind: "stay" });
  // Own origin down: the last machine found elsewhere.
  assert.deepEqual(forwardDecision({ own: null, stay: false, found: { [ID]: "https://b:1" }, hub }), { kind: "go", url: "https://b:1", id: ID });
  assert.deepEqual(forwardDecision({ own: null, stay: true, found: { [ID]: "https://b:1" }, hub }), { kind: "stay" });
  assert.deepEqual(forwardDecision({ own: null, stay: false, found: {}, hub }), { kind: "stay" });
  // Own origin's first probe timed out but the search found the machine
  // there: carry on here rather than navigate to the same launcher again.
  assert.deepEqual(forwardDecision({ own: null, stay: false, found: { [ID]: "https://a:1" }, hub, origin: "https://a:1" }), { kind: "own", late: true });
  assert.deepEqual(forwardDecision({ own: null, stay: false, found: { [ID]: "https://b:1" }, hub, origin: "https://a:1" }), { kind: "go", url: "https://b:1", id: ID });
  assert.deepEqual(forwardDecision({ own: null, stay: true, found: { [ID]: "https://a:1" }, hub, origin: "https://a:1" }), { kind: "stay" });
});

test("loginState: only a logged-in or login-less answer goes on to the page", () => {
  const { loginState } = require("../static/hub-model.js");
  assert.equal(loginState(200), "in");
  assert.equal(loginState(401), "out");
  assert.equal(loginState(404), "open");
  for (const status of [0, 403, 429, 500, 502]) assert.equal(loginState(status), "error", String(status));
});

test("safeNext only accepts a path on this address", () => {
  const { safeNext } = require("../static/hub-model.js");
  assert.equal(safeNext("/chat?window=@3"), "/chat?window=@3");
  assert.equal(safeNext("/"), "/");
  for (const bad of [null, "", "//evil.example/x", "https://evil.example", "/\\evil.example", "chat", "/hub", "/hub?login=1", "javascript:alert(1)"]) {
    assert.equal(safeNext(bad), null, String(bad));
  }
});

test("hubDeviceLabel names the browser and system", () => {
  const { hubDeviceLabel } = require("../static/hub-model.js");
  assert.equal(hubDeviceLabel("Mozilla/5.0 (Linux; Android 15; Pixel 9) AppleWebKit/537.36 Chrome/131.0 Mobile Safari/537.36", false), "Chrome on Android");
  assert.equal(hubDeviceLabel("Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 Version/18.0 Mobile/15E148 Safari/604.1", true), "Home Screen app on iPhone");
  assert.equal(hubDeviceLabel("Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 Chrome/131.0 Safari/537.36", true), "Chrome app on Linux");
  assert.equal(hubDeviceLabel("curl/8", false), "Browser");
});

test("tokens are kept per machine", () => {
  const { loadTokens, saveToken, dropToken } = require("../static/hub-model.js");
  const s = memStorage();
  assert.deepEqual(loadTokens(s), {});
  saveToken(s, ID, "T1");
  saveToken(s, OTHER, "T2");
  assert.deepEqual(loadTokens(s), { [ID]: "T1", [OTHER]: "T2" });
  dropToken(s, ID);
  assert.deepEqual(loadTokens(s), { [OTHER]: "T2" });
  saveToken(s, "not-an-id", "T3");
  assert.deepEqual(loadTokens(s), { [OTHER]: "T2" });
  s.setItem("mo.hub.tokens", "[1,2]");
  assert.deepEqual(loadTokens(s), {});
});

test("frameMessage only takes known messages from the frame and its origin", () => {
  const { frameMessage } = require("../static/hub-model.js");
  const frame = {};
  const origin = "https://10.1.4.7:7890";
  const ok = (data) => frameMessage({ source: frame, origin, data }, frame, origin);
  assert.deepEqual(ok({ type: "mo-ready" }), { type: "mo-ready" });
  assert.deepEqual(ok({ type: "mo-path", path: "/chat?window=@1", title: "Chat" }), { type: "mo-path", path: "/chat?window=@1", title: "Chat" });
  assert.equal(ok({ type: "mo-path", path: "https://evil.example/" }), null, "a path must stay on the machine");
  assert.equal(ok({ type: "mo-auth", token: "x" }), null, "the frame never sends auth");
  assert.equal(ok("mo-ready"), null);
  assert.equal(frameMessage({ source: {}, origin, data: { type: "mo-ready" } }, frame, origin), null, "another window");
  assert.equal(frameMessage({ source: frame, origin: "https://evil.example", data: { type: "mo-ready" } }, frame, origin), null, "another origin");
});

test("shouldEmbed: only in the installed app, only for another address", () => {
  const { shouldEmbed } = require("../static/hub-model.js");
  const own = "https://192.168.1.20:7890";
  assert.equal(shouldEmbed({ shell: true, url: "https://10.1.4.7:7890", own }), true);
  assert.equal(shouldEmbed({ shell: true, url: own, own }), false);
  assert.equal(shouldEmbed({ shell: false, url: "https://10.1.4.7:7890", own }), false);
});

test("coreUpdate installs only a trusted, valid, newer core", () => {
  const { coreUpdate } = require("../static/hub-model.js");
  const core = { release: 5, files: { "/hub": { type: "text/html", body: "x" } }, entry: "/hub" };
  assert.equal(coreUpdate({ core, running: 4, trusted: true }), true);
  assert.equal(coreUpdate({ core, running: 5, trusted: true }), false, "same release");
  assert.equal(coreUpdate({ core, running: 6, trusted: true }), false, "older");
  assert.equal(coreUpdate({ core, running: 4, trusted: false }), false, "untrusted machine");
  assert.equal(coreUpdate({ core: { ...core, release: "9" }, running: 4, trusted: true }), false);
  assert.equal(coreUpdate({ core: { ...core, entry: "/x" }, running: 4, trusted: true }), false);
  assert.equal(coreUpdate({ core: null, running: 4, trusted: true }), false);
});

test("baseWarning: only when a machine ships a newer base and the own address can't update it", () => {
  const { baseWarning } = require("../static/hub-model.js");
  const base = { sw: 1, manifest: 1 };
  assert.equal(baseWarning({ installed: base, offered: { sw: 1, manifest: 1 }, ownAnswers: false, dismissed: null }), null);
  assert.deepEqual(baseWarning({ installed: base, offered: { sw: 2, manifest: 1 }, ownAnswers: false, dismissed: null }), { key: "2:1" });
  assert.deepEqual(baseWarning({ installed: base, offered: { sw: 1, manifest: 3 }, ownAnswers: false, dismissed: null }), { key: "1:3" });
  assert.equal(baseWarning({ installed: base, offered: { sw: 2, manifest: 1 }, ownAnswers: true, dismissed: null }), null, "the browser updates it");
  assert.equal(baseWarning({ installed: base, offered: { sw: 2, manifest: 1 }, ownAnswers: false, dismissed: "2:1" }), null, "dismissed");
  assert.deepEqual(baseWarning({ installed: base, offered: { sw: 3, manifest: 1 }, ownAnswers: false, dismissed: "2:1" }), { key: "3:1" }, "a newer one shows again");
  assert.equal(baseWarning({ installed: { sw: null, manifest: 1 }, offered: { sw: 2, manifest: 1 }, ownAnswers: false, dismissed: null }), null, "no worker: nothing to compare");
});

test("protocolCheck", () => {
  const { protocolCheck, HUB_PROTOCOL } = require("../static/hub-model.js");
  assert.equal(protocolCheck(HUB_PROTOCOL), "ok");
  assert.equal(protocolCheck(HUB_PROTOCOL + 1), "ok");
  assert.equal(protocolCheck(HUB_PROTOCOL - 1), "ok");
  assert.equal(protocolCheck(HUB_PROTOCOL + 2), "launcher-old");
  assert.equal(protocolCheck(HUB_PROTOCOL - 2), "machine-old");
  assert.equal(protocolCheck(undefined), "machine-old");
});

test("requestedMachine reads a notification's ?machine=&next=", () => {
  const { requestedMachine, pushScope } = require("../static/hub-model.js");
  const hub = learnMachine({ machines: {}, last: null }, { machine: ID, name: "b" }, "https://a:1", 1);
  const p = (q) => new URLSearchParams(q);
  assert.deepEqual(requestedMachine(p(`machine=${ID}&next=%2Fchat%3Fwindow%3D%403`), hub), { id: ID, next: "/chat?window=@3", addrs: [] });
  assert.deepEqual(requestedMachine(p(`machine=${ID}`), hub), { id: ID, next: "/", addrs: [] });
  assert.equal(requestedMachine(p(`machine=${OTHER}&next=/`), hub), null, "unknown machine");
  assert.deepEqual(requestedMachine(p(`machine=${ID}&next=//evil.example`), hub), { id: ID, next: "/", addrs: [] });
  assert.equal(requestedMachine(p(""), hub), null);
  assert.equal(pushScope(ID), `/hub/push/${ID}/`);
});

test("the frame may ask for the notifications dialog", () => {
  const { frameMessage } = require("../static/hub-model.js");
  const frame = {};
  assert.deepEqual(frameMessage({ source: frame, origin: "https://m:1", data: { type: "mo-notify" } }, frame, "https://m:1"), { type: "mo-notify" });
});

test("keyBytes decodes a base64url VAPID key", () => {
  const { keyBytes, sameKeyBytes } = require("../static/hub-model.js");
  const b64 = Buffer.from([1, 2, 250, 251, 255]).toString("base64url");
  assert.deepEqual([...keyBytes(b64)], [1, 2, 250, 251, 255]);
  assert.equal(sameKeyBytes(new Uint8Array([1, 2, 250, 251, 255]).buffer, b64), true);
  assert.equal(sameKeyBytes(new Uint8Array([1, 2]).buffer, b64), false);
  assert.equal(sameKeyBytes(null, b64), false);
});

// ── Names and badges (docs/plans/machine-switch.md) ──────────────────
const { renameMachine, displayName, hubBadge } = require("../static/hub-model.js");

test("renameMachine keeps an alias that learnMachine never overwrites", () => {
  let hub = learnMachine({ machines: {}, last: null }, { machine: ID, name: "unky-mo" }, "https://a:1", 1);
  hub = renameMachine(hub, ID, "  GCP  ");
  assert.equal(hub.machines[ID].alias, "GCP");
  hub = learnMachine(hub, { machine: ID, name: "unky-mo-2" }, "https://a:1", 2);
  assert.equal(hub.machines[ID].alias, "GCP");
  assert.equal(hub.machines[ID].name, "unky-mo-2");
  assert.equal(displayName(hub.machines[ID], ID), "GCP");
});

test("renameMachine with an empty alias goes back to the machine's name", () => {
  let hub = learnMachine({ machines: {}, last: null }, { machine: ID, name: "laptop" }, "https://a:1", 1);
  hub = renameMachine(renameMachine(hub, ID, "Home"), ID, "   ");
  assert.equal("alias" in hub.machines[ID], false);
  assert.equal(displayName(hub.machines[ID], ID), "laptop");
});

test("renameMachine caps the alias and leaves unknown machines alone", () => {
  let hub = learnMachine({ machines: {}, last: null }, { machine: ID, name: "laptop" }, "https://a:1", 1);
  assert.equal(renameMachine(hub, ID, "x".repeat(100)).machines[ID].alias.length, 40);
  assert.equal(renameMachine(hub, ID, "a\u0007b").machines[ID].alias, "ab");
  assert.deepEqual(renameMachine(hub, OTHER, "x"), hub);
});

test("displayName falls back to the name, then the id", () => {
  assert.equal(displayName({ name: "", candidates: [] }, ID), ID.slice(0, 8));
  assert.equal(displayName({ name: "b", alias: "", candidates: [] }, ID), "b");
});

test("learnMachine keeps the machine's badge from a real hello, checked", () => {
  const hello = (badge) => ({ app: "unky-mo", machine: ID, name: "g", badge });
  let hub = learnMachine({ machines: {}, last: null }, hello({ text: "read-only", color: "blue" }), "https://a:1", 1);
  assert.deepEqual(hubBadge(hub.machines[ID]), { text: "read-only", color: "blue" });
  // The searches record an address with only the id: the badge stays.
  hub = learnMachine(hub, { machine: ID }, "https://b:1", 2);
  assert.deepEqual(hubBadge(hub.machines[ID]), { text: "read-only", color: "blue" });
  hub = learnMachine(hub, hello({ text: "prod", color: "url(x)" }), "https://a:1", 3);
  assert.deepEqual(hubBadge(hub.machines[ID]), { text: "prod", color: "gray" });
  // A machine that drops its badge loses it here too.
  hub = learnMachine(hub, hello(undefined), "https://a:1", 4);
  assert.equal(hubBadge(hub.machines[ID]), null);
  assert.equal(hubBadge({ badge: { text: "x".repeat(50), color: "red" } }).text.length, 24);
});

test("addManual takes the badge too", () => {
  const { addManual } = require("../static/hub-model.js");
  const hub = addManual({ machines: {}, last: null }, { app: "unky-mo", machine: ID, name: "g", badge: { text: "read-only", color: "blue" } }, "https://g:1", 1);
  assert.deepEqual(hubBadge(hub.machines[ID]), { text: "read-only", color: "blue" });
});

// ── Open on start (docs/plans/machine-switch.md) ─────────────────────
const { setStart } = require("../static/hub-model.js");

function twoMachines() {
  let hub = learnMachine({ machines: {}, last: null }, { machine: ID, name: "laptop" }, "https://a:1", 1);
  return learnMachine(hub, { machine: OTHER, name: "gcp" }, "https://g:1", 2);
}

test("setStart picks a known machine, null clears it, and loadHub keeps it", () => {
  const s = memStorage();
  let hub = setStart(twoMachines(), OTHER);
  assert.equal(hub.start, OTHER);
  saveHub(s, hub);
  assert.equal(loadHub(s).start, OTHER);
  assert.equal(setStart(hub, null).start, null);
  assert.deepEqual(setStart(hub, "fedcba98"), hub, "an unknown machine is ignored");
  s.setItem("mo.hub", JSON.stringify({ machines: {}, last: null, start: OTHER }));
  assert.equal(loadHub(s).start, null, "a start machine that isn't stored is dropped");
  s.setItem("mo.hub", JSON.stringify({ machines: {}, last: null }));
  assert.equal(loadHub(s).start, null);
});

test("forwardDecision opens the start machine over this address", () => {
  const hub = setStart(twoMachines(), OTHER);
  const own = { machine: ID };
  // This address answers, but the start machine answers too: go there.
  assert.deepEqual(forwardDecision({ own, stay: false, found: { [OTHER]: "https://g:1" }, hub, origin: "https://a:1" }), { kind: "go", url: "https://g:1", id: OTHER });
  // Not yet known whether it answers: wait for it.
  assert.deepEqual(forwardDecision({ own, stay: false, found: {}, hub, origin: "https://a:1" }), { kind: "wait" });
  // It doesn't answer (or needs a sign-in): this address, as before.
  assert.deepEqual(forwardDecision({ own, stay: false, found: { [OTHER]: null }, hub, origin: "https://a:1" }), { kind: "own" });
  // stay always wins.
  assert.deepEqual(forwardDecision({ own, stay: true, found: { [OTHER]: "https://g:1" }, hub, origin: "https://a:1" }), { kind: "stay" });
});

test("forwardDecision with the start machine being this address", () => {
  const hub = setStart(twoMachines(), ID);
  assert.deepEqual(forwardDecision({ own: { machine: ID }, stay: false, found: {}, hub, origin: "https://a:1" }), { kind: "own" });
  // Found at this very address after a slow first probe: own, late.
  assert.deepEqual(forwardDecision({ own: null, stay: false, found: { [ID]: "https://a:1" }, hub, origin: "https://a:1" }), { kind: "own", late: true });
});

test("forwardDecision without this address: start before last", () => {
  let hub = setStart(twoMachines(), ID); // last is OTHER
  assert.equal(hub.last, OTHER);
  assert.deepEqual(forwardDecision({ own: null, stay: false, found: { [OTHER]: "https://g:1" }, hub, origin: "https://x:1" }), { kind: "wait" });
  assert.deepEqual(forwardDecision({ own: null, stay: false, found: { [OTHER]: "https://g:1", [ID]: "https://a:1" }, hub, origin: "https://x:1" }), { kind: "go", url: "https://a:1", id: ID });
  assert.deepEqual(forwardDecision({ own: null, stay: false, found: { [OTHER]: "https://g:1", [ID]: null }, hub, origin: "https://x:1" }), { kind: "go", url: "https://g:1", id: OTHER });
  hub = setStart(hub, null);
  assert.deepEqual(forwardDecision({ own: null, stay: false, found: { [OTHER]: "https://g:1" }, hub, origin: "https://x:1" }), { kind: "go", url: "https://g:1", id: OTHER });
});

// ── Continue on another machine (docs/plans/web-sync.md step 4) ─────────
const { frameMessage, machineList } = require("../static/hub-model.js");

test("frameMessage takes the frame's machine-list question and mo-open", () => {
  const frame = {}, origin = "https://a:1";
  const ev = (data) => ({ source: frame, origin, data });
  assert.deepEqual(frameMessage(ev({ type: "mo-machine-list" }), frame, origin), { type: "mo-machine-list" });
  assert.deepEqual(frameMessage(ev({ type: "mo-open", machine: OTHER, next: "/continue?name=a&session=b" }), frame, origin),
    { type: "mo-open", machine: OTHER, next: "/continue?name=a&session=b" });
  // A machine that isn't an id, or a next that isn't a path here: refused.
  assert.equal(frameMessage(ev({ type: "mo-open", machine: "x", next: "/continue" }), frame, origin), null);
  assert.equal(frameMessage(ev({ type: "mo-open", machine: OTHER, next: "https://evil.example/" }), frame, origin), null);
  assert.equal(frameMessage(ev({ type: "mo-open", machine: OTHER, next: "//evil.example/" }), frame, origin), null);
  assert.equal(frameMessage(ev({ type: "mo-open", machine: OTHER, next: "/hub" }), frame, origin), null);
});

test("machineList: the other machines, the last used first, by the name this device uses", () => {
  let hub = learnMachine({ machines: {}, last: null }, { machine: ID, name: "laptop" }, "https://a:1", 1);
  hub = learnMachine(hub, { machine: OTHER, name: "unky-mo" }, "https://g:1", 2);
  const third = "abcdefabcdefabcdefabcdefabcdefab";
  hub = learnMachine(hub, { machine: third, name: "desk" }, "https://d:1", 3);
  const { renameMachine } = require("../static/hub-model.js");
  hub = renameMachine(hub, OTHER, "GCP");
  hub = { ...hub, last: OTHER };
  assert.deepEqual(machineList(hub, ID), [{ id: OTHER, name: "GCP" }, { id: third, name: "desk" }]);
  assert.deepEqual(machineList({ machines: {}, last: null }, ID), []);
});

// ── Machines known from the sync repo ("Continue on…") ─────────────────
const { requestedMachine, addCandidates } = require("../static/hub-model.js");

test("requestedMachine takes addresses for a machine the launcher hasn't met", () => {
  const empty = { machines: {}, last: null };
  const q = (s) => new URLSearchParams(s);
  assert.equal(requestedMachine(q(`machine=${OTHER}&next=/continue`), empty), null, "unknown and no address: nothing to go on");
  assert.deepEqual(
    requestedMachine(q(`machine=${OTHER}&next=/continue%3Fname%3Dp&addr=https://g.run.app&addr=javascript:x&addr=10.0.0.5`), empty),
    { id: OTHER, next: "/continue?name=p", addrs: ["https://g.run.app", "https://10.0.0.5:7890"] });
  const known = learnMachine(empty, { machine: OTHER, name: "g" }, "https://g:1", 1);
  assert.deepEqual(requestedMachine(q(`machine=${OTHER}`), known), { id: OTHER, next: "/", addrs: [] });
});

test("addCandidates adds a machine with its reported addresses, or adds to one", () => {
  let hub = addCandidates({ machines: {}, last: null }, OTHER, ["https://g.run.app"]);
  assert.deepEqual(hub.machines[OTHER].candidates.map((c) => [c.url, c.source]), [["https://g.run.app", "reported"]]);
  hub = addCandidates(hub, OTHER, ["https://g.run.app", "https://10.0.0.5:7890"]);
  assert.equal(hub.machines[OTHER].candidates.length, 2);
  assert.deepEqual(addCandidates(hub, "nope", ["https://x"]), hub);
  assert.deepEqual(addCandidates(hub, ID, []), hub, "nothing to add: unchanged");
});

test("frameMessage passes mo-open's addresses, checked", () => {
  const frame = {}, origin = "https://a:1";
  const m = frameMessage({ source: frame, origin, data: { type: "mo-open", machine: OTHER, next: "/continue", addrs: ["https://g.run.app", "file:///etc", 7] } }, frame, origin);
  assert.deepEqual(m, { type: "mo-open", machine: OTHER, next: "/continue", addrs: ["https://g.run.app"] });
});
