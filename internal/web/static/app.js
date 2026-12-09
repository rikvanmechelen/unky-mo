// Plain polling + DOM updates. No build step, no framework — matches the
// convention in chat.js. STATUS, el, statusSquare and renderUsage live in
// common.js, shared with the chat view.

const BUCKET = {
  in_progress: { label: "In Progress", sq: "#00B140", ring: 0 },
  blocked:     { label: "Blocked",     sq: "var(--red)",   ring: 0 },
  review:      { label: "Review",      sq: "var(--blue)",  ring: 0 },
  todo:        { label: "To Do",       sq: "var(--paper)", ring: 1 },
};

const PRIORITY_LABEL = { 0: "—", 1: "Lowest", 2: "Low", 3: "Medium", 4: "High", 5: "Highest" };

async function fetchJSON(path) {
  const res = await fetch(path);
  if (!res.ok) throw new Error(`${path}: ${res.status}`);
  return res.json();
}

// ── Session actions (dialogs + stop live in actions.js) ───────
let AGENTS = [];

// branchURL opens the reviewer view for a project's branch, or with pr for
// a pull request.
function branchURL(projectName, branch, pr) {
  const q = new URLSearchParams({ project: projectName });
  if (pr) q.set("pr", String(pr)); else q.set("branch", branch);
  return `/branch?${q}`;
}

function agentPicker() {
  if (AGENTS.length < 2) return null;
  const select = el("select", { class: "agent-select", "aria-label": "Agent" });
  for (const a of AGENTS) {
    const opt = el("option", { value: a.key, text: a.name });
    if (a.default) opt.selected = true;
    select.appendChild(opt);
  }
  return select;
}

