// The launcher's pure logic (docs/plans/pwa.md): which machines this app
// knows, at which addresses, and finding the one that answers. No DOM;
// hub.js draws it. Tested in jstests/hub_model.test.js.

// CORE_RELEASE is the launcher's release. Raise it whenever a core file
// changes (the Go test TestCoreReleaseTable says so): installed apps only
// take a core with a higher release.
const CORE_RELEASE = 9;

// HUB_PROTOCOL is the hub API and message version this launcher speaks
// (HubProtocol in Go). Machines one version away still work.
const HUB_PROTOCOL = 1;

const HUB_KEY = "mo.hub";
const DEFAULT_PORT = "7890";

function isMachineID(s) {
  return typeof s === "string" && /^[0-9a-f]{32}$/.test(s);
}

// normalizeAddress turns what someone typed into an origin
// ("https://host:port"), or null. https only (an installed app needs a
// secure context), except localhost; no user info, path or query.
function normalizeAddress(input) {
  const typed = String(input || "").trim();
  if (!typed) return null;
  // Without a scheme it's a bare host[:port], on mo web's default port.
  const bare = !/^[a-z][a-z0-9+.-]*:\/\//i.test(typed);
  let u;
  try {
    u = new URL(bare ? "https://" + typed : typed);
  } catch {
    return null;
  }
  const local = u.hostname === "localhost" || u.hostname === "127.0.0.1";
  if (u.protocol !== "https:" && !(u.protocol === "http:" && local)) return null;
  if (!u.hostname || u.username || u.password || u.search || u.hash || u.pathname !== "/") return null;
  if (bare && !u.port && !/:\d+$/.test(typed)) u.port = DEFAULT_PORT;
  return u.origin;
}

function loadHub(storage) {
  try {
    const raw = storage.getItem(HUB_KEY);
    const hub = raw ? JSON.parse(raw) : null;
    if (hub && typeof hub.machines === "object" && hub.machines) {
      const start = isMachineID(hub.start) && hub.machines[hub.start] ? hub.start : null;
      return { machines: hub.machines, last: hub.last || null, start };
    }
  } catch {
    // unreadable: start over
  }
  return { machines: {}, last: null, start: null };
}

function saveHub(storage, hub) {
  try {
    storage.setItem(HUB_KEY, JSON.stringify(hub));
  } catch {
    // storage full or blocked: the launcher still works for this visit
  }
}

function withMachine(hub, id, fn) {
  const machines = { ...hub.machines };
  const m = machines[id] ? { ...machines[id], candidates: machines[id].candidates.map((c) => ({ ...c })) } : { name: "", candidates: [] };
  fn(m);
  machines[id] = m;
  return { ...hub, machines };
}

function addCandidate(m, url, source) {
  let c = m.candidates.find((x) => x.url === url);
  if (!c) {
    c = { url, source, lastOk: 0, lastFail: 0 };
    m.candidates.push(c);
  } else if (source === "learned" || source === "manual") {
    c.source = c.source === "manual" ? "manual" : source;
  }
  return c;
}

// HUB_BADGE_COLORS are the colors a machine's badge may have ([web]
// badge_color); hub.css maps each to a theme token.
const HUB_BADGE_COLORS = ["gray", "blue", "green", "yellow", "red", "purple"];

// cleanBadge checks a badge a machine sent: text capped, an unknown color
// gray. null for no badge.
function cleanBadge(b) {
  if (!b || typeof b !== "object" || typeof b.text !== "string" || !b.text.trim()) return null;
  return { text: b.text.trim().slice(0, 24), color: HUB_BADGE_COLORS.includes(b.color) ? b.color : "gray" };
}

// hubBadge is the badge to show for a stored machine, or null.
function hubBadge(m) {
  return cleanBadge(m && m.badge);
}

// renameMachine sets what this device calls a machine. The machine's own
// name keeps updating underneath; an empty alias goes back to it.
function renameMachine(hub, id, alias) {
  if (!hub.machines[id]) return hub;
  const clean = String(alias || "").replace(/[\u0000-\u001f\u007f]/g, "").trim().slice(0, 40);
  return withMachine(hub, id, (m) => {
    if (clean) m.alias = clean;
    else delete m.alias;
  });
}

