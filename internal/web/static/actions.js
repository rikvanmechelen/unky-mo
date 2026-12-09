// Session actions shared by the dashboard (app.js) and the chat view
// (chat.js): the modal dialog, stopping a session, and starting or resuming
// one (startSession, with the busy-window menu). Self-contained — each
// page script keeps its own el() helper, so nothing here depends on one.

function dialogNode(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text) e.textContent = text;
  return e;
}

// showDialog resolves with the clicked action's value (undefined on
// cancel/esc). Actions: [{label, value?, danger?}] — an action without a
// value is a plain dismiss.
function showDialog({ title, text, actions }) {
  return new Promise((resolve) => {
    const dialog = dialogNode("dialog", "dialog");
    const done = (value) => { dialog.close(); dialog.remove(); resolve(value); };
    dialog.appendChild(dialogNode("div", "dialog__title", title));
    if (text) dialog.appendChild(dialogNode("div", "dialog__text", text));
    const row = dialogNode("div", "dialog__actions");
    for (const a of actions) {
      const btn = dialogNode("button", "btn" + (a.danger ? " btn--danger" : a.value ? " btn--primary" : ""), a.label);
      btn.type = "button";
      btn.addEventListener("click", () => done(a.value));
      row.appendChild(btn);
    }
    dialog.appendChild(row);
    dialog.addEventListener("cancel", () => { dialog.remove(); resolve(undefined); });
    document.body.appendChild(dialog);
    dialog.showModal();
  });
}

// stopSession confirms, then SIGINTs the session and closes its tmux window
// (DELETE /api/sessions/{windowID}). Resolves true when it was stopped.
async function stopSession(windowID, windowName) {
  const ok = await showDialog({
    title: "Stop session?",
    text: `This interrupts Claude in ${windowName || windowID} and closes its tmux window, like the TUI's kill.`,
    actions: [{ label: "Cancel" }, { label: "Stop session", value: true, danger: true }],
  });
  if (!ok) return false;
  const res = await fetch(`/api/sessions/${encodeURIComponent(windowID)}`, { method: "DELETE" });
  if (!res.ok) {
    const data = await res.json().catch(() => ({}));
    await showDialog({ title: "Couldn't stop session", text: data.error || `request failed (${res.status})`, actions: [{ label: "OK" }] });
    return false;
  }
  return true;
}

// promptDialog asks for one line of text. Resolves with the trimmed text, or
// undefined when cancelled or left empty.
function promptDialog({ title, text, placeholder, confirmLabel }) {
  return new Promise((resolve) => {
    const dialog = dialogNode("dialog", "dialog");
    const form = dialogNode("form", "dialog__form");
    const input = dialogNode("input", "text-input dialog__input");
    input.type = "text";
    input.placeholder = placeholder || "";
    input.autocomplete = "off";
    const done = (value) => { dialog.close(); dialog.remove(); resolve(value); };
    form.appendChild(dialogNode("div", "dialog__title", title));
    if (text) form.appendChild(dialogNode("div", "dialog__text", text));
    form.appendChild(input);
    const row = dialogNode("div", "dialog__actions");
    const cancel = dialogNode("button", "btn", "Cancel");
    cancel.type = "button";
    cancel.addEventListener("click", () => done(undefined));
    const ok = dialogNode("button", "btn btn--primary", confirmLabel || "OK");
    ok.type = "submit";
    row.append(cancel, ok);
    form.appendChild(row);
    form.addEventListener("submit", (e) => { e.preventDefault(); done(input.value.trim() || undefined); });
    dialog.appendChild(form);
    dialog.addEventListener("cancel", () => { dialog.remove(); resolve(undefined); });
    document.body.appendChild(dialog);
    dialog.showModal();
    input.focus();
  });
}

