// The launcher (docs/plans/pwa.md): finds which of your machines answers
// on this network and opens it. It's the installed app's start page and,
// through the service worker, what any page shows when its address doesn't
// answer. Part of the offline core, so it uses nothing outside /hub.
// The logic is in hub-model.js.

(() => {
  let storage = null;
  try {
    storage = window.localStorage;
  } catch {
    storage = { getItem: () => null, setItem: () => {} };
  }
  let hub = loadHub(storage);
  const params = new URLSearchParams(location.search);
  const stay = params.has("stay");
  // The installed app shows another address in a frame, so it never leaves
  // its own origin (docs/plans/pwa.md step 4). ?embed=1 tries it in a tab.
  const standalone = window.matchMedia("(display-mode: standalone)").matches || navigator.standalone === true;
  const shell = standalone || params.has("embed");
  let target = safeNext(params.get("next")) || targetPath(location);
  // A notification delivered through the shell names its machine
  // (?machine=<id>&next=<page>, docs/plans/pwa.md step 6).
  const wanted = requestedMachine(params, hub);
  if (wanted) {
    target = wanted.next;
    hub = { ...addCandidates(hub, wanted.id, wanted.addrs), last: wanted.id };
  }
  const env = {
    fetch: (u, o) => fetch(u, o),
    setTimeout: (f, ms) => setTimeout(f, ms),
    clearTimeout: (t) => clearTimeout(t),
    timeoutMs: 2500,
    headStartMs: 600,
  };
  const found = {}; // machine id -> url that answered, null when none did
  const signins = new Set(); // addresses that answered with a sign-in (SIGNIN)
  let ownUp = false; // this address answered
  const probing = new Set();

  const $ = (id) => document.getElementById(id);
  const save = () => saveHub(storage, hub);
  // nameOf: what this device calls the machine (its alias, else its name).
  const nameOf = (id) => displayName(hub.machines[id], id);
  const setStatus = (text) => { $("hub-status").textContent = text; };

  function el(tag, cls, text) {
    const n = document.createElement(tag);
    if (cls) n.className = cls;
    if (text != null) n.textContent = text;
    return n;
  }

  // pageAt is the page to open on another address: the launcher itself
  // stands in for the page that was asked for.
  const pageAt = (url) => url + target;

  function note(text, action) {
    const box = $("hub-note");
    box.textContent = "";
    if (!text) return;
    const p = el("p", "hub__note", text);
    if (action) {
      const b = el("button", "btn btn--quiet", action.label);
      b.type = "button";
      b.addEventListener("click", action.run);
      p.append(b);
    }
    box.append(p);
  }

  function render() {
    const list = $("machines");
    list.textContent = "";
    const ids = Object.keys(hub.machines);
    if (!ids.length) {
      list.append(el("li", "machine__empty", "No machines yet. Open Unky Mo once from a machine's address, or add one below."));
      return;
    }
    ids.sort((a, b) => nameOf(a).localeCompare(nameOf(b)));
    for (const id of ids) {
      const m = hub.machines[id];
      const up = found[id];
      const best = up || (orderCandidates(m)[0] || {}).url || "";
      const li = el("li", "machine");
      const dot = el("span", "machine__dot" + (up ? " is-up" : probing.has(id) ? " is-probing" : ""));
      dot.setAttribute("aria-hidden", "true");
      const text = el("div", "machine__text");
      text.append(nameRow(id));
      const signinAt = !up && signinURL(id);
      const state = up ? best : probing.has(id) ? "looking…" : signinAt ? `needs a sign-in at ${signinAt}` : found[id] === null ? `not answering (${m.candidates.length} address${m.candidates.length === 1 ? "" : "es"} tried)` : best;
      text.append(el("div", "machine__addr", state));
      text.append(rowActions(id));
      const open = el("button", up || signinAt ? "btn" : "btn btn--quiet", up || signinAt ? "Open" : "Try");
      open.type = "button";
      open.disabled = !best;
      if (signinAt) {
        // Its sign-in can't happen in this app's frame (a third-party
        // cookie): open the machine here, leaving the app's own address
        // (the row also offers a tab).
        open.addEventListener("click", () => location.assign(signinAt + target));
        li.append(dot, text, open);
        list.append(li);
        continue;
      }
      // "Try" opens the best address directly, so a certificate this device
      // doesn't trust shows the browser's own error.
      open.addEventListener("click", () => (up ? openMachine(id, best) : (location.href = pageAt(best))));
      li.append(dot, text, open);
      list.append(li);
    }
  }

  // signinURL: the address of machine id that asked for a sign-in, if any.
  function signinURL(id) {
    return hub.machines[id].candidates.map((c) => c.url).find((u) => signins.has(u)) || null;
  }

  // search finds machine id for the list (and the start decision): its
  // dot shows "looking" meanwhile, and found[id] holds the answer.
  async function search(id) {
    probing.add(id);
    render();
    const url = await findMachine(id, hub.machines[id], env, signins);
    probing.delete(id);
    found[id] = url;
    if (url) hub = learnMachine(hub, { machine: id }, url, Date.now());
    save();
    render();
    return url;
  }

  // nameRow: the name this device uses, and the machine's badge.
  function nameRow(id) {
    const row = el("div", "machine__name");
    row.append(el("span", "machine__label", nameOf(id)));
    const badge = hubBadge(hub.machines[id]);
    if (badge) row.append(el("span", `machine-badge machine-badge--${badge.color}`, badge.text));
    return row;
  }

  // rowActions: the small links under a machine's address.
  function rowActions(id) {
    const row = el("div", "machine__actions");
    const rename = el("button", "machine__link", "Rename");
    rename.type = "button";
    rename.addEventListener("click", () => startRename(id, rename.closest(".machine")));
    const on = hub.start === id;
    const start = el("button", "machine__link" + (on ? " is-on" : ""), on ? "Opens on start" : "Open on start");
    start.type = "button";
    start.setAttribute("aria-pressed", String(on));
    start.title = on ? "The app opens this machine when it answers. Click to stop." : "Open this machine when the app starts, whenever it answers";
    start.addEventListener("click", () => {
      hub = setStart(hub, on ? null : id);
      save();
      render();
    });
    row.append(rename, start);
    const signinAt = signinURL(id);
    if (signinAt) {
      const tab = el("button", "machine__link", "Open in a tab");
      tab.type = "button";
      tab.addEventListener("click", () => openTab(signinAt + target));
      row.append(tab);
    }
    return row;
  }

  // startRename swaps the name for a field: Enter saves, Escape cancels, an
  // empty name goes back to the machine's own.
  function startRename(id, li) {
    const row = li.querySelector(".machine__name");
    const input = document.createElement("input");
    input.className = "machine__rename";
    input.maxLength = 40;
    input.value = hub.machines[id].alias || "";
    input.placeholder = hub.machines[id].name || id.slice(0, 8);
    input.setAttribute("aria-label", `Name for ${nameOf(id)} on this device`);
    let done = false;
    const finish = (keep) => {
      if (done) return;
      done = true;
      if (keep) {
        hub = renameMachine(hub, id, input.value);
        save();
      }
      render();
    };
    input.addEventListener("keydown", (e) => {
      if (e.key === "Enter") { e.preventDefault(); finish(true); }
      else if (e.key === "Escape") { e.preventDefault(); finish(false); }
    });
    input.addEventListener("blur", () => finish(true));
    row.replaceWith(input);
    input.focus();
    input.select();
  }

  async function learnAddrs(id) {
    try {
      const res = await fetch("/api/hub/addrs", { cache: "no-store" });
      if (!res.ok) return;
      const body = await res.json();
      hub = mergeAddrs(hub, id, body.addrs);
      save();
    } catch {
      // not logged in yet, or offline: the addresses come next time
    }
  }

  // installCore hands a newer core to the worker; it runs from the next
  // start. Reports whether it was installed. trusted is true only for the
  // app's own address, or after the person said to (see fromMachine).
  async function installCore(core, trusted) {
    if (!coreUpdate({ core, running: CORE_RELEASE, trusted })) return false;
    try {
      const put = await fetch("/__mo/install", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(core) });
      return put.ok;
    } catch {
      return false;
    }
  }

  async function fetchCore(base) {
    try {
      // Cookies for this address only (a sign-in proxy's session); another
      // machine's core is public.
      const res = await fetch(base + "/api/hub/core", { cache: "no-store", credentials: "same-origin" });
      return res.ok ? await res.json() : null;
    } catch {
      return null;
    }
  }

  // checkCore takes this address's launcher when it's newer, and notes the
  // manifest this address serves: the browser refreshes the installed
  // manifest (and worker) only from here.
  async function checkCore() {
    const core = await fetchCore("");
    if (!core) return false;
    try {
      storage.setItem("mo.hub.base", JSON.stringify({ manifest: core.manifest }));
    } catch {
      // the base warning then assumes the oldest manifest
    }
    if ("serviceWorker" in navigator) navigator.serviceWorker.getRegistration().then((r) => r && r.update()).catch(() => {});
    return installCore(core, true);
  }

  // fromMachine runs once another machine is embedded: offer its launcher
  // if newer, and say when its base is newer than this app's. The launcher
  // runs at this app's address, which holds every machine's token, so code
  // from another machine is never installed without the person saying so:
  // a machine that was taken over would otherwise take over the app.
  async function fromMachine(base, name) {
    const core = await fetchCore(base);
    if (!core) return;
    if (coreUpdate({ core, running: CORE_RELEASE, trusted: true })) {
      note(`${name} has a newer launcher. Install it only if you trust ${name}: it would run for every machine in this app.`, {
        label: "Install",
        run: async () => {
          if (await installCore(core, true)) note(`The launcher was updated from ${name}.`, { label: "Reload", run: () => location.reload() });
          else note(`The launcher from ${name} couldn't be installed.`);
        },
      });
    }
    let installed = null;
    try {
      const st = await (await fetch("/__mo/state")).json();
      let manifest = 1;
      try {
        manifest = JSON.parse(storage.getItem("mo.hub.base") || "{}").manifest || 1;
      } catch {
        manifest = 1;
      }
      installed = { sw: st.sw, manifest };
    } catch {
      return; // no worker: nothing installed to be old
    }
    let dismissed = null;
    try {
      dismissed = storage.getItem("mo.hub.baseDismissed");
    } catch {
      dismissed = null;
    }
    if (ownUp && core.sw > installed.sw && "serviceWorker" in navigator) {
      navigator.serviceWorker.getRegistration().then((r) => r && r.update()).catch(() => {});
    }
    const w = baseWarning({ installed, offered: { sw: core.sw, manifest: core.manifest }, ownAnswers: ownUp, dismissed });
    if (w) showBaseWarning(w.key, name, base);
  }

  function showBaseWarning(key, name, base) {
    const bar = $("hub-base");
    bar.textContent = "";
    bar.append(el("span", "", `This app's base is older than ${name}'s. Open it once from ${location.origin}, or reinstall it from ${base}.`));
    const b = el("button", "btn btn--quiet", "Dismiss");
    b.type = "button";
    b.addEventListener("click", () => {
      try {
        storage.setItem("mo.hub.baseDismissed", key);
      } catch {
        // shows again next start
      }
      bar.hidden = true;
    });
    bar.append(b);
    bar.hidden = false;
  }

  function go(url) {
    setStatus(`Opening ${url}…`);
    location.replace(url);
  }

  // openMachine opens the page on a machine found at url: in the shell's
  // frame, or directly.
  function openMachine(id, url, path = target) {
    if (shouldEmbed({ shell, url, own: location.origin })) return embedMachine(id, url, path);
    return go(url + path);
  }

  // ── The shell's frame ───────────────────────────────────────────────
  let frame = null;
  let frameOrigin = null;
  let frameMachine = null;
  let framePath = target;
  let relocating = false;

  function closeFrame() {
    if (frame) frame.remove();
    frame = null;
    frameOrigin = null;
    document.body.classList.remove("is-embedded");
    document.title = "Unky Mo";
  }

  async function embedMachine(id, base, path) {
    const name = hub.machines[id] ? nameOf(id) : "this machine";
    const again = () => embedMachine(id, base, framePath);
    // Nothing goes to an address before it says it's this machine.
    const hello = await probe(base, env);
    if (!hello) {
      setStatus(`${name} doesn't answer at ${base}.`);
      return;
    }
    if (hello === SIGNIN) return needsSignin(name, base, path);
    if (hello.machine !== id) {
      setStatus(`Another machine answers at ${base}.`);
      return;
    }
    const proto = protocolCheck(hello.protocol);
    if (proto !== "ok") {
      setStatus(proto === "machine-old" ? `Update mo on ${name}: it's too old for this launcher.` : `This launcher is too old for ${name}. Open ${base} once to update it.`);
      return;
    }
    const token = loadTokens(storage)[id];
    if (!token) return showLogin({ id, name, base, done: again });
    let check = null;
    try {
      check = await fetch(base + "/api/hub/whoami", { headers: { Authorization: "Bearer " + token }, cache: "no-store" });
    } catch {
      check = null;
    }
    if (check && check.status === 401) {
      dropToken(storage, id);
      return showLogin({ id, name, base, done: again });
    }
    if (!check || !check.ok) {
      setStatus(`${name} doesn't answer at ${base}.`);
      return;
    }
    closeFrame();
    framePath = path;
    frameMachine = id;
    frameOrigin = new URL(base).origin;
    hub = { ...hub, last: id };
    save();
    frame = el("iframe", "hub-frame");
    frame.title = name;
    // local-network-access: an app installed from a public address (the
    // GCP machine behind IAP) framing a machine on the LAN (Chrome's Local
    // Network Access asks once; docs/plans/machine-switch.md).
    frame.allow = "clipboard-read; clipboard-write; fullscreen; local-network-access";
    frame.src = base + path;
    document.body.append(frame);
    document.body.classList.add("is-embedded");
    fromMachine(base, name);
  }

  // relocate finds the framed machine again after it stopped answering
  // (another network), and reopens the same page at its new address.
  async function relocate() {
    if (relocating || !frame) return;
    relocating = true;
    const id = frameMachine;
    const hello = await probe(frameOrigin, env);
    if (hello && hello.machine === id) {
      relocating = false; // a hiccup: the address still answers
      return;
    }
    if (hello === SIGNIN) {
      relocating = false;
      const base = frameOrigin;
      closeFrame();
      signins.add(base);
      render();
      return needsSignin(nameOf(id), base, framePath);
    }
    const url = await findMachine(id, hub.machines[id], env);
    relocating = false;
    if (url) {
      hub = learnMachine(hub, { machine: id }, url, Date.now());
      save();
      embedMachine(id, url, framePath);
      return;
    }
    closeFrame();
    found[id] = null;
    render();
    setStatus(`${nameOf(id)} stopped answering on this network.`);
  }

  window.addEventListener("message", (e) => {
    if (!frame) return;
    const m = frameMessage(e, frame.contentWindow, frameOrigin);
    if (!m) return;
    const id = frameMachine;
    switch (m.type) {
      case "mo-ready": {
        const token = loadTokens(storage)[id];
        if (token) frame.contentWindow.postMessage({ type: "mo-auth", token }, frameOrigin);
        break;
      }
      case "mo-path":
        framePath = m.path;
        if (m.title) document.title = m.title;
        presenceTick();
        break;
      case "mo-notify":
        openNotify(id, frameOrigin);
        break;
      case "mo-unauthorized": {
        const base = frameOrigin;
        dropToken(storage, id);
        closeFrame();
        showLogin({ id, name: nameOf(id), base, done: () => embedMachine(id, base, framePath) });
        break;
      }
      case "mo-machines":
        closeFrame();
        setStatus("Your machines.");
        render();
        break;
      case "mo-lost":
        relocate();
        break;
      case "mo-machine-list":
        // "Continue on…" in the frame: the machines this app knows, named
        // as this device calls them. Nothing secret: names and ids.
        frame.contentWindow.postMessage({ type: "mo-machine-list", machines: machineList(hub, id) }, frameOrigin);
        break;
      case "mo-open":
        continueOn(m.machine, m.next, m.addrs);
        break;
    }
  });

  // continueOn opens a machine at a page ("Continue on…" from the frame):
  // found as usual, then framed or opened there.
  async function continueOn(id, next, addrs) {
    hub = addCandidates(hub, id, addrs || []);
    save();
    if (!hub.machines[id]) return;
    closeFrame();
    const name = nameOf(id);
    setStatus(`Opening ${name}…`);
    let url = found[id];
    if (!url) url = await search(id);
    if (url) return openMachine(id, url, next);
    const at = signinURL(id);
    if (at) return needsSignin(name, at, next);
    setStatus(`${name} doesn't answer on this network. Its dashboard will offer the session when you open it.`);
  }

  async function findAll() {
    const ids = Object.keys(hub.machines);
    if (!ids.length) {
      setStatus("This address doesn't answer, and no other machine is known yet.");
      return;
    }
    setStatus("This address doesn't answer. Looking for your machines…");
    ids.forEach((id) => probing.add(id));
    render();
    let left = ids.length;
    let decided = false; // act on the first decision only: later answers only update the list
    await new Promise((resolve) => {
      for (const id of ids) {
        findMachine(id, hub.machines[id], env, signins).then((url) => {
          probing.delete(id);
          found[id] = url;
          const now = Date.now();
          if (url) hub = learnMachine(hub, { machine: id }, url, now);
          save();
          render();
          const d = forwardDecision({ own: null, stay, found, hub, origin: location.origin });
          if (!decided && d.kind === "go") {
            decided = true;
            openMachine(d.id, d.url);
          } else if (!decided && d.kind === "own") {
            // This address answered after all, only too slowly the first
            // time: continue as if it had (login form, page, retry guard).
            decided = true;
            ownUp = true;
            const here = Object.keys(found).find((k) => found[k] === location.origin) || hub.last;
            hereAnswers({ machine: here, name: nameOf(here) });
          }
          if (--left === 0) resolve();
        });
      }
    });
    if (decided && ownUp) return;
    const up = ids.filter((id) => found[id]).length;
    if (!up && signins.size) {
      setStatus("Your machines ask for a sign-in here. Sign in to one in its own tab, or open the app installed from its address.");
      return;
    }
    setStatus(up ? `${up} of ${ids.length} machine${ids.length === 1 ? "" : "s"} answer${up === 1 ? "s" : ""} here.` : "None of your machines answer on this network. Add an address below.");
  }

  // whoami says whether this browser is logged in here (loginState), with
  // the status for the "error" case.
  async function whoami() {
    try {
      const res = await fetch("/api/hub/whoami", { cache: "no-store" });
      return { state: loginState(res.status), status: res.status };
    } catch {
      return { state: "error", status: 0 };
    }
  }

  // ── Notifications through the shell ─────────────────────────────────
  // One worker registration per machine, subscribed with that machine's
  // key; the machine keeps the subscription as for any device.
  const pushSupported = window.isSecureContext && "serviceWorker" in navigator && "PushManager" in window && "Notification" in window;

  function machineFetch(id, base, path, method = "GET", body) {
    const headers = { Authorization: "Bearer " + (loadTokens(storage)[id] || "") };
    if (body) headers["Content-Type"] = "application/json";
    return fetch(base + path, { method, headers, body: body ? JSON.stringify(body) : undefined, credentials: "omit", cache: "no-store" });
  }

  async function machineJSON(id, base, path, method, body) {
    const res = await machineFetch(id, base, path, method, body);
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(data.error || `request failed (${res.status})`);
    return data;
  }

  async function pushRegistration(id, create) {
    const scope = new URL(pushScope(id), location.origin).href;
    let reg = await navigator.serviceWorker.getRegistration(scope);
    if (reg && reg.scope !== scope) reg = null; // the app's own registration
    if (!reg && create) reg = await navigator.serviceWorker.register("/sw.js", { scope: pushScope(id) });
    if (!reg) return null;
    const worker = reg.installing || reg.waiting;
    if (!reg.active && worker) {
      await new Promise((resolve) => worker.addEventListener("statechange", () => worker.state === "activated" && resolve()));
    }
    return reg;
  }

  async function pushSubscription(id) {
    const reg = await pushRegistration(id, false);
    return reg ? reg.pushManager.getSubscription() : null;
  }

  // pushState: "on" (with the machine's entry), "off", "blocked",
  // "unsupported", or "disabled" (the machine has push off).
  async function pushState(id, base) {
    if (!pushSupported) return { kind: "unsupported" };
    const info = await machineJSON(id, base, "/api/push");
    if (!info.enabled) return { kind: "disabled" };
    if (Notification.permission === "denied") return { kind: "blocked", info };
    const sub = await pushSubscription(id);
    if (!sub || !sameKeyBytes(sub.options.applicationServerKey, info.publicKey)) return { kind: "off", info };
    const entry = await machineJSON(id, base, `/api/push/subscriptions?endpoint=${encodeURIComponent(sub.endpoint)}`);
    return entry.subscribed ? { kind: "on", info, events: entry.events, sub } : { kind: "off", info };
  }

  async function pushOn(id, base, info, events) {
    if ((await Notification.requestPermission()) !== "granted") throw new Error("Notifications aren't allowed for this app.");
    const reg = await pushRegistration(id, true);
    let sub = await reg.pushManager.getSubscription();
    if (sub && !sameKeyBytes(sub.options.applicationServerKey, info.publicKey)) {
      await sub.unsubscribe(); // made with an older key of this machine
      sub = null;
    }
    if (!sub) sub = await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: keyBytes(info.publicKey) });
    await machineJSON(id, base, "/api/push/subscriptions", "POST", { subscription: sub.toJSON(), events, label: hubDeviceLabel(navigator.userAgent, standalone) });
  }

  async function pushOff(id, base) {
    const sub = await pushSubscription(id);
    if (!sub) return;
    await machineJSON(id, base, "/api/push/subscriptions", "DELETE", { endpoint: sub.endpoint });
    await sub.unsubscribe();
  }

  const PUSH_TEXT = {
    on: "On for this device.",
    off: "Off for this device.",
    blocked: "Notifications are blocked for this app. Allow them in the system or browser settings, then come back here.",
    unsupported: "This app can't receive push notifications here.",
    disabled: "This machine has notifications turned off ([web] disable_push).",
  };

  async function openNotify(id, base) {
    const dialog = $("notify-dialog");
    const name = nameOf(id);
    const render = async (msg) => {
      let st;
      try {
        st = await pushState(id, base);
      } catch (e) {
        st = { kind: "off", error: e.message };
      }
      dialog.textContent = "";
      dialog.append(el("h2", "hub__heading", `Notifications from ${name}`));
      dialog.append(el("p", "hub-dialog__text", "Get a notification when a session on this machine needs you, even with the app closed. Tapping it opens the session."));
      dialog.append(el("p", "hub-dialog__state", PUSH_TEXT[st.kind] || ""));
      const row = el("div", "hub-dialog__actions");
      const button = (label, cls, fn) => {
        const b = el("button", "btn" + (cls ? " " + cls : ""), label);
        b.type = "button";
        b.addEventListener("click", async () => {
          for (const x of row.querySelectorAll("button")) x.disabled = true;
          try {
            await render({ ok: await fn() });
          } catch (e) {
            await render({ error: e.message });
          }
        });
        row.append(b);
      };
      if (st.kind === "on" || st.kind === "off") {
        const events = st.events || { input: true, done: false };
        const check = (label, on) => {
          const l = el("label", "hub-dialog__check");
          const i = document.createElement("input");
          i.type = "checkbox";
          i.checked = on;
          l.append(i, el("span", "", label));
          dialog.append(l);
          return i;
        };
        const input = check("A session needs input (a question or a permission prompt)", events.input);
        const done = check("A session is done (turns longer than 15 s)", events.done);
        const chosen = () => ({ input: input.checked, done: done.checked });
        if (st.kind === "on") {
          button("Send test", "btn--quiet", async () => {
            await machineJSON(id, base, "/api/push/test", "POST", { endpoint: st.sub.endpoint });
            return "Sent. It should show up in a few seconds.";
          });
          button("Turn off", "btn--quiet", async () => { await pushOff(id, base); return "Turned off."; });
          button("Save", "", async () => { await pushOn(id, base, st.info, chosen()); return "Saved."; });
        } else {
          button("Turn on", "", async () => { await pushOn(id, base, st.info, chosen()); return "Turned on. Send a test to check it."; });
        }
      }
      const close = el("button", "btn btn--quiet", "Close");
      close.type = "button";
      close.addEventListener("click", () => dialog.close());
      row.prepend(close);
      const text = (msg && (msg.ok || msg.error)) || st.error;
      if (text) dialog.append(el("p", msg && msg.ok ? "hub-dialog__ok" : "add__error", text));
      dialog.append(row);
    };
    if (!dialog.open) dialog.showModal();
    await render();
  }

  // Presence: while the frame shows a session and the app is in front,
  // tell that machine every 15 s, so this device isn't buzzed about the
  // session it's looking at.
  let presence = { machine: null, window: "", at: 0 };
  async function presenceTick() {
    if (!pushSupported || !frame) return;
    const id = frameMachine;
    const base = frameOrigin;
    const shown = document.visibilityState === "visible"
      ? new URLSearchParams(framePath.split("?")[1] || "").get("window") || ""
      : "";
    const now = Date.now();
    if (presence.machine === id && shown === presence.window && (shown === "" || now - presence.at < 15000)) return;
    const sub = await pushSubscription(id).catch(() => null);
    if (!sub) return;
    presence = { machine: id, window: shown, at: now };
    machineFetch(id, base, "/api/push/presence", "POST", { endpoint: sub.endpoint, window: shown }).catch(() => {});
    if (shown) {
      const reg = await pushRegistration(id, false);
      const tag = `${id.slice(0, 8)}-mo-${shown}`;
      for (const n of reg ? await reg.getNotifications({ tag }) : []) n.close();
    }
  }
  setInterval(presenceTick, 5000);
  document.addEventListener("visibilitychange", presenceTick);

  // showLogin asks for the login of a machine: this address's (base "",
  // which sets the cookie) or another one the shell frames (which answers
  // with a token the shell keeps).
  function showLogin({ id, name, base, done }) {
    name = name || "this machine";
    setStatus(`Log in to ${name}.`);
    $("login").hidden = false;
    $("login-heading").textContent = `Log in to ${name}`;
    if (!$("login-label").value) $("login-label").value = hubDeviceLabel(navigator.userAgent, standalone);
    $("login-user").focus();
    $("login-form").onsubmit = async (e) => {
      e.preventDefault();
      const err = $("login-error");
      err.textContent = "";
      const body = { username: $("login-user").value.trim(), password: $("login-pass").value, label: $("login-label").value.trim() };
      let res;
      try {
        res = await fetch(base + "/api/hub/pair", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
      } catch {
        err.textContent = "That address stopped answering.";
        return;
      }
      $("login-pass").value = "";
      if (res.status === 401) err.textContent = "Wrong username or password.";
      else if (res.status === 429) err.textContent = "Too many attempts. Wait a minute and try again.";
      else if (!res.ok) err.textContent = (await res.json().catch(() => ({}))).error || `Logging in failed (${res.status}).`;
      else {
        if (base) saveToken(storage, id, (await res.json()).token);
        $("login").hidden = true;
        done();
      }
    };
  }

  // openHere continues on this address once it answers and the browser is
  // logged in: learn the machine's addresses, update the launcher, then
  // open the page.
  async function openHere(own) {
    await learnAddrs(own.machine);
    const updated = await checkCore();
    render();

    const d = forwardDecision({ own, stay, found, hub });
    if (d.kind !== "own") {
      setStatus(`This is ${nameOf(own.machine)}.`);
      if (updated) note("The launcher was updated.", { label: "Reload", run: () => location.reload() });
      return;
    }
    if (location.pathname === "/hub") return go(target);
    // The worker showed the launcher because this page didn't load in
    // time, yet the address answers now: try the page once more, then let
    // the person decide, so a slow page can't loop.
    const key = "mo.hub.retried:" + target;
    let retried = false;
    try {
      retried = sessionStorage.getItem(key) === "1";
      sessionStorage.setItem(key, "1");
    } catch {
      retried = true;
    }
    if (!retried) return location.reload();
    setStatus(`${nameOf(own.machine)} answers, but the page didn't load in time.`);
    note("Try again?", { label: "Retry", run: () => location.reload() });
  }

  function openTab(url) {
    window.open(url, "_blank", "noopener");
  }

  // needsSignin: another machine answers with a sign-in in front of it.
  // That sign-in's cookie would be a third-party cookie in this app's frame
  // (Safari blocks those), so the machine opens in its own tab instead.
  function needsSignin(name, base, path) {
    setStatus(`${name} asks for a sign-in at ${base}.`);
    note("It can't be shown inside this app.", { label: "Open in a tab", run: () => openTab(base + path) });
  }

  // signinHere: this address answers with a sign-in (a sign-in proxy whose
  // session ran out). The worker serves this launcher from its cache, so
  // only a navigation reaches the sign-in: go to the page, which the
  // worker passes to the network, at most once a minute (autoSignin).
  function signinHere() {
    let last = 0;
    try {
      last = Number(sessionStorage.getItem("mo.hub.signin")) || 0;
      sessionStorage.setItem("mo.hub.signin", String(Date.now()));
    } catch {
      last = Date.now(); // can't remember the try: don't go by itself
    }
    const page = target;
    if (autoSignin(last, Date.now())) {
      setStatus("This address asks for a sign-in. Opening it…");
      location.assign(page);
      return;
    }
    setStatus("This address asks for a sign-in, and the last one didn't get through.");
    note("Try again?", { label: "Sign in", run: () => location.assign(page) });
  }

  async function main() {
    render();
    // The start machine is looked for alongside this address, so choosing
    // one costs at most its search, not this probe plus its search.
    const startId = !stay && !wanted && hub.start && hub.machines[hub.start] ? hub.start : null;
    const ownP = probe(location.origin, env);
    const startP = startId && !hub.machines[startId].candidates.some((c) => c.url === location.origin) ? search(startId) : null;
    const own = await ownP;
    if (own === SIGNIN) return signinHere();
    if (!own) return findAll();

    ownUp = true;
    hub = learnMachine(hub, own, location.origin, Date.now());
    found[own.machine] = location.origin;
    save();
    render();
    if (wanted && wanted.id !== own.machine) {
      // A notification from another machine: find it and open the page.
      hub = { ...hub, last: wanted.id };
      probing.add(wanted.id);
      render();
      const url = await findMachine(wanted.id, hub.machines[wanted.id], env, signins);
      probing.delete(wanted.id);
      found[wanted.id] = url;
      render();
      if (url) return openMachine(wanted.id, url, wanted.next);
      setStatus(`${nameOf(wanted.id)} doesn't answer on this network.`);
      return;
    }
    if (startP && startId !== own.machine) {
      await startP;
      const d = forwardDecision({ own, stay, found, hub, origin: location.origin });
      if (d.kind === "go") return openMachine(d.id, d.url);
      const at = signinURL(startId);
      if (at) note(`${nameOf(startId)} opens on start, but asks for a sign-in here.`, { label: "Open", run: () => location.assign(at + target) });
    }
    if (stay) searchOthers(own.machine);
    return hereAnswers(own);
  }

  // searchOthers looks for every other machine, so the list shows which
  // ones answer here before one is picked. Nothing opens by itself.
  function searchOthers(ownId) {
    for (const id of Object.keys(hub.machines)) if (id !== ownId && !(id in found)) search(id);
  }

  // hereAnswers carries on at this address once it answered: the login
  // form when this browser isn't logged in, else the page.
  async function hereAnswers(own) {
    const who = await whoami();
    if (who.state === "out") return showLogin({ id: own.machine, name: nameOf(own.machine), base: "", done: () => openHere(own) });
    if (who.state === "error") {
      const name = nameOf(own.machine);
      setStatus(who.status === 429
        ? `${name} refused this browser for a minute after failed logins. It may be sending an old password it remembered: clear this site's data, or restart the browser.`
        : `${name} answers, but checking the login failed${who.status ? ` (${who.status})` : ""}.`);
      note("Try again?", { label: "Retry", run: () => location.reload() });
      return;
    }
    return openHere(own);
  }

  $("add").addEventListener("submit", async (e) => {
    e.preventDefault();
    const input = $("add-input");
    const err = $("add-error");
    err.textContent = "";
    const url = normalizeAddress(input.value);
    if (!url) {
      err.textContent = "That isn't an https address (e.g. laptop.local or 10.1.4.7:7890).";
      return;
    }
    err.textContent = `Asking ${url}…`;
    const hello = await probe(url, env);
    if (!hello) {
      err.textContent = `Nothing answers as Unky Mo at ${url}, or this device doesn't trust its certificate.`;
      return;
    }
    if (hello === SIGNIN) {
      err.textContent = `${url} asks for a sign-in first, which this app can't do in its frame. Open it in a tab, or install the app from there.`;
      return;
    }
    hub = addManual(hub, hello, url, Date.now());
    found[hello.machine] = url;
    save();
    render();
    err.textContent = "";
    input.value = "";
    setStatus(`Added ${nameOf(hello.machine)}.`);
  });

  // The login form is only ever sent by showLogin's handler: a native
  // submit would put the password in the URL.
  $("login-form").addEventListener("submit", (e) => e.preventDefault());

  // Confirm this core to the worker, so it isn't rolled back.
  fetch("/__mo/booted", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ release: CORE_RELEASE }) }).catch(() => {});
  if (navigator.storage && navigator.storage.persist) navigator.storage.persist().catch(() => {});
  // Inside another shell's frame (a login redirect lands here) the shell
  // takes over: it shows its own login or list. No worker is registered
  // there, since it would answer the frame's navigations.
  if (window.top !== window) {
    window.parent.postMessage({ type: params.has("login") ? "mo-unauthorized" : "mo-machines" }, "*");
    setStatus("");
    return;
  }
  if ("serviceWorker" in navigator && window.isSecureContext) navigator.serviceWorker.register("/sw.js").catch(() => {});
  main();
})();