// displayName: this device's alias, else the machine's name, else its id.
function displayName(m, id) {
  return (m && (m.alias || m.name)) || String(id).slice(0, 8);
}

// applyHello takes a machine's name, and its badge from a real hello.
function applyHello(m, hello) {
  if (hello.name) m.name = String(hello.name);
  if (hello.app === "unky-mo") {
    const badge = cleanBadge(hello.badge);
    if (badge) m.badge = badge;
    else delete m.badge;
  }
}

// learnMachine records that url answered as hello's machine. Only a real
// hello (the probes') updates the badge: the searches pass just the id.
function learnMachine(hub, hello, url, now) {
  if (!hello || !isMachineID(hello.machine)) return hub;
  const next = withMachine(hub, hello.machine, (m) => {
    applyHello(m, hello);
    addCandidate(m, url, "learned").lastOk = now;
  });
  next.last = hello.machine;
  return next;
}

// mergeAddrs adds the addresses a machine reported (GET /api/hub/addrs).
function mergeAddrs(hub, id, urls) {
  if (!hub.machines[id]) return hub;
  return withMachine(hub, id, (m) => {
    for (const raw of urls || []) {
      const url = normalizeAddress(raw);
      if (url && sameOrigin(raw, url)) addCandidate(m, url, "reported");
    }
  });
}

function sameOrigin(raw, origin) {
  try {
    return new URL(raw).origin === origin;
  } catch {
    return false;
  }
}

// addManual adds an address someone typed to a machine that answered there.
function addManual(hub, hello, url, now) {
  if (!hello || !isMachineID(hello.machine)) return hub;
  const next = withMachine(hub, hello.machine, (m) => {
    applyHello(m, hello);
    const c = addCandidate(m, url, "manual");
    c.lastOk = now;
  });
  return next;
}

function markFailed(hub, id, url, now) {
  if (!hub.machines[id]) return hub;
  return withMachine(hub, id, (m) => {
    const c = m.candidates.find((x) => x.url === url);
    if (c) c.lastFail = now;
  });
}

function isIPHost(url) {
  const host = new URL(url).hostname;
  return /^\d+\.\d+\.\d+\.\d+$/.test(host) || host.startsWith("[");
}

// orderCandidates: addresses that worked, most recent first; then names
// (.local, VPN, DNS), which survive network changes; then the rest.
function orderCandidates(machine) {
  const rank = (c) => (c.lastOk ? 0 : isIPHost(c.url) ? 2 : 1);
  return [...machine.candidates].sort((a, b) => rank(a) - rank(b) || b.lastOk - a.lastOk);
}

// SIGNIN is probe's answer for an address that answers with a redirect:
// a sign-in in front of mo (Google IAP, docs/plans/pwa.md "Behind a
// sign-in proxy"). mo's own hello never redirects. It names no machine, so
// "hello.machine === id" checks treat it as not this machine.
const SIGNIN = Object.freeze({ signin: true });

// probe asks url for its hello, giving up after timeoutMs. null when it
// doesn't answer as unky-mo, SIGNIN when a sign-in stands in front of it.
// Cookies go only to this page's own origin ("same-origin"): behind a
// sign-in proxy its session cookie is what lets the hello through, while
// another machine's hello never carries anything of this address's.
async function probe(url, env) {
  const ctrl = typeof AbortController === "function" ? new AbortController() : null;
  let timer;
  const timeout = new Promise((resolve) => {
    timer = env.setTimeout(() => {
      if (ctrl) ctrl.abort();
      resolve(null);
    }, env.timeoutMs);
  });
  const ask = (async () => {
    try {
      const res = await env.fetch(url + "/api/hub/hello", { cache: "no-store", credentials: "same-origin", mode: "cors", redirect: "manual", signal: ctrl ? ctrl.signal : undefined });
      if (res.type === "opaqueredirect") return SIGNIN;
      if (!res.ok) return null;
      const hello = await res.json();
      return hello && hello.app === "unky-mo" && isMachineID(hello.machine) ? hello : null;
    } catch {
      return null;
    }
  })();
  const out = await Promise.race([ask, timeout]);
  env.clearTimeout(timer);
  return out;
}

