// The /continue page (docs/plans/web-sync.md step 4): a session another
// machine handed to this one ("Continue on…"), or one picked from the
// dashboard's banner. It says what will happen, and "Continue here" does
// it (POST /api/sync/continue: the checkout found or made, the session
// pulled and resumed). A GET of this page never changes anything.
// Uses el() from common.js, startSession from actions.js, and the helpers
// in sync.js.

(async () => {
  const root = document.getElementById("continue");
  const params = new URLSearchParams(location.search);
  const name = params.get("name") || "";
  const session = params.get("session") || "";
  let raw = null;
  try { raw = localStorage.getItem("mo.hub"); } catch {}
  const names = Object.fromEntries(appMachines(raw, "").map((m) => [m.id, m.name]));

  const note = (text, cls = "continue__note") => el("p", { class: cls, text });

  async function load() {
    root.replaceChildren(note("Looking in the sync repo…"));
    let res, data;
    try {
      res = await fetch(`/api/sync/continue?${new URLSearchParams({ name, session })}`, { cache: "no-store" });
      data = await res.json().catch(() => ({}));
    } catch (err) {
      return show([note(`This machine didn't answer: ${err.message}`, "continue__error"), again()]);
    }
    if (res.status === 404) {
      return show([
        el("h1", { class: "continue__title", text: "Not in the sync repo yet" }),
        note("This session isn't in the sync repo, or not yet: the other machine may still be pushing it."),
        again(),
      ]);
    }
    if (!res.ok) return show([note(data.error || `request failed (${res.status})`, "continue__error"), again()]);
    if (!data.configured) {
      return show([
        el("h1", { class: "continue__title", text: "Sync isn't set up here" }),
        note("Nothing is lost: the session is in the sync repo. On this machine, in a terminal: mo sync init <private repo URL>, then copy the key from a machine that has one (mo sync show-key)."),
      ]);
    }
    const e = data.entry;
    const from = machineLabel(e, names);
    const where = e.branch ? `${e.project} · ${e.branch}` : `${e.project} · main checkout`;
    const parts = [
      el("h1", { class: "continue__title", text: `Continue "${e.title || "Untitled session"}"` }),
      note(`From ${from} · ${where} · synced ${syncAge(e.pushedAt, Date.now())}`, "continue__meta"),
    ];
    if (data.fetchError) parts.push(note(`Couldn't look in the sync repo just now (${data.fetchError}); this is what was here already.`, "continue__error"));
    if (e.windowId) {
      parts.push(note("It's already running here."), el("p", {}, [el("a", { class: "btn btn--primary", href: chatURL(e.windowId), text: "Open chat" })]));
      return show(parts);
    }
    if (!data.project) {
      parts.push(note(`${e.project} isn't a project on this machine. Add it to mo's workspace here, then try again.`, "continue__error"), again());
      return show(parts);
    }
    parts.push(note(data.checkout ? `Checkout here: ${data.checkout}` : `A new worktree for ${e.branch}, from the remote.`, "continue__where"));
    if (e.state === "ahead") parts.push(note("The copy here changed after that push: it continues from the copy here."));
    const go = el("button", { class: "btn btn--primary", type: "button", text: "Continue here" });
    go.addEventListener("click", () => startSession(null, { name, sessionId: session }, go, { url: "/api/sync/continue" }));
    parts.push(el("p", { class: "continue__actions" }, [go]));
    show(parts);
  }

  function again() {
    const b = el("button", { class: "btn", type: "button", text: "Check again" });
    b.addEventListener("click", load);
    return el("p", { class: "continue__actions" }, [b]);
  }

  function show(parts) {
    root.replaceChildren(...parts);
  }

  if (!name || !session) {
    root.replaceChildren(note("Nothing to continue: this page needs a session.", "continue__error"));
    return;
  }
  load();
})();