async function postJSON(path, body) {
  const res = await fetch(path, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
  return { res, data: await res.json().catch(() => ({})) };
}

function showError(title, data, res) {
  return showDialog({ title, text: data.error || `request failed (${res.status})`, actions: [{ label: "OK" }] });
}

// removeWorktree is the TUI's `x` on a worktree: stop its sessions, remove
// the worktree (git worktree remove --force), optionally delete the branch.
async function removeWorktree(projectName, c, reload) {
  const live = c.live.length;
  const choice = await showDialog({
    title: `Remove worktree ${c.branch}?`,
    text: `This deletes ${c.path}, including any uncommitted changes in it.` +
      (live ? ` It first stops the ${live} session${live > 1 ? "s" : ""} running there.` : ""),
    actions: [
      { label: "Cancel" },
      { label: "Remove worktree", value: "worktree", danger: true },
      { label: "Remove worktree + branch", value: "both", danger: true },
    ],
  });
  if (!choice) return;
  const { res, data } = await postJSON(`/api/projects/${encodeURIComponent(projectName)}/cleanup`,
    { branch: c.branch, delete_branch: choice === "both", stop_sessions: true });
  if (!res.ok) await showError("Couldn't remove worktree", data, res);
  reload();
}

async function deleteBranch(projectName, branch, reload) {
  const ok = await showDialog({
    title: `Delete branch ${branch}?`,
    text: "Runs git branch -D: the branch is deleted even if it isn't merged.",
    actions: [{ label: "Cancel" }, { label: "Delete branch", value: true, danger: true }],
  });
  if (!ok) return;
  const { res, data } = await postJSON(`/api/projects/${encodeURIComponent(projectName)}/cleanup`,
    { branch, delete_branch: true });
  if (!res.ok) await showError("Couldn't delete branch", data, res);
  reload();
}

// moveSession is the TUI's `w` on a session row: new branch + worktree off
// the checkout's HEAD, the session's transcript moved there (a running
// session is stopped first). Like the TUI it doesn't relaunch — but offers to
// resume right away.
async function moveSession(projectName, branch, sessionID, isLive, reload) {
  const newBranch = await promptDialog({
    title: "Move session to a new worktree",
    text: `Creates a new branch and worktree from ${branch}'s HEAD and moves the session there.` +
      (isLive ? " The running session is stopped first." : ""),
    placeholder: "New branch name",
    confirmLabel: "Move",
  });
  if (!newBranch) return;
  const body = { branch, session_id: sessionID, new_branch: newBranch };
  for (;;) {
    const { res, data } = await postJSON(`/api/projects/${encodeURIComponent(projectName)}/lift`, body);
    if (res.status === 409 && data.dirty) {
      const dirty = await showDialog({
        title: "Uncommitted changes",
        text: `${branch} has uncommitted changes.`,
        actions: [
          { label: "Cancel" },
          { label: "Leave them here", value: "leave" },
          { label: "Bring them along", value: "stash" },
        ],
      });
      if (!dirty) return;
      body.dirty = dirty;
      continue;
    }
    if (!res.ok) { await showError("Couldn't move session", data, res); return; }
    reload();
    const resume = await showDialog({
      title: `Moved to ${newBranch}`,
      text: data.stash_pop_error ? `Bringing the changes along hit a problem: ${data.stash_pop_error}` : "",
      actions: [{ label: "Later" }, { label: "Resume now", value: true }],
    });
    if (resume) startSession(projectName, { branch: newBranch, resume_id: sessionID });
    return;
  }
}

function relativeTime(iso) {
  const t = Date.parse(iso);
  if (!t || t < 0) return "";
  const mins = Math.round((Date.now() - t) / 60000);
  if (mins < 1) return "just now";
  if (mins < 60) return `${mins}m ago`;
  const hours = Math.round(mins / 60);
  if (hours < 48) return `${hours}h ago`;
  return `${Math.round(hours / 24)}d ago`;
}

// ── Sessions ──────────────────────────────────────────────────
function sessionNote(p) {
  if (p.team_role === "lead") return `Team lead (${p.team_name})`;
  if (p.team_role === "teammate") return `Teammate (${p.team_name})`;
  if (p.index > 0) return "Concurrent sibling";
  if (p.section === "external") return "External session";
  return "";
}

// newSessionButton starts another session in a row's checkout, like that
// checkout's "New session" on the project page (a busy window gets the same
// switch / replace / run alongside menu). The server works out the project
// and branch from the window (handleWindowLaunch). External sessions belong
// to no project.
function newSessionButton(p) {
  if (p.section === "external" || !p.window_id) return [];
  const where = p.branch ? `${p.window_name} (${p.branch})` : p.window_name;
  const btn = el("button", { class: "link-btn", type: "button", text: "New session", title: `Start another session where ${where} runs` });
  btn.addEventListener("click", () => startSession("", {}, btn, { windowID: p.window_id }));
  return [btn];
}

// syncView is the last GET /api/sync answer (pollSync): the Sessions
// table's sync column and the hand-off banner. lastProjects lets a new sync
// answer redraw the table without waiting for the next state poll.
let syncView = null;
let lastProjects = null;

// syncCellFor draws the sync column's cell for a live session.
function syncCellFor(p) {
  const configured = !!(syncView && syncView.configured);
  const entry = configured && p.session_id ? (syncView.entries || []).find((e) => e.sessionId === p.session_id) : null;
  const cell = p.session_id && p.window_id ? syncCell(entry || null, configured, Date.now()) : null;
  if (!cell) return el("span", { class: "session-row__sync" });
  const b = el("button", { class: `session-sync is-${cell.state}`, type: "button", title: cell.title, "aria-label": `Sync: ${cell.title}` }, [
    syncIcon(),
    el("span", { class: "session-sync__age", text: cell.label }),
  ]);
  b.addEventListener("click", async () => {
    if (cell.action === "details") {
      const again = await showDialog({
        title: cell.state === "behind" ? "A newer copy is in the sync repo" : "Synced",
        text: cell.title,
        actions: [{ label: "Close" }, ...(cell.state === "behind" ? [] : [{ label: "Sync again", value: true }])],
      });
      if (!again) return;
    }
    b.disabled = true;
    const { res, data } = await postJSON(`/api/sessions/${encodeURIComponent(p.window_id)}/sync`, {});
    if (!res.ok) showError("Couldn't sync", data, res);
    await pollSync();
  });
  return el("span", { class: "session-row__sync" }, [b]);
}

function renderSessions(projects) {
  lastProjects = projects;
  const body = document.getElementById("sessions-body");
  const count = document.getElementById("sessions-count");
  body.innerHTML = "";

  const rows = (projects || []).filter((p) => p.session_id || p.status !== "none");
  count.textContent = String(rows.length);

  for (const p of rows) {
    const meta = STATUS[p.status] || STATUS.none;
    const row = el("div", { class: "session-row" }, [
      el("span", { class: "status-chip" }, [
        statusSquare(meta.sq, meta.ring),
        document.createTextNode(meta.label),
      ]),
      el("span", { class: "session-row__project", text: p.name }),
      el("span", { class: "session-row__window", text: p.window_name || "" }),
      el("span", { class: "session-row__branch", text: p.branch || "" }),
      syncCellFor(p),
      el("span", { class: "session-row__note", text: sessionNote(p) }),
      el("span", { class: "session-row__action" }, p.window_id
        ? [
            el("a", { href: chatURL(p.window_id), text: "Open chat" }),
            ...newSessionButton(p),
            ...(p.session_id ? [el("button", {
              class: "link-btn link-btn--danger",
              type: "button",
              text: "Stop",
              onClick: async () => { if (await stopSession(p.window_id, p.window_name)) pollState(); },
            })] : []),
          ]
        : []),
    ]);
    if (meta.rowBg) row.style.background = meta.rowBg;
    body.appendChild(row);
  }
}

// ── Projects ──────────────────────────────────────────────────
// renderCheckouts lists each checkout (main + worktrees) with the sessions
// live there and recent ones to resume — the TUI's project detail rows.
// syncMark is a session row's sync icon, in its state's colour.
function syncMark(state) {
  if (!state) return null;
  const titles = { current: "Synced", ahead: "Changed since it was synced", behind: "A newer copy is in the sync repo" };
  return el("span", { class: `session-sync is-${state} checkout-session__sync`, title: titles[state] || "Synced" }, [syncIcon()]);
}

function renderCheckouts(projectName, checkouts, reload) {
  const list = el("div", { class: "checkout-list" });
  for (const c of checkouts || []) {
    const cs = checkoutSync(syncView, projectName, {
      branch: c.branch, isMain: c.is_main,
      listed: [...c.live.map((l) => l.session_id), ...c.recent.map((r) => r.session_id)],
    }, Date.now());
    const titleWithMark = (id, text, extra) => el("span", { class: "checkout-session__title", ...extra }, [
      ...(cs.marks[id] ? [syncMark(cs.marks[id])] : []),
      document.createTextNode(text),
    ]);
    const picker = agentPicker();
    const tag = c.is_main
      ? el("span", { class: "branch-tag branch-tag--main", text: "Main checkout" })
      : el("span", { class: "branch-tag branch-tag--worktree", text: "Worktree" });
    const newBtn = el("button", { class: "btn btn--primary btn--small", type: "button", text: "New session" });
    newBtn.addEventListener("click", () =>
      startSession(projectName, { branch: c.branch, agent: picker ? picker.value : "" }, newBtn));

    const rows = [];
    for (const l of c.live) {
      rows.push(el("div", { class: "checkout-session" }, [
        titleWithMark(l.session_id, l.window_name),
        el("span", { class: "checkout-session__meta", text: (STATUS[l.status] || STATUS.none).label }),
        el("span", { class: "checkout-session__actions" }, [
          el("a", { href: chatURL(l.window_id), text: "Open chat" }),
          el("button", {
            class: "link-btn", type: "button", text: "Move…",
            onClick: () => moveSession(projectName, c.branch, l.session_id, true, reload),
          }),
          el("button", {
            class: "link-btn link-btn--danger", type: "button", text: "Stop",
            onClick: async () => { if (await stopSession(l.window_id, l.window_name)) reload(); },
          }),
        ]),
      ]));
    }
    for (const r of c.recent) {
      if (r.live && r.window_id) continue; // already listed as live above
      const resumeBtn = el("button", { class: "link-btn", type: "button", text: r.live ? "Running elsewhere" : "Resume" });
      if (r.live) resumeBtn.disabled = true;
      resumeBtn.addEventListener("click", () =>
        startSession(projectName, { branch: c.branch, resume_id: r.session_id, agent: picker ? picker.value : "" }, resumeBtn));
      rows.push(el("div", { class: "checkout-session is-recent" }, [
        titleWithMark(r.session_id, r.title, { title: r.summary || "" }),
        el("span", { class: "checkout-session__meta", text: relativeTime(r.last_active) }),
        el("span", { class: "checkout-session__actions" }, [
          ...(r.live ? [] : [el("button", {
            class: "link-btn", type: "button", text: "Move…",
            onClick: () => moveSession(projectName, c.branch, r.session_id, false, reload),
          })]),
          resumeBtn,
        ]),
      ]));
    }
    // The checkout's other synced sessions: older than the recent list, or
    // pulled from another machine and not resumed yet.
    for (const x of cs.extra) {
      const action = x.action === "pull"
        ? el("button", { class: "link-btn", type: "button", text: "Pull", title: "Get the newer copy from the sync repo" })
        : x.action === "resume" ? el("button", { class: "link-btn", type: "button", text: "Resume" }) : null;
      if (action && x.action === "pull") {
        action.addEventListener("click", async () => {
          action.disabled = true;
          const { res, data } = await postJSON("/api/sync/pull", { name: x.name, sessionId: x.sessionId });
          if (!res.ok) showError("Couldn't pull", data, res);
          await pollSync();
          reload();
        });
      }
      if (action && x.action === "resume") {
        action.addEventListener("click", () =>
          startSession(projectName, { branch: c.branch, resume_id: x.sessionId, agent: picker ? picker.value : "" }, action));
      }
      rows.push(el("div", { class: "checkout-session is-recent is-synced" }, [
        el("span", { class: "checkout-session__title" }, [syncMark(x.state), document.createTextNode(x.title)]),
        el("span", { class: "checkout-session__meta", text: x.meta }),
        el("span", { class: "checkout-session__actions" }, action ? [action] : []),
      ]));
    }
    if (rows.length === 0) rows.push(el("div", { class: "empty-note", text: "No sessions yet." }));

    list.appendChild(el("div", { class: "checkout" }, [
      el("div", { class: "checkout__head" }, [
        el("span", { class: "branch-row__name", text: c.branch }),
        tag,
        el("span", { class: "checkout__spacer" }),
        el("a", { class: "link-btn", href: branchURL(projectName, c.branch), text: "Overview", title: "The shape of this branch's change" }),
        ...(c.is_main ? [] : [el("button", {
          class: "link-btn link-btn--danger", type: "button", text: "Remove…",
          onClick: () => removeWorktree(projectName, c, reload),
        })]),
        ...(picker ? [picker] : []),
        newBtn,
      ]),
      ...rows,
    ]));
  }
  return list;
}

// renderOtherBranches lists local branches with no checkout — start a
// session in a new worktree for one, or delete it (the TUI's plain branch
// rows, with their [merged]/[gone] tags).
function renderOtherBranches(projectName, branches, reload) {
  const rest = (branches || []).filter((b) => !b.IsMain && !b.WorktreePath);
  if (rest.length === 0) return el("div", { class: "empty-note", text: "No other branches." });
  return el("div", { class: "branch-list" }, rest.map((b) => {
    const startBtn = el("button", { class: "link-btn", type: "button", text: "Start in worktree" });
    startBtn.addEventListener("click", () => startSession(projectName, { branch: b.Name }, startBtn));
    return el("div", { class: "branch-row" }, [
      el("span", { class: "branch-row__name", text: b.Name }),
      ...(b.Merged ? [el("span", { class: "branch-tag", text: "merged" })] : []),
      ...(b.RemoteGone ? [el("span", { class: "branch-tag", text: "gone" })] : []),
      el("span", { class: "checkout__spacer" }),
      el("span", { class: "checkout-session__actions" }, [
        el("a", { class: "link-btn", href: branchURL(projectName, b.Name), text: "Overview" }),
        startBtn,
        el("button", {
          class: "link-btn link-btn--danger", type: "button", text: "Delete",
          onClick: () => deleteBranch(projectName, b.Name, reload),
        }),
      ]),
    ]);
  }));
}

// renderWorktreeStarter: branches that aren't checked out anywhere, plus a
// free-text new branch — both create a worktree and launch in it (the TUI's
// `w` / `W`).
function renderWorktreeStarter(projectName, branches) {
  const input = el("input", { class: "text-input", type: "text", placeholder: "Branch name", list: `branches-${projectName}` });
  const datalist = el("datalist", { id: `branches-${projectName}` },
    (branches || []).filter((b) => !b.IsMain && !b.WorktreePath).map((b) => el("option", { value: b.Name })));
  const picker = agentPicker();
  const btn = el("button", { class: "btn btn--small", type: "submit", text: "Create worktree & start" });
  const form = el("form", { class: "worktree-form" }, [input, datalist, ...(picker ? [picker] : []), btn]);
  form.addEventListener("submit", (e) => {
    e.preventDefault();
    const branch = input.value.trim();
    if (branch) startSession(projectName, { branch, agent: picker ? picker.value : "" }, btn);
  });
  return form;
}

function renderPRs(projectName, prs) {
  const list = el("div", { class: "pr-list" });
  if (!prs || prs.length === 0) {
    list.appendChild(el("div", { class: "pr-row" }, [
      el("span", { class: "pr-row__num", text: "—" }),
      el("span", { class: "pr-row__title", text: "No open pull requests" }),
      el("span", { class: "pr-row__state" }),
    ]));
    return list;
  }
  for (const pr of prs) {
    const state = (pr.state || "").toUpperCase();
    const stateEl = el("span", { class: "pr-row__state", text: pr.state });
    stateEl.style.color = state === "OPEN" ? "var(--ink)" : "var(--ink-3)";
    list.appendChild(el("div", { class: "pr-row" }, [
      el("span", { class: "pr-row__num", text: `#${pr.number}` }),
      el("span", { class: "pr-row__title", text: pr.title }),
      stateEl,
      el("a", { class: "link-btn pr-row__review", href: branchURL(projectName, pr.headRefName, pr.number), text: "Review", title: `Overview of #${pr.number} (${pr.headRefName})` }),
    ]));
  }
  return list;
}

function renderProjects(projects) {
  const container = document.getElementById("projects-list");
  const count = document.getElementById("projects-count");
  container.innerHTML = "";
  count.textContent = String((projects || []).length);

  for (const p of projects || []) {
    const name = p.Name || p.name;
    const detail = el("div", { class: "project__detail-loading", text: "" });
    detail.style.display = "none";
    let loaded = false;

    const loadDetail = async () => {
      const enc = encodeURIComponent(name);
      // Like the TUI's project detail: sessions synced from another machine
      // with a checkout here but no copy yet are pulled first (never over a
      // copy), and the sync state is read fresh.
      await postJSON("/api/sync/fill", { project: name }).catch(() => {});
      await pollSync();
      const [checkouts, branches, prs] = await Promise.all([
        fetchJSON(`/api/projects/${enc}/sessions`).catch(() => []),
        fetchJSON(`/api/projects/${enc}/worktrees`).catch(() => []),
        fetchJSON(`/api/projects/${enc}/prs`).catch(() => []),
      ]);
      detail.textContent = "";
      detail.className = "project__detail";
      detail.appendChild(el("div", { class: "project__block" }, [
        el("div", { class: "project__sub-heading", text: "Sessions" }),
        renderCheckouts(name, checkouts, loadDetail),
      ]));
      const away = elsewhereRows(syncView, name, Date.now());
      if (away.length) {
        detail.appendChild(el("div", { class: "project__block" }, [
          el("div", { class: "project__sub-heading", text: "From other machines" }),
          el("div", { class: "checkout-list" }, away.map((x) => {
            const open = el("button", { class: "btn btn--primary btn--small", type: "button", text: "Pull & open", title: `Make a worktree for ${x.branch}, pull the session into it and resume it` });
            open.addEventListener("click", () => startSession(null, { name: x.name, sessionId: x.sessionId }, open, { url: "/api/sync/continue" }));
            return el("div", { class: "checkout-session is-synced" }, [
              el("span", { class: "checkout-session__title" }, [syncMark("behind"), document.createTextNode(`${x.branch} · ${x.title}`)]),
              el("span", { class: "checkout-session__meta", text: x.meta }),
              el("span", { class: "checkout-session__actions" }, [open]),
            ]);
          })),
        ]));
      }
      detail.appendChild(el("div", { class: "project__block" }, [
        el("div", { class: "project__sub-heading", text: "New worktree" }),
        renderWorktreeStarter(name, branches),
      ]));
      detail.appendChild(el("div", { class: "project__block" }, [
        el("div", { class: "project__sub-heading", text: "Other branches" }),
        renderOtherBranches(name, branches, loadDetail),
      ]));
      detail.appendChild(el("div", { class: "project__block" }, [
        el("div", { class: "project__sub-heading", text: "Open pull requests" }),
        renderPRs(name, prs),
      ]));
    };

    const action = el("span", { class: "project__action", text: "Details" });
    const toggle = el("button", {
      class: "project__toggle",
      onClick: async () => {
        const open = detail.style.display !== "none";
        if (open) {
          detail.style.display = "none";
          action.textContent = "Details";
          return;
        }
        detail.style.display = "flex";
        action.textContent = "Close";
        if (loaded) return;
        loaded = true;
        detail.textContent = "Loading…";
        detail.className = "project__detail-loading";
        await loadDetail();
      },
    }, [
      el("span", { class: "project__name", text: name }),
      action,
    ]);

    container.appendChild(el("div", { class: "project" }, [toggle, detail]));
  }
}

// ── Tickets ───────────────────────────────────────────────────
function renderTickets(tickets) {
  const body = document.getElementById("tickets-body");
  const count = document.getElementById("tickets-count");
  body.innerHTML = "";
  count.textContent = String((tickets || []).length);

  for (const t of tickets || []) {
    const bucketMeta = BUCKET[t.Bucket];
    const bucketLabel = bucketMeta ? bucketMeta.label : `[${t.RawStatus || t.Bucket}]`;
    const sq = statusSquare(bucketMeta ? bucketMeta.sq : "var(--paper)", bucketMeta ? bucketMeta.ring : 1);
    const bucketEl = el("span", { class: "ticket-row__bucket" }, [sq, document.createTextNode(bucketLabel)]);
    if (!bucketMeta) bucketEl.style.color = "var(--red)";

    const priority = el("span", {
      class: "ticket-row__priority",
      text: PRIORITY_LABEL[t.Priority] || String(t.Priority),
    });
    priority.style.fontWeight = t.Priority >= 4 ? "700" : "400";

    body.appendChild(el("div", { class: "ticket-row" }, [
      el("span", { class: "ticket-row__id", text: t.ID }),
      el("span", { class: "ticket-row__title", text: t.Title }),
      bucketEl,
      priority,
    ]));
  }
}

// ── Sync: sessions another machine handed to this one ──────────────────
// The banner above Sessions (docs/plans/web-sync.md step 4): each one with
// Continue (the /continue page) and Dismiss (on this device only).
const HANDOFFS_DISMISSED = "mo.handoffs.dismissed";
let syncFetchedAt = 0;

function dismissedHandoffs() {
  try {
    const v = JSON.parse(localStorage.getItem(HANDOFFS_DISMISSED) || "[]");
    return Array.isArray(v) ? v : [];
  } catch {
    return [];
  }
}

async function pollSync() {
  if (document.visibilityState !== "visible") return;
  announceHere();
  // The remote too every two minutes (the server allows one a minute).
  const fetchRemote = Date.now() - syncFetchedAt >= 120000;
  if (fetchRemote) syncFetchedAt = Date.now();
  let view = null;
  try {
    view = await fetchJSON("/api/sync" + (fetchRemote ? "?fetch=1" : ""));
  } catch {
    view = null; // sync not set up, or this server has no sync: no banner
  }
  syncView = view;
  if (lastProjects) renderSessions(lastProjects);
  const btn = document.getElementById("sync-overview-btn");
  const badge = document.getElementById("sync-badge");
  btn.hidden = !view; // this server has no sync at all
  const n = waitingCount(view);
  badge.hidden = n === 0;
  badge.textContent = String(n);
  if (overviewDialog && overviewDialog.open) renderOverview();
  renderHandoffs(view);
}

function renderHandoffs(view) {
  const box = document.getElementById("handoffs");
  let raw = null;
  try { raw = localStorage.getItem("mo.hub"); } catch {}
  const names = Object.fromEntries(appMachines(raw, "").map((m) => [m.id, m.name]));
  const pending = pendingHandoffs(view, dismissedHandoffs());
  box.hidden = pending.length === 0;
  box.replaceChildren(...pending.map((h) => {
    const dismiss = el("button", { class: "link-btn", type: "button", text: "Dismiss", title: "Hide it on this device (it stays in the sync repo)" });
    dismiss.addEventListener("click", () => {
      try { localStorage.setItem(HANDOFFS_DISMISSED, JSON.stringify([...dismissedHandoffs(), h.key].slice(-50))); } catch {}
      renderHandoffs(view);
    });
    return el("div", { class: "handoff" }, [
      el("div", { class: "handoff__text" }, [
        el("div", {}, [
          el("span", { text: `${machineLabel(h, names)} handed you ` }),
          el("span", { class: "handoff__title", text: h.title || "a session" }),
        ]),
        el("div", { class: "handoff__meta", text: `${h.branch ? `${h.project} · ${h.branch}` : h.project} · ${syncAge(h.handoffAt, Date.now())}` }),
      ]),
      el("a", { class: "btn btn--primary btn--small", href: h.href, text: "Continue" }),
      dismiss,
    ]);
  }));
}

// ── The "Synced sessions" overview (docs/plans/web-sync.md step 7) ─────
let overviewDialog = null;

function openOverview() {
  if (!overviewDialog) {
    overviewDialog = el("dialog", { class: "dialog sync-overview", "aria-label": "Synced sessions" });
    overviewDialog.addEventListener("click", (e) => { if (e.target === overviewDialog) overviewDialog.close(); });
    document.body.appendChild(overviewDialog);
  }
  renderOverview();
  if (!overviewDialog.open) overviewDialog.showModal();
  syncFetchedAt = 0; // look in the sync repo now
  pollSync();
}

function renderOverview() {
  const d = overviewDialog;
  const close = el("button", { class: "link-btn", type: "button", text: "Close" });
  close.addEventListener("click", () => d.close());
  const check = el("button", { class: "link-btn", type: "button", text: "Check now", title: "Look in the sync repo for newer copies" });
  check.addEventListener("click", () => { syncFetchedAt = 0; pollSync(); });
  const parts = [el("div", { class: "sync-overview__head" }, [
    el("h2", { class: "dialog__title", text: "Synced sessions" }),
    el("span", { class: "sync-overview__checked", text: syncView && syncView.checkedAt ? `checked ${syncAge(syncView.checkedAt, Date.now())}` : "" }),
    check, close,
  ])];
  if (!syncView || !syncView.configured) {
    parts.push(el("p", { class: "dialog__text", text: "Sync isn't set up on this machine. In a terminal: mo sync init <private repo URL> (once per machine), and mo sync init-key once on one machine, then copy the key to the others (mo sync show-key)." }));
    d.replaceChildren(...parts);
    return;
  }
  const g = overviewGroups(syncView, Date.now());
  const group = (title, rows, empty) => {
    parts.push(el("h3", { class: "sync-overview__group", text: title }));
    if (!rows.length) {
      parts.push(el("p", { class: "sync-overview__empty", text: empty }));
      return;
    }
    for (const r of rows) parts.push(overviewRow(r));
  };
  group("Waiting for you", g.waiting, "Nothing newer elsewhere.");
  group("Not synced since they changed", g.changed, "Nothing changed since its last sync.");
  group("Up to date", g.current, "Nothing synced yet.");
  d.replaceChildren(...parts);
}

function overviewRow(r) {
  let action;
  const labels = { push: "Sync", pull: "Pull", open: "Pull & open", resume: "Resume" };
  if (r.action === "chat") {
    action = el("a", { class: "btn btn--small", href: chatURL(r.windowId), text: "Open chat" });
  } else {
    action = el("button", { class: `btn btn--small${r.action === "open" ? " btn--primary" : ""}`, type: "button", text: labels[r.action] });
    action.addEventListener("click", async () => {
      if (r.action === "open" || r.action === "resume") {
        return startSession(null, { name: r.name, sessionId: r.sessionId }, action, { url: "/api/sync/continue" });
      }
      action.disabled = true;
      const { res, data } = r.action === "push"
        ? await postJSON(`/api/sessions/${encodeURIComponent(r.windowId)}/sync`, {})
        : await postJSON("/api/sync/pull", { name: r.name, sessionId: r.sessionId });
      if (!res.ok) showError(r.action === "push" ? "Couldn't sync" : "Couldn't pull", data, res);
      await pollSync();
    });
  }
  // Remove from sync: the server asks first (409 + the one choice).
  const remove = el("button", { class: "link-btn link-btn--danger sync-overview__remove", type: "button", text: "Remove", title: "Remove it from the sync repo, for every machine (the copy here stays)" });
  remove.addEventListener("click", async () => {
    const body = { name: r.name, sessionId: r.sessionId };
    let { res, data } = await postJSON("/api/sync/remove", body);
    if (res.status === 409 && data.choices) {
      const ok = await showDialog({ title: "Remove from sync?", text: data.error, actions: [{ label: "Cancel" }, { label: "Remove", value: true, danger: true }] });
      if (!ok) return;
      ({ res, data } = await postJSON("/api/sync/remove", { ...body, confirm: true }));
    }
    if (!res.ok) showError("Couldn't remove it", data, res);
    await pollSync();
  });
  return el("div", { class: `sync-overview__row is-${r.state}` }, [
    el("span", { class: `session-sync is-${r.state === "elsewhere" ? "behind" : r.state}` }, [syncIcon()]),
    el("span", { class: "sync-overview__text" }, [
      el("span", { class: "sync-overview__title", text: r.title }),
      el("span", { class: "sync-overview__meta", text: `${r.where} · ${r.meta}` }),
    ]),
    action,
    remove,
  ]);
}

document.getElementById("sync-overview-btn").addEventListener("click", openOverview);

async function pollState() {
  try {
    const state = await fetchJSON("/api/state");
    renderUsage(document.getElementById("usage"), state.usage);
    renderSessions(state.projects);
    setFavicon(state.projects);
  } catch (e) {
    console.error(e);
  }
}

async function pollProjects() {
  try {
    renderProjects(await fetchJSON("/api/projects"));
  } catch (e) {
    console.error(e);
  }
}

async function pollTickets() {
  try {
    const data = await fetchJSON("/api/tickets");
    renderTickets(data.tickets);
  } catch (e) {
    console.error(e);
  }
}

document.getElementById("subtitle").textContent = `mo web — ${location.host || "localhost"}`;

fetchJSON("/api/agents").then((a) => { AGENTS = a || []; }).catch(() => {}).finally(pollProjects);
pollState();
pollTickets();
every(2000, pollState, { hiddenMs: 10000 }); // the tab icon follows it
every(60000, pollProjects);
pollSync();
every(30000, pollSync);
every(60000, pollTickets);

// The home screen's terminals: the running mo TUI's own pane, then shells
// in the home directory, tied to no window (terminal.js, /api/home/terminals).
const homeTerm = createTerminalDrawer(document.getElementById("home-term"), {
  api: () => "/api/home/terminals",
  shells: false,
  heightKey: "mo.homeTermHeight",
  startTUI: "/api/home/tui",
});
homeTerm.setWindow("home");
homeTerm.setAvailable(true);