// SIGNIN_RETRY_MS: the launcher goes to an address's sign-in by itself at
// most once in this long. A sign-in that comes back without working (or a
// network that drops on the way) would otherwise bounce between the
// launcher and the sign-in page.
const SIGNIN_RETRY_MS = 60000;

// autoSignin says whether to go to the sign-in now, given when the last
// automatic try was (0: never).
function autoSignin(lastAt, now) {
  return !(lastAt > 0 && now - lastAt >= 0 && now - lastAt < SIGNIN_RETRY_MS);
}

// findMachine finds the address machine id answers at: the best candidate
// gets a head start, then every candidate is tried at once. The first
// hello naming the machine wins; another machine at an address (the same
// IP on another network) doesn't count. null when none answers; the
// addresses that asked for a sign-in are added to signins, when given.
function findMachine(id, machine, env, signins) {
  const order = orderCandidates(machine);
  if (!order.length) return Promise.resolve(null);
  return new Promise((resolve) => {
    let pending = order.length;
    let done = false;
    const finish = (url) => {
      if (done) return;
      if (url) {
        done = true;
        resolve(url);
      } else if (--pending === 0) {
        done = true;
        resolve(null);
      }
    };
    const run = (c) => probe(c.url, env).then((hello) => {
      if (hello === SIGNIN && signins) signins.add(c.url);
      finish(hello && hello.machine === id ? c.url : null);
    });
    const [first, ...rest] = order;
    run(first);
    if (rest.length) env.setTimeout(() => { if (!done) rest.forEach(run); }, order[0].lastOk ? env.headStartMs : 0);
  });
}

// targetPath is the page the launcher stands in for: "/" for the launcher
// itself, else the page that was asked for when this address didn't answer.
function targetPath(loc) {
  if (loc.pathname === "/hub") return "/";
  return loc.pathname + loc.search + loc.hash;
}

// setStart chooses the machine the app opens on start (null: this
// address, as before). Only a known machine.
function setStart(hub, id) {
  if (id !== null && !hub.machines[id]) return hub;
  return { ...hub, start: id };
}

// forwardDecision says what the launcher does once it knows what answers:
// "own" (open the page at this address), "go" (to the machine id at url),
// "wait" (the start machine's search hasn't finished) or "stay" (show the
// list). The start machine (setStart) comes first, whether or not this
// address answers; then this address; then the last machine used. origin
// is this page's own address: a machine found there is "own" too, since
// going there would load this same launcher again (the login redirect, or
// the worker's fallback for a slow page), whose first probe can time out
// the same way: a loop that never shows the login form or the page.
function forwardDecision({ own, stay, found, hub, origin }) {
  if (stay) return { kind: "stay" };
  found = found || {};
  const at = (id) => {
    const url = found[id];
    if (!url) return null;
    return origin && url === origin ? { kind: "own", late: !own } : { kind: "go", url, id };
  };
  const start = hub.start;
  if (start && !(own && own.machine === start)) {
    if (!(start in found)) return { kind: "wait" };
    const d = at(start);
    if (d) return d.late === false ? { kind: "own" } : d;
  }
  if (own) return { kind: "own" };
  return (hub.last && at(hub.last)) || { kind: "stay" };
}

// loginState reads the answer to GET /api/hub/whoami: "in" (logged in),
// "out" (show the login form), "open" (no login configured: 404) or "error"
// (anything else, a network failure is status 0). Only "in" and "open" may
// go on to the page: going there otherwise only comes back to the launcher
// (the login redirect), a loop. 429 is the server throttling failed basic
// logins, usually a wrong password the browser remembered from the old prompt.
function loginState(status) {
  if (status === 401) return "out";
  if (status === 404) return "open";
  if (status >= 200 && status < 300) return "in";
  return "error";
}

// safeNext is where to go after logging in: a path on this address, never
// another site and never the launcher itself.
function safeNext(next) {
  if (typeof next !== "string" || !next.startsWith("/") || next.startsWith("//") || next.startsWith("/\\")) return null;
  if (next === "/hub" || next.startsWith("/hub?") || next.startsWith("/hub/")) return null;
  return next;
}

