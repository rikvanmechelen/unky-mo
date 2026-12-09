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
    render();
    try {
      await call(method, path, body);
    } catch (err) {
      error = err.message;
    } finally {
      busy = false;
    }
    await refresh(false);
  }

  function button(label, onClick, quiet) {
    const b = el("button", { class: "sync-panel__btn" + (quiet ? " is-quiet" : ""), type: "button", text: busy === label ? `${label}…` : label });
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
    if (error) parts.push(el("p", { class: "sync-panel__error", text: error }));
    root.replaceChildren(...parts);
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
      render();
      if (on) refresh(false);
    },
  };
}

if (typeof module === "object" && module.exports) {
  module.exports = { syncRail, syncHeadline, syncOthers, syncAge };
}
