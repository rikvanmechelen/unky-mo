// Session sync in the chat view (docs/plans/web-sync.md): the Sync section
// at the bottom of the Files panel, and the mark on its rail tab. Each
// session the window's checkout has in the sync repo (mo sync), where it
// stands against the copy here, and Sync / Pull. The server works out the
// states (GET /api/sessions/{w}/sync); this draws them. The pure parts
// (syncRail, syncHeadline, syncOthers, syncAge) are tested in
// jstests/sync_model.test.js. Uses el() from common.js.

const SYNC_POLL_MS = 15000; // what's here: cheap
const SYNC_FETCH_MS = 120000; // the remote too (the server allows one a minute)

// syncAge: "5m ago" for a timestamp, "" for none.
function syncAge(iso, now) {
  const t = Date.parse(iso || "");
  if (!Number.isFinite(t)) return "";
  const s = Math.max(0, (now - t) / 1000);
  if (s < 60) return "just now";
  if (s < 3600) return `${Math.floor(s / 60)}m ago`;
  if (s < 86400) return `${Math.floor(s / 3600)}h ago`;
  return `${Math.floor(s / 86400)}d ago`;
}

const SYNC_RAIL_TITLES = {
  current: "Synced",
  ahead: "Changed since it was synced",
  behind: "A newer copy is in the sync repo",
  incoming: "Another session of this checkout is waiting to be pulled",
  unsynced: "Not synced",
};

// syncRail is the mark on the Files rail tab: the live session's state
// ("current" green, "ahead" yellow, "behind" blue, "unsynced" grey), or
// "incoming" (blue) when another of the checkout's sessions is newer
// elsewhere and this one doesn't need a push. null: no mark.
function syncRail(view) {
  if (!view || !view.configured || !view.live) return null;
  let state = view.live.state;
  const waiting = (view.sessions || []).some((s) => !s.live && s.state === "behind");
  if (waiting && (state === "current" || state === "unsynced")) state = "incoming";
  return { state, title: SYNC_RAIL_TITLES[state] || "" };
}

// syncHeadline: the window's own session, and the one thing to do about it.
function syncHeadline(view, now) {
  const live = view && view.live;
  if (!live) return { state: "none", text: "No session in this window", detail: "", action: null, label: "" };
  const from = [live.host ? `from ${live.host}` : "", syncAge(live.pushedAt, now)].filter(Boolean).join(" · ");
  switch (live.state) {
    case "current":
      return { state: "current", text: "Synced", detail: from, action: "push", label: "Sync again" };
    case "ahead":
      return { state: "ahead", text: "Changed since it was synced", detail: from ? `last synced ${from}` : "", action: "push", label: "Sync" };
    case "behind":
      // Pulling over a running session would lose what Claude writes.
      return { state: "behind", text: "A newer copy is in the sync repo", detail: [from, "stop this session to pull it"].filter(Boolean).join(" · "), action: null, label: "" };
    default:
      return { state: "unsynced", text: "Not synced yet", detail: "", action: "push", label: "Sync" };
  }
}

// syncOthers: the checkout's other synced sessions, newest push first (as
// the server sends them): Pull for the ones newer elsewhere, Resume for the
// ones here (startSession in the window's checkout).
function syncOthers(view, now) {
  return ((view && view.sessions) || []).filter((s) => !s.live).map((s) => ({
    sessionId: s.sessionId,
    title: s.title || "Untitled session",
    meta: [s.host, syncAge(s.pushedAt, now)].filter(Boolean).join(" · "),
    state: s.state,
    action: s.state === "behind" ? "pull" : s.state === "current" || s.state === "ahead" ? "resume" : null,
  }));
}

// ── Continue on another machine (docs/plans/web-sync.md step 4) ──────

const isMachineIDText = (s) => typeof s === "string" && /^[0-9a-f]{32}$/.test(s);

// appMachines reads the launcher's machine list (localStorage "mo.hub",
// readable when this page shares the launcher's origin): the machines
// other than `except`, the last used first, named as this device calls
// them.
function appMachines(raw, except) {
  let hub;
  try {
    hub = JSON.parse(raw || "null");
  } catch {
    return [];
  }
  const machines = (hub && typeof hub.machines === "object" && hub.machines) || {};
  return Object.keys(machines)
    .filter((id) => isMachineIDText(id) && id !== except)
    .map((id) => ({ id, name: String(machines[id].alias || machines[id].name || id.slice(0, 8)) }))
    .sort((a, b) => (b.id === hub.last) - (a.id === hub.last) || a.name.localeCompare(b.name));
}