// restartMo does what ctrl+alt+r does in the TUI: restart the TUI, every
// sidebar and this web server, picking up a freshly-installed binary. The
// server is replaced too, so it waits for /api/boot to report a new id and
// then reloads the page (new static files; editor drafts live in
// localStorage, so nothing unsaved is lost).
async function restartMo() {
  const ok = await showDialog({
    title: "Restart mo?",
    text: "Restarts the TUI, all sidebars and the web server, like ctrl+alt+r. Run make install first to pick up changes.",
    actions: [{ label: "Cancel" }, { label: "Restart", value: true }],
  });
  if (!ok) return;

  const bootID = async () => {
    const res = await fetch("/api/boot", { cache: "no-store" });
    if (!res.ok) throw new Error(`status ${res.status}`);
    return (await res.json()).boot;
  };
  let before;
  try {
    before = await bootID();
  } catch (e) {
    await showDialog({ title: "Couldn't restart", text: `The web server didn't answer (${e.message}).`, actions: [{ label: "OK" }] });
    return;
  }
  const res = await fetch("/api/restart", { method: "POST" });
  if (!res.ok) {
    const data = await res.json().catch(() => ({}));
    await showDialog({ title: "Couldn't restart", text: data.error || `request failed (${res.status})`, actions: [{ label: "OK" }] });
    return;
  }

  // A modal that esc can't dismiss while the servers come back.
  const overlay = dialogNode("dialog", "dialog");
  overlay.appendChild(dialogNode("div", "dialog__title", "Restarting mo…"));
  const note = dialogNode("div", "dialog__text", "Waiting for the web server to come back.");
  overlay.appendChild(note);
  overlay.addEventListener("cancel", (e) => e.preventDefault());
  document.body.appendChild(overlay);
  overlay.showModal();

  const deadline = Date.now() + 30000;
  while (Date.now() < deadline) {
    await new Promise((r) => setTimeout(r, 500));
    try {
      if ((await bootID()) !== before) {
        location.reload();
        return;
      }
    } catch {
      // The old server is gone and the new one isn't listening yet.
    }
  }
  note.textContent = "The web server didn't come back within 30s. Check it with: tmux attach -t mo-web";
  const row = dialogNode("div", "dialog__actions");
  const close = dialogNode("button", "btn", "Close");
  close.type = "button";
  close.addEventListener("click", () => { overlay.close(); overlay.remove(); });
  row.appendChild(close);
  overlay.appendChild(row);
}

for (const btn of document.querySelectorAll("[data-restart-mo]")) {
  btn.addEventListener("click", () => restartMo());
}

// TRUST_STEPS are the per-platform steps for trusting mo web's local CA,
// as `mo web tls trust` prints them.
const TRUST_STEPS = {
  ios: {
    title: "iPhone / iPad",
    href: "/ca.crt",
    steps: [
      "Open this page in Safari and tap Download; allow the configuration profile.",
      "Settings → General → VPN & Device Management → the profile → Install.",
      "Settings → General → About → Certificate Trust Settings → turn on full trust for it. Without this step HTTPS still fails.",
      "Close this tab and open the page again.",
    ],
  },
  android: {
    title: "Android",
    href: "/ca.crt?as=file",
    steps: [
      "Tap Download (Android won't install a CA straight from the browser).",
      "Settings → Security & privacy → More security settings → Encryption & credentials → Install a certificate → CA certificate, and pick unky-mo-ca.crt. Search Settings for \"CA certificate\" if the path differs.",
      "Force stop Chrome (Settings → Apps → Chrome → Force stop) and reopen this page: until it restarts, Chrome keeps treating the site as untrusted. Firefox needs \"Use third party CA certificates\" in its secret settings.",
    ],
  },
};