// hubDeviceLabel guesses a name for this device ("Chrome on Android"),
// which the person can change before logging in.
function hubDeviceLabel(ua, standalone) {
  const os = /iPhone/.test(ua) ? "iPhone"
    : /iPad/.test(ua) ? "iPad"
    : /Android/.test(ua) ? "Android"
    : /Mac OS X|Macintosh/.test(ua) ? "macOS"
    : /Windows/.test(ua) ? "Windows"
    : /CrOS/.test(ua) ? "ChromeOS"
    : /Linux/.test(ua) ? "Linux"
    : "";
  const browser = /Edg\//.test(ua) ? "Edge"
    : /Firefox\/|FxiOS/.test(ua) ? "Firefox"
    : /Chrome\/|CriOS/.test(ua) ? "Chrome"
    : /Safari\//.test(ua) ? "Safari"
    : "Browser";
  const ios = os === "iPhone" || os === "iPad";
  const name = standalone ? (ios ? "Home Screen app" : `${browser} app`) : browser;
  return os ? `${name} on ${os}` : name;
}

// The shell keeps a device token per machine (docs/plans/pwa.md step 4),
// never a password.
const TOKENS_KEY = "mo.hub.tokens";

function loadTokens(storage) {
  try {
    const t = JSON.parse(storage.getItem(TOKENS_KEY) || "{}");
    if (!t || typeof t !== "object" || Array.isArray(t)) return {};
    const out = {};
    for (const [id, token] of Object.entries(t)) if (isMachineID(id) && typeof token === "string") out[id] = token;
    return out;
  } catch {
    return {};
  }
}

function saveToken(storage, id, token) {
  if (!isMachineID(id)) return;
  const t = loadTokens(storage);
  t[id] = token;
  try {
    storage.setItem(TOKENS_KEY, JSON.stringify(t));
  } catch {
    // the shell asks for the password again next time
  }
}

function dropToken(storage, id) {
  const t = loadTokens(storage);
  delete t[id];
  try {
    storage.setItem(TOKENS_KEY, JSON.stringify(t));
  } catch {
    // nothing to do
  }
}

const FRAME_MESSAGES = new Set(["mo-ready", "mo-path", "mo-lost", "mo-unauthorized", "mo-machines", "mo-notify", "mo-machine-list", "mo-open"]);

// frameMessage returns a message the embedded machine sent, or null for
// anything from another window or origin, or that the shell doesn't know.
function frameMessage(event, frameWin, frameOrigin) {
  if (!event || event.source !== frameWin || event.origin !== frameOrigin) return null;
  const m = event.data;
  if (!m || typeof m !== "object" || !FRAME_MESSAGES.has(m.type)) return null;
  if (m.type === "mo-path") {
    if (typeof m.path !== "string" || !m.path.startsWith("/") || m.path.startsWith("//")) return null;
    return { type: "mo-path", path: m.path, title: typeof m.title === "string" ? m.title : "" };
  }
  if (m.type === "mo-open") {
    // "Continue on…": open that machine at that page (a path there).
    const next = safeNext(m.next);
    if (!isMachineID(m.machine) || !next) return null;
    const out = { type: "mo-open", machine: m.machine, next };
    if (Array.isArray(m.addrs)) out.addrs = cleanAddrs(m.addrs);
    return out;
  }
  return { type: m.type };
}

// machineList: the machines this app knows other than `except` (the one
// asking), for "Continue on…": the last used first, then by name, named as
// this device calls them.
function machineList(hub, except) {
  return Object.keys(hub.machines)
    .filter((id) => id !== except)
    .map((id) => ({ id, name: displayName(hub.machines[id], id) }))
    .sort((a, b) => (b.id === hub.last) - (a.id === hub.last) || a.name.localeCompare(b.name));
}

// shouldEmbed: the installed app shows another address in a frame, so it
// never leaves its own origin. Its own address, and a browser tab, open
// the page directly.
function shouldEmbed({ shell, url, own }) {
  return Boolean(shell) && url !== own;
}