// mergeMachines: the machines to offer in "Continue on…", from the
// launcher (its list, or the installed app's shell's answer: the names this
// device uses, the last used first) and from the sync repo's machine
// records (every machine that syncs, with the addresses it's reached at),
// never this one.
function mergeMachines({ launcher, registry, self }) {
  const out = [];
  const byId = new Map();
  for (const m of Array.isArray(launcher) ? launcher : []) {
    if (!m || !isMachineIDText(m.id) || m.id === self || byId.has(m.id)) continue;
    const entry = { id: m.id, name: String(m.name || m.id.slice(0, 8)), addrs: [] };
    byId.set(m.id, entry);
    out.push(entry);
  }
  for (const r of Array.isArray(registry) ? registry : []) {
    if (!r || !isMachineIDText(r.id) || r.id === self) continue;
    const addrs = (Array.isArray(r.addrs) ? r.addrs : []).filter((a) => typeof a === "string");
    const known = byId.get(r.id);
    if (known) {
      known.addrs = addrs;
      continue;
    }
    const entry = { id: r.id, name: String(r.name || r.id.slice(0, 8)), addrs };
    byId.set(r.id, entry);
    out.push(entry);
  }
  return out;
}

// machineLabel names the machine that pushed an entry: the launcher's name
// for its id when this device knows it, else its hostname.
function machineLabel(entry, names) {
  return (entry.machine && names && names[entry.machine]) || entry.host || "another machine";
}

// continueHref is the /continue page for a synced session.
function continueHref(name, sessionId) {
  return `/continue?${new URLSearchParams({ name, session: sessionId })}`;
}

// pendingHandoffs: sessions another machine handed to this one (GET
// /api/sync's machine), not running here yet, not dismissed on this
// device (keys "<session>|<handoffAt>"), newest first.
function pendingHandoffs(view, dismissed) {
  if (!view || !view.machine) return [];
  const gone = new Set(dismissed || []);
  return (view.entries || [])
    .filter((e) => e.handoffTo === view.machine && !e.windowId)
    .map((e) => ({ ...e, key: `${e.sessionId}|${e.handoffAt}`, href: continueHref(e.name, e.sessionId) }))
    .filter((e) => !gone.has(e.key))
    .sort((a, b) => Date.parse(b.handoffAt || 0) - Date.parse(a.handoffAt || 0));
}

// syncCell: the dashboard Sessions table's sync column for one live
// session (its GET /api/sync entry, or null when it was never synced):
// the icon's state, a short age, the tooltip, and what a tap does ("push"
// or "details"). null when sync isn't set up here.
function syncCell(entry, configured, now) {
  if (!configured) return null;
  if (!entry) return { state: "unsynced", label: "", title: "Not synced: tap to sync it", action: "push" };
  const age = syncAge(entry.pushedAt, now);
  const label = age === "just now" ? "now" : age.replace(/ ago$/, "");
  switch (entry.state) {
    case "ahead":
      return { state: "ahead", label, title: `Changed since it was synced ${age}: tap to sync it`, action: "push" };
    case "behind":
      return { state: "behind", label, title: `A newer copy from ${entry.host || "another machine"} is in the sync repo (${age}): stop this session to pull it`, action: "details" };
    default:
      return { state: "current", label, title: `Synced from ${entry.host || "this machine"}, ${age}`, action: "details" };
  }
}

// checkoutSync: for one checkout on the project page ({branch, isMain,
// listed: the session ids its live and recent rows show}), the sync state
// of each listed session (marks) and rows for its other synced sessions
// (extra): Pull when newer elsewhere, Resume when here and not running.
function checkoutSync(view, project, checkout, now) {
  const out = { marks: {}, extra: [] };
  if (!view || !view.configured) return out;
  const name = checkout.isMain ? project : `${project}@${checkout.branch}`;
  const listed = new Set(checkout.listed || []);
  for (const e of view.entries || []) {
    if (e.name !== name) continue;
    out.marks[e.sessionId] = e.state;
    if (listed.has(e.sessionId) || e.windowId) continue;
    const meta = [e.host, syncAge(e.pushedAt, now)].filter(Boolean).join(" · ");
    out.extra.push({
      sessionId: e.sessionId, name: e.name, title: e.title || "Untitled session",
      meta: e.state === "behind" ? `${meta} · newer than here` : meta,
      state: e.state,
      action: e.state === "behind" ? "pull" : e.state === "current" || e.state === "ahead" ? "resume" : null,
    });
  }
  return out;
}