// showTrustDialog offers the local CA for download (GET /ca.crt), with its
// fingerprint and the steps for this device's platform first.
async function showTrustDialog(info) {
  const ua = navigator.userAgent;
  const ios = /iPhone|iPad|iPod/.test(ua) || (/Macintosh/.test(ua) && navigator.maxTouchPoints > 1);
  const order = ios ? ["ios", "android"] : /Android/.test(ua) ? ["android", "ios"] : ["ios", "android"];

  const dialog = dialogNode("dialog", "dialog trust-dialog");
  const close = () => { dialog.close(); dialog.remove(); };
  dialog.appendChild(dialogNode("div", "dialog__title", "Trust on another device"));
  dialog.appendChild(dialogNode("div", "dialog__text",
    "Open this dashboard on the phone or tablet itself (the certificate warning you get until this is done is expected) and install mo web's local CA from here."));

  const fp = dialogNode("div", "trust-dialog__fp");
  fp.appendChild(dialogNode("div", "trust-dialog__label", `SHA-256 fingerprint of ${info.name}`));
  fp.appendChild(dialogNode("code", "trust-dialog__hash", info.fingerprint));
  fp.appendChild(dialogNode("div", "trust-dialog__note",
    "Check it against `mo web tls trust` on your machine, or in the certificate's details on the device: until the CA is trusted, this page's connection isn't verified."));
  dialog.appendChild(fp);

  order.forEach((key, i) => {
    const p = TRUST_STEPS[key];
    const block = dialogNode("details", "trust-dialog__platform");
    if (i === 0) block.open = true;
    block.appendChild(dialogNode("summary", "trust-dialog__summary", p.title));
    const ol = dialogNode("ol", "trust-dialog__steps");
    for (const step of p.steps) ol.appendChild(dialogNode("li", "", step));
    block.appendChild(ol);
    const dl = dialogNode("a", "btn btn--small btn--primary", `Download for ${p.title}`);
    dl.href = authURL(p.href); // a ticket inside the installed app's shell
    dl.setAttribute("download", "unky-mo-ca.crt");
    block.appendChild(dl);
    dialog.appendChild(block);
  });

  const row = dialogNode("div", "dialog__actions");
  const done = dialogNode("button", "btn", "Close");
  done.type = "button";
  done.addEventListener("click", close);
  row.appendChild(done);
  dialog.appendChild(row);
  dialog.addEventListener("cancel", () => dialog.remove());
  document.body.appendChild(dialog);
  dialog.showModal();
}

// The "Trust on another device" buttons only show when there's a local CA
// to hand out (not with TLS off or a cert from [web] cert_file).
(async () => {
  const btns = document.querySelectorAll("[data-trust-device]");
  if (!btns.length) return;
  let info;
  try {
    const res = await fetch("/api/tls");
    if (!res.ok) return;
    info = await res.json();
  } catch {
    return;
  }
  if (!info.ca) return;
  for (const btn of btns) {
    btn.hidden = false;
    btn.addEventListener("click", () => showTrustDialog(info));
  }
})();

// showDevicesDialog lists the browsers logged in to this machine with a
// device login (docs/plans/pwa.md step 3), each revocable, and logs this
// one out.
async function showDevicesDialog() {
  const dialog = dialogNode("dialog", "dialog devices-dialog");
  const close = () => { dialog.close(); dialog.remove(); };
  dialog.appendChild(dialogNode("div", "dialog__title", "Devices"));
  dialog.appendChild(dialogNode("div", "dialog__text",
    "Browsers logged in to this machine. Revoking one logs it out; it needs the password to come back."));
  const list = dialogNode("ul", "devices-dialog__list");
  dialog.appendChild(list);
  const error = dialogNode("div", "devices-dialog__error");
  dialog.appendChild(error);

  const ago = (iso) => {
    const d = new Date(iso);
    return isNaN(d) ? "" : d.toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });
  };
  async function load() {
    list.replaceChildren();
    error.textContent = "";
    const res = await fetch("/api/hub/devices", { cache: "no-store" });
    if (!res.ok) {
      error.textContent = `Couldn't load the devices (${res.status}).`;
      return;
    }
    const { devices } = await res.json();
    if (!devices.length) list.appendChild(dialogNode("li", "devices-dialog__empty", "No devices have logged in with the login form yet."));
    for (const d of devices) {
      const li = dialogNode("li", "devices-dialog__row");
      const text = dialogNode("div", "devices-dialog__text");
      text.appendChild(dialogNode("div", "devices-dialog__label", d.label + (d.current ? " (this device)" : "")));
      text.appendChild(dialogNode("div", "devices-dialog__meta", `last used ${ago(d.lastUsed)} · logged in ${ago(d.created)}`));
      const btn = dialogNode("button", "btn btn--small" + (d.current ? "" : " btn--danger"), d.current ? "Log out" : "Revoke");
      btn.type = "button";
      btn.addEventListener("click", async () => {
        btn.disabled = true;
        const r = d.current
          ? await fetch("/api/hub/logout", { method: "POST" })
          : await fetch(`/api/hub/devices/${encodeURIComponent(d.id)}`, { method: "DELETE" });
        if (d.current && r.ok) {
          location.href = "/hub?login=1";
          return;
        }
        if (!r.ok) error.textContent = `That didn't work (${r.status}).`;
        load();
      });
      li.append(text, btn);
      list.appendChild(li);
    }
  }

  const row = dialogNode("div", "dialog__actions");
  const done = dialogNode("button", "btn", "Close");
  done.type = "button";
  done.addEventListener("click", close);
  row.appendChild(done);
  dialog.appendChild(row);
  dialog.addEventListener("cancel", () => dialog.remove());
  document.body.appendChild(dialog);
  dialog.showModal();
  load().catch(() => { error.textContent = "Couldn't load the devices."; });
}