// coreUpdate says whether to install a core another machine (or this
// address) offers: only from a machine this device trusts, only a valid
// document, only a newer release. Never a downgrade.
function coreUpdate({ core, running, trusted }) {
  if (!trusted || !core || typeof core !== "object") return false;
  if (!Number.isInteger(core.release) || !core.files || typeof core.files !== "object" || !core.files[core.entry]) return false;
  return core.release > running;
}

// baseWarning says whether to tell the person their app's base (worker or
// manifest) is older than what a machine ships, which only reinstalling or
// opening the install address fixes. null when there's nothing to say: no
// newer base, the own address answers (the browser updates it then), or
// this version was dismissed.
function baseWarning({ installed, offered, ownAnswers, dismissed }) {
  if (!installed || !offered || installed.sw == null) return null;
  const newer = offered.sw > installed.sw || offered.manifest > installed.manifest;
  if (!newer || ownAnswers) return null;
  const key = `${offered.sw}:${offered.manifest}`;
  return key === dismissed ? null : { key };
}

// protocolCheck compares a machine's protocol with this launcher's.
function protocolCheck(theirs) {
  if (!Number.isInteger(theirs) || theirs < HUB_PROTOCOL - 1) return "machine-old";
  if (theirs > HUB_PROTOCOL + 1) return "launcher-old";
  return "ok";
}

// keyBytes decodes a VAPID public key (base64url) for pushManager.subscribe.
function keyBytes(b64) {
  const s = (b64 + "=".repeat((4 - (b64.length % 4)) % 4)).replace(/-/g, "+").replace(/_/g, "/");
  return Uint8Array.from(atob(s), (c) => c.charCodeAt(0));
}

function sameKeyBytes(a, b64) {
  if (!a) return false;
  const x = new Uint8Array(a);
  const y = keyBytes(b64);
  return x.length === y.length && x.every((v, i) => v === y[i]);
}

// pushScope is where the shell registers the worker that receives a
// machine's pushes (docs/plans/pwa.md step 6).
function pushScope(id) {
  return `/hub/push/${id}/`;
}

// requestedMachine reads ?machine=<id>&next=<path>, which a notification
// delivered through the shell opens. null unless the machine is known.
// The addresses may come with it (addr=, from the sync repo's machine
// records, for "Continue on…"): a machine this launcher hasn't met is
// found by them. They're only candidates: nothing goes to one before its
// hello names the machine.
function requestedMachine(params, hub) {
  const id = params.get("machine");
  if (!isMachineID(id)) return null;
  const addrs = cleanAddrs(params.getAll("addr"));
  if (!hub.machines[id] && !addrs.length) return null;
  return { id, next: safeNext(params.get("next")) || "/", addrs };
}

// cleanAddrs keeps the valid addresses (normalizeAddress), at most 8.
function cleanAddrs(list) {
  const out = [];
  for (const a of Array.isArray(list) ? list : []) {
    const url = typeof a === "string" ? normalizeAddress(a) : null;
    if (url && !out.includes(url)) out.push(url);
  }
  return out.slice(0, 8);
}

// addCandidates adds reported addresses to a machine, adding the machine
// itself when it's new (its name comes with its first hello).
function addCandidates(hub, id, urls) {
  const clean = cleanAddrs(urls);
  if (!isMachineID(id) || !clean.length) return hub;
  return withMachine(hub, id, (m) => {
    for (const url of clean) addCandidate(m, url, "reported");
  });
}

if (typeof module === "object" && module.exports) {
  module.exports = {
    CORE_RELEASE, loginState, setStart, renameMachine, displayName, hubBadge, HUB_BADGE_COLORS, normalizeAddress, loadHub, saveHub, learnMachine, mergeAddrs, addManual, markFailed,
    orderCandidates, probe, SIGNIN, autoSignin, findMachine, targetPath, forwardDecision, isMachineID, safeNext, hubDeviceLabel,
    loadTokens, saveToken, dropToken, frameMessage, shouldEmbed, machineList, addCandidates,
    coreUpdate, baseWarning, protocolCheck, HUB_PROTOCOL, pushScope, requestedMachine, keyBytes, sameKeyBytes,
  };
}