// elsewhereRows: the project's synced sessions whose branch has no checkout
// here ("From other machines", Pull & open).
function elsewhereRows(view, project, now) {
  if (!view || !view.configured) return [];
  return (view.entries || [])
    .filter((e) => e.project === project && e.state === "elsewhere")
    .map((e) => ({
      sessionId: e.sessionId, name: e.name, branch: e.branch,
      title: e.title || "Untitled session",
      meta: [e.host, syncAge(e.pushedAt, now)].filter(Boolean).join(" · "),
    }));
}

// overviewGroups sorts every synced session (GET /api/sync) by what needs
// doing, newest push first: waiting (newer elsewhere, or no checkout
// here), changed (changed here since the push), current. Each row's action:
// "chat" (running here, and nothing else to do from a list), "push"
// (running and changed), "pull", "open" (Pull & open: no checkout here),
// "resume".
function overviewGroups(view, now) {
  const g = { waiting: [], changed: [], current: [] };
  if (!view || !view.configured) return g;
  const entries = [...(view.entries || [])].sort((a, b) => Date.parse(b.pushedAt || 0) - Date.parse(a.pushedAt || 0));
  for (const e of entries) {
    let action;
    if (e.state === "elsewhere") action = "open";
    else if (e.windowId) action = e.state === "ahead" ? "push" : "chat";
    else action = e.state === "behind" ? "pull" : "resume";
    const row = {
      sessionId: e.sessionId, name: e.name, windowId: e.windowId || "",
      title: e.title || "Untitled session",
      where: e.branch ? `${e.project} · ${e.branch}` : e.project,
      meta: [e.host, syncAge(e.pushedAt, now)].filter(Boolean).join(" · "),
      state: e.state, action,
    };
    if (e.state === "behind" || e.state === "elsewhere") g.waiting.push(row);
    else if (e.state === "ahead") g.changed.push(row);
    else g.current.push(row);
  }
  return g;
}

// waitingCount: the sessions one can act on from the overview's "Waiting
// for you" (the header link's badge).
function waitingCount(view) {
  return overviewGroups(view, 0).waiting.filter((r) => r.action !== "chat").length;
}

// syncIcon: two arrows, up and down (the TUI's ⇅), drawn so every font
// shows it.
function syncIcon() {
  const ns = "http://www.w3.org/2000/svg";
  const svg = document.createElementNS(ns, "svg");
  svg.setAttribute("viewBox", "0 0 12 12");
  svg.setAttribute("aria-hidden", "true");
  svg.setAttribute("class", "sync-icon");
  for (const d of ["M3.5 10.5V1.5M1 4l2.5-2.5L6 4", "M8.5 1.5v9M6 8l2.5 2.5L11 8"]) {
    const p = document.createElementNS(ns, "path");
    p.setAttribute("d", d);
    svg.append(p);
  }
  return svg;
}