// The "Devices" buttons only show when this machine has a login, which is
// when devices can log in at all.
(async () => {
  const btns = document.querySelectorAll("[data-devices]");
  if (!btns.length) return;
  try {
    const res = await fetch("/api/hub/whoami", { cache: "no-store" });
    if (!res.ok) return;
  } catch {
    return;
  }
  for (const btn of btns) {
    btn.hidden = false;
    btn.addEventListener("click", () => showDevicesDialog());
  }
})();

function chatURL(windowID, starting) {
  return `/chat?window=${encodeURIComponent(windowID)}` + (starting ? "&new=1" : "");
}

// startSession posts a launch/resume and lands on the session's chat. A busy
// primary window comes back as 409 + choices — the TUI's switch / park+new /
// concurrent menu — which we show and re-post with the picked mode.
// opts.windowID starts next to that window's session instead (the server
// works out its project and checkout); opts.url posts elsewhere with the
// same answers (the /continue page's "Continue here").
async function startSession(projectName, body, button, opts = {}) {
  const label = button ? button.textContent : "";
  if (button) { button.disabled = true; button.textContent = "Starting…"; }
  const url = opts.url || (opts.windowID
    ? `/api/windows/${encodeURIComponent(opts.windowID)}/sessions`
    : `/api/projects/${encodeURIComponent(projectName)}/sessions`);
  try {
    for (;;) {
      const res = await fetch(url, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(body),
      });
      const data = await res.json().catch(() => ({}));
      if (res.ok) {
        location.href = chatURL(data.window_id, body.mode !== "switch");
        return;
      }
      if (res.status === 409 && data.choices) {
        const mode = await chooseMode(data);
        if (!mode) return;
        if (mode === "switch" && data.primary) {
          location.href = chatURL(data.primary.window_id, false);
          return;
        }
        if (mode === "open" && data.starting) {
          location.href = chatURL(data.starting.window_id, true);
          return;
        }
        body = { ...body, mode };
        continue;
      }
      await showDialog({ title: "Couldn't start session", text: data.error || `request failed (${res.status})`, actions: [{ label: "OK" }] });
      return;
    }
  } finally {
    if (button) { button.disabled = false; button.textContent = label; }
  }
}

function chooseMode(conflict) {
  const name = conflict.primary ? conflict.primary.window_name : "the primary window";
  const options = {
    open:    { label: "Open it", value: "open" },
    switch:  { label: "Switch to running session", value: "switch" },
    replace: { label: `Replace it (stops ${name})`, value: "replace", danger: true },
    sibling: { label: "Run alongside", value: "sibling" },
  };
  return showDialog({
    title: conflict.starting ? "A session is still starting here" : "A session is already running here",
    text: conflict.error,
    actions: [...conflict.choices.map((c) => options[c]).filter(Boolean), { label: "Cancel" }],
  });
}