// createSyncPanel draws the Sync section into root. onRail(mark) gets
// syncRail's answer whenever it changes.
function createSyncPanel(root, { onRail } = {}) {
  let windowID = null;
  let available = false;
  let view = null;
  let gen = 0;
  let busy = false;
  let error = "";
  let info = "";
  let busyStep = ""; // what "Continue on…" is doing ("Looking for machines…", "Syncing…")
  let lastFetch = 0;
  let lastRail = "";

  const base = () => `/api/sessions/${encodeURIComponent(windowID)}/sync`;

  async function call(method, path, body) {
    const res = await fetch(path, {
      method,
      headers: body ? { "Content-Type": "application/json" } : undefined,
      body: body ? JSON.stringify(body) : undefined,
    });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(data.error || `request failed (${res.status})`);
    return data;
  }

  async function refresh(fetchRemote) {
    if (!windowID || !available || document.visibilityState !== "visible") return;
    const g = gen;
    const remote = fetchRemote || Date.now() - lastFetch >= SYNC_FETCH_MS;
    if (remote) lastFetch = Date.now();
    try {
      const data = await call("GET", base() + (remote ? "?fetch=1" : ""));
      if (g !== gen) return;
      view = data;
      if (!busy) error = data.fetchError ? `Couldn't check the sync repo: ${data.fetchError}` : "";
    } catch (err) {
      if (g !== gen) return;
      view = null;
      error = err.message;
    }
    render();
  }

  async function act(label, method, path, body) {
    busy = label;
    error = "";
    info = "";
    render();
    try {
      const data = await call(method, path, body);
      // A push prunes the sync repo by itself ([sync] limits): say so.
      if (data && data.pruned > 0) info = `Synced. Removed ${data.pruned} old session${data.pruned === 1 ? "" : "s"} from the sync repo.`;
    } catch (err) {
      error = err.message;
    } finally {
      busy = false;
    }
    await refresh(false);
  }

  // button: while its action runs (busy === label) it shows a spinner and
  // busyText (or "<label>…"), and every button waits.
  function button(label, onClick, quiet, busyText) {
    const working = busy === label;
    const b = el("button", {
      class: "sync-panel__btn" + (quiet ? " is-quiet" : "") + (working ? " is-busy" : ""),
      type: "button", "aria-busy": String(working),
      text: working ? (busyText || `${label}…`) : label,
    });
    b.disabled = !!busy;
    b.addEventListener("click", onClick);
    return b;
  }

  function render() {
    const rail = available && view ? syncRail(view) : null;
    const railKey = JSON.stringify(rail);
    if (railKey !== lastRail) {
      lastRail = railKey;
      if (onRail) onRail(rail);
    }
    root.hidden = !available || !view;
    if (root.hidden) return;
    const now = Date.now();
    const head = el("div", { class: "sync-panel__head" }, [
      el("span", { class: "sync-panel__title", text: "Session sync" }),
      el("span", { class: "sync-panel__checked", text: view.checkedAt ? `checked ${syncAge(view.checkedAt, now)}` : "" }),
    ]);
    if (view.configured) {
      const check = el("button", { class: "sync-panel__link", type: "button", text: "Check now", title: "Look in the sync repo for newer copies" });
      check.disabled = !!busy;
      check.addEventListener("click", () => { lastFetch = 0; refresh(true); });
      head.append(check);
    }
    const parts = [head];
    if (!view.configured) {
      parts.push(el("p", { class: "sync-panel__note", text: "Sync isn't set up on this machine. In a terminal: mo sync init <private repo URL>, then copy the key from a machine that has one (mo sync show-key), or make one with mo sync init-key." }));
    } else {
      const h = syncHeadline(view, now);
      const row = el("div", { class: `sync-panel__live is-${h.state}` }, [
        el("span", { class: "sync-panel__mark" }, [syncIcon()]),
        el("span", { class: "sync-panel__text" }, [
          el("span", { class: "sync-panel__state", text: h.text }),
          ...(h.detail ? [el("span", { class: "sync-panel__meta", text: h.detail })] : []),
        ]),
      ]);
      if (h.action === "push") row.append(button(h.label, () => act(h.label, "POST", base()), h.state === "current"));
      parts.push(row);
      if (view.live) {
        const cont = button("Continue on…", continueOn, true, busyStep || "Continue on…");
        cont.classList.add("sync-panel__continue");
        cont.title = "Sync this session and pick it up on another machine";
        parts.push(cont);
      }
      const others = syncOthers(view, now);
      if (others.length) {
        parts.push(el("div", { class: "sync-panel__sub", text: "Other sessions of this checkout" }));
        for (const o of others) {
          const r = el("div", { class: `sync-panel__other is-${o.state}` }, [
            el("span", { class: "sync-panel__mark" }, [syncIcon()]),
            el("span", { class: "sync-panel__text" }, [
              el("span", { class: "sync-panel__name", text: o.title, title: o.title }),
              el("span", { class: "sync-panel__meta", text: o.state === "behind" ? `${o.meta} · newer than here` : o.meta }),
            ]),
          ]);
          if (o.action === "pull") r.append(button("Pull", () => act("Pull", "POST", base() + "/pull", { sessionId: o.sessionId })));
          if (o.action === "resume") {
            const b = button("Resume", () => startSession(null, { resume_id: o.sessionId }, b, { windowID }), true);
            r.append(b);
          }
          parts.push(r);
        }
      }
    }
    if (info) parts.push(el("p", { class: "sync-panel__note", text: info }));
    if (error) parts.push(el("p", { class: "sync-panel__error", text: error }));
    root.replaceChildren(...parts);
  }

  // continueOn: "Continue on…". Pick a machine the app knows (the
  // launcher's list: read here when this page shares its origin, asked of
  // the installed app's shell when framed), keep or stop the session here,
  // push it with a hand-off, and open that machine at /continue (through
  // the launcher, which finds its address and sign-in).
  // step shows what "Continue on…" is doing on its button.
  function step(text) {
    busy = text ? "Continue on…" : false;
    busyStep = text;
    render();
  }

  // continueOn: "Continue on…". The machines come from the launcher (its
  // list here when this page shares its origin, or the installed app's
  // shell's answer when framed) and from the sync repo's machine records
  // (every machine that syncs: GET /api/sync/machines), merged. Then keep
  // or stop the session here, push it with a hand-off, and open that
  // machine at /continue through the launcher, with the addresses the
  // sync repo has for it.
  async function continueOn() {
    const framed = typeof moEmbed === "object" && moEmbed && moEmbed.embedded;
    step("Looking for machines…");
    const fromLauncher = framed
      ? moEmbed.ask("mo-machine-list", 1500).then((a) => (a && Array.isArray(a.machines) ? a.machines : []))
      : Promise.resolve((() => {
        let raw = null;
        try { raw = localStorage.getItem("mo.hub"); } catch {}
        return appMachines(raw, view.machine);
      })());
    const fromRepo = call("GET", "/api/sync/machines").then((d) => d.machines || []).catch(() => []);
    const [launcher, registry] = await Promise.all([fromLauncher, fromRepo]);
    const machines = mergeMachines({ launcher, registry, self: view.machine });
    step("");
    if (!machines.length) {
      await showDialog({
        title: "No other machines yet",
        text: "No other machine has synced yet, and this app doesn't know one. Open mo web on the other machine once (with sync set up there), or add it from Machines (the chip at the top of the page).",
        actions: [{ label: "OK" }],
      });
      return;
    }
    const target = await showDialog({
      title: "Continue on…",
      text: "The session is synced, then opens on the machine you pick.",
      actions: [...machines.map((m) => ({ label: m.name, value: m.id })), { label: "Cancel" }],
    });
    if (!target) return;
    const chosen = machines.find((m) => m.id === target);
    const how = await showDialog({
      title: `Continue on ${chosen.name}?`,
      text: "Running it on both machines makes two copies that drift apart. Keep it running here only to look at it there.",
      actions: [{ label: "Cancel" }, { label: "Keep it running here", value: "keep" }, { label: "Stop it here and continue", value: "stop" }],
    });
    if (!how) return;
    const id = windowID;
    error = "";
    info = "";
    step("Syncing…");
    let next;
    try {
      next = (await call("POST", base() + "/continue", { machine: target })).next;
    } catch (err) {
      step("");
      error = err.message;
      render();
      return;
    }
    if (how === "stop") {
      step("Stopping it here…");
      const res = await fetch(`/api/sessions/${encodeURIComponent(id)}`, { method: "DELETE" }).catch(() => null);
      if (!res || !res.ok) error = "It's synced, but stopping it here didn't work: stop it yourself.";
    }
    step(`Opening ${chosen.name}…`);
    if (framed) {
      moEmbed.post({ type: "mo-open", machine: target, next, addrs: chosen.addrs });
      // An installed app whose launcher predates "Continue on" ignores that:
      // the hand-off is pushed anyway, and the other machine's dashboard
      // offers it.
      setTimeout(() => {
        step("");
        info = `Handed off to ${chosen.name}. If it didn't open, reload this app (its launcher is older than this page), or open ${chosen.name}: its dashboard offers the session.`;
        render();
      }, 4000);
      return;
    }
    const q = new URLSearchParams({ machine: target, next });
    for (const a of chosen.addrs) q.append("addr", a);
    location.href = `/hub?${q}`;
  }

  setInterval(() => refresh(false), SYNC_POLL_MS);
  document.addEventListener("visibilitychange", () => { if (document.visibilityState === "visible") refresh(false); });

  return {
    setWindow(id) {
      if (id === windowID) return;
      windowID = id;
      gen++;
      view = null;
      error = "";
      lastFetch = 0;
      render();
      refresh(true);
    },
    setAvailable(on) {
      if (on === available) return;
      available = on;
      if (on) announceHere();
      render();
      if (on) refresh(false);
    },
  };
}

// announceHere tells this machine the address the page was loaded from (once
// per page): its record in the sync repo carries it, so other machines can
// offer "Continue on" this one (a sign-in proxy's public URL included).
let announced = false;
function announceHere() {
  if (announced || typeof location !== "object") return;
  announced = true;
  fetch("/api/sync/here", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ origin: location.origin }) }).catch(() => {});
}

if (typeof module === "object" && module.exports) {
  module.exports = { syncRail, syncHeadline, syncOthers, syncAge, appMachines, machineLabel, pendingHandoffs, mergeMachines, syncCell, checkoutSync, elsewhereRows, overviewGroups, waitingCount };
}
