// Chat-style live transcript + prompt input. No build step, no framework —
// same convention as app.js. Each SSE "transcript" event is the *exact*
// original JSONL line (see internal/web/transcript.go) — this file owns all
// interpretation of that schema (with envelopes.js, which reads Claude
// Code's tagged messages); the backend stays schema-agnostic.
// STATUS, el, statusSquare and renderUsage come from common.js.

function windowIDFromURL() {
  return new URLSearchParams(location.search).get("window"); // e.g. "@5"
}

// Claude Code shows a random past-tense verb when a turn ends but never
// records it, so pick one per turn from the entry's uuid — stable across
// reloads.
const TURN_VERBS = ["Baked", "Brewed", "Churned", "Cogitated", "Cooked", "Crunched", "Simmered", "Worked"];

function turnVerb(uuid) {
  let h = 0;
  for (const ch of uuid || "") h = (h * 31 + ch.charCodeAt(0)) | 0;
  return TURN_VERBS[Math.abs(h) % TURN_VERBS.length];
}

// formatDuration renders milliseconds as "17s", "11m 3s" or "1h 4m".
function formatDuration(ms) {
  const total = Math.max(0, Math.round(ms / 1000));
  const h = Math.floor(total / 3600), m = Math.floor((total % 3600) / 60), sec = total % 60;
  if (h) return `${h}h ${m}m`;
  if (m) return `${m}m ${sec}s`;
  return `${sec}s`;
}

// describeSystem turns a forwarded system line (see forwardedSystemSubtypes
// in transcript.go) into meta-row text, or null to show nothing.
function describeSystem(msg) {
  switch (msg.subtype) {
    case "turn_duration": {
      const done = msg.timestamp
        ? " · done " + new Date(msg.timestamp).toLocaleTimeString([], { hour: "numeric", minute: "2-digit" })
        : "";
      return `${turnVerb(msg.uuid)} for ${formatDuration(msg.durationMs || 0)}${done}`;
    }
    case "scheduled_task_fire":
      return msg.content || null;
    case "local_command": {
      const out = tagText(msg.content || "", "local-command-stdout") ?? tagText(msg.content || "", "local-command-stderr");
      const clean = out === null ? "" : stripAnsi(out).trim();
      return clean || null;
    }
    default:
      return null;
  }
}

// relativize strips a leading project cwd off an absolute path, e.g.
// "/Users/rik/workspace/unky-mo/internal/web/chat.js" with base
// "/Users/rik/workspace/unky-mo" becomes "internal/web/chat.js". Falls back
// to the original path if it isn't under base.
function relativize(absPath, base) {
  if (!base || !absPath.startsWith(base)) return absPath;
  const rel = absPath.slice(base.length).replace(/^\/+/, "");
  return rel || absPath;
}

// toolSummaryDetail picks a short, human-readable detail to show next to a
// tool's name in its card summary: Bash-style tools carry a "description"
// input field; file-editing tools (Edit/Write/Read/...) carry "file_path"
// instead, shown relative to the turn's project cwd.
function toolSummaryDetail(block, cwd) {
  const input = block.input || {};
  if (block.name === "AskUserQuestion" && Array.isArray(input.questions)) {
    const qs = input.questions;
    return { text: qs.length === 1 ? qs[0].question || "" : `${qs.length} questions`, mono: false };
  }
  if (typeof input.description === "string") return { text: input.description, mono: false };
  if (typeof input.file_path === "string") return { text: relativize(input.file_path, cwd), mono: true };
  // A Bash call without a description: show the command itself.
  if (typeof input.command === "string" && input.command.trim()) {
    const first = input.command.trim().split("\n")[0];
    return { text: first.length > 100 ? first.slice(0, 99) + "…" : first, mono: true };
  }
  return null;
}

// renderQuestionBanner builds the pending-question banner's content for a
// given tool name + input (already a parsed JS value — /api/state's JSON
// response embeds it verbatim, same as Go's json.RawMessage does on the wire
// — not a string to re-parse). The AskUserQuestion shape
// ({questions:[{question,header,options:[{label,description}],multiSelect}]})
// is rendered readably; anything else (a future interactive tool, or a shape
// that doesn't match) falls back to pretty-printed JSON so something is
// still visible instead of nothing.
//
// onAnswer(questions, answers), when given, turns it into a form: radio
// buttons for a single-select question, checkboxes for a multiSelect one,
// and a "Type something" field for each, as in Claude Code's dialog. It
// resolves to "" on success or an error message.
function renderQuestionBanner(tool, input, onAnswer) {
  const frag = document.createDocumentFragment();
  frag.appendChild(el("div", { class: "question-banner__tool", text: tool }));

  if (!(input && Array.isArray(input.questions))) {
    frag.appendChild(el("pre", { text: JSON.stringify(input, null, 2) }));
    return frag;
  }
  if (!onAnswer) {
    for (const q of input.questions) {
      if (q.header) frag.appendChild(el("div", { class: "question-banner__tool", text: q.header }));
      frag.appendChild(el("div", { class: "question-banner__question", text: q.question || "" }));
      if (Array.isArray(q.options)) {
        frag.appendChild(el("ol", { class: "question-banner__options" },
          q.options.map((o) => el("li", { text: o.label + (o.description ? " — " + o.description : "") }))));
      }
    }
    return frag;
  }

  const form = el("form", { class: "question-form" });
  const groups = input.questions.map((q, qi) => {
    const type = q.multiSelect ? "checkbox" : "radio";
    const name = `q${qi}`;
    const boxes = [];
    const opts = (q.options || []).map((o, oi) => {
      const box = el("input", { type, name, value: String(oi) });
      boxes.push(box);
      return el("label", { class: "question-form__opt" }, [
        box,
        el("span", { class: "question-form__label" }, [
          el("span", { text: o.label }),
          o.description ? el("span", { class: "question-form__desc", text: o.description }) : null,
        ].filter(Boolean)),
      ]);
    });
    const otherBox = el("input", { type, name, value: "other", "aria-label": "Type something" });
    const otherText = el("input", { type: "text", class: "question-form__text", placeholder: "Type something", maxlength: "2000" });
    // Typing checks the box, as in the terminal.
    otherText.addEventListener("input", () => { if (otherText.value.trim()) otherBox.checked = true; update(); });
    otherBox.addEventListener("change", () => { if (otherBox.checked && !otherText.value.trim()) otherText.focus(); });
    const fieldset = el("fieldset", { class: "question-form__q" }, [
      el("legend", {}, [
        q.header ? el("span", { class: "question-banner__tool", text: q.header + (q.multiSelect ? " · pick any" : "") }) : null,
        el("span", { class: "question-banner__question", text: q.question || "" }),
      ].filter(Boolean)),
      ...opts,
      el("label", { class: "question-form__opt" }, [otherBox, otherText]),
    ]);
    form.appendChild(fieldset);
    return {
      question: q.question,
      answer() {
        const options = boxes.filter((b) => b.checked).map((b) => Number(b.value));
        const other = otherBox.checked ? otherText.value.trim() : "";
        return { options, other, ok: (options.length > 0 || other !== "") && !(otherBox.checked && !other) };
      },
    };
  });

  const submit = el("button", { type: "submit", class: "question-form__send", text: groups.length > 1 ? "Send answers" : "Send answer" });
  const error = el("span", { class: "question-form__error", role: "alert" });
  form.appendChild(el("div", { class: "question-form__foot" }, [submit, error]));

  function update() {
    submit.disabled = form.classList.contains("is-sending") || !groups.every((g) => g.answer().ok);
  }
  form.addEventListener("change", update);
  update();

  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    update();
    if (submit.disabled) return;
    const answers = groups.map((g) => { const { options, other } = g.answer(); return { options, other }; });
    error.textContent = "";
    form.classList.add("is-sending");
    form.querySelectorAll("input").forEach((i) => { i.disabled = true; });
    submit.disabled = true;
    submit.textContent = "Answering…";
    const err = await onAnswer(groups.map((g) => g.question), answers);
    if (!err) return; // the banner goes once the session moves on
    error.textContent = err;
    form.classList.remove("is-sending");
    form.querySelectorAll("input").forEach((i) => { i.disabled = false; });
    submit.textContent = groups.length > 1 ? "Send answers" : "Send answer";
    update();
  });

  frag.appendChild(form);
  return frag;
}

// renderPermissionBanner builds the permission banner from /permission's
// answer: {tool, input, dialog: {title, question, rows: [{n, label, text}],
// sig} | null}. The content comes from permission-model.js; the choices
// are the dialog's own rows, read from Claude's pane by the server, so
// their wording is exactly the terminal's. onAnswer({sig, row, text,
// approve}) resolves to "" on success or an error message. opts.onOpenFile
// opens a diff's file in an editor tab.
function renderPermissionBanner(data, onAnswer, opts = {}) {
  const frag = document.createDocumentFragment();
  const dialog = data && data.dialog;
  // Without a tool call that matches the dialog, what the dialog itself
  // shows of the call (its lines on screen) stands in.
  const content = permissionContent(data && data.tool, data && data.input)
    || (dialog && dialog.preview ? { kind: "screen", text: dialog.preview } : null);

  frag.appendChild(el("div", { class: "question-banner__tool", text: (dialog && dialog.title) || (data && data.tool) || "Permission" }));
  frag.appendChild(el("div", { class: "question-banner__question", text: dialog ? dialog.question : "Claude is waiting for permission." }));

  if (content) {
    const box = el("div", { class: "permission-content" });
    switch (content.kind) {
      case "command":
        if (content.description) box.appendChild(el("div", { class: "permission-content__desc", text: content.description }));
        box.appendChild(el("pre", { class: "permission-content__mono", text: content.command }));
        break;
      case "diff": {
        const head = el("div", { class: "permission-content__path" }, [el("span", { text: (content.create ? "New file " : "") + content.path })]);
        if (content.path && opts.onOpenFile && !content.create) {
          head.appendChild(el("button", { type: "button", class: "permission-content__open", text: "Open", onClick: () => opts.onOpenFile(content.path) }));
        }
        box.appendChild(head);
        const diff = el("div", { class: "tool-card__diff" });
        for (const r of content.rows) {
          if (r.sign === "gap" || r.sign === "more") {
            diff.appendChild(el("div", { class: "diff-line diff-gap" }, [
              el("span", { class: "diff-line__ln", text: "⋯" }), el("span"),
              el("span", { class: "diff-line__text", text: r.sign === "more" ? `${r.n} more lines` : "" }),
            ]));
            continue;
          }
          const cls = r.sign === "+" ? " is-add" : r.sign === "-" ? " is-del" : "";
          diff.appendChild(el("div", { class: "diff-line" + cls }, [
            el("span", { class: "diff-line__ln" }),
            el("span", { class: "diff-line__sign", text: r.sign === " " ? "" : r.sign }),
            el("span", { class: "diff-line__text", text: r.text }),
          ]));
        }
        box.appendChild(diff);
        break;
      }
      case "path":
        box.appendChild(el("pre", { class: "permission-content__mono", text: content.path }));
        break;
      case "url":
        box.appendChild(el("pre", { class: "permission-content__mono", text: content.url }));
        if (content.prompt) box.appendChild(el("div", { class: "permission-content__desc", text: content.prompt }));
        break;
      case "plan":
        box.appendChild(el("div", { class: "permission-content__plan" }, [renderMarkdown(content.plan)]));
        break;
      case "screen":
        box.appendChild(el("pre", { class: "permission-content__mono", text: content.text }));
        box.appendChild(el("div", { class: "permission-content__desc", text: "As shown in the terminal." }));
        break;
      default:
        box.appendChild(el("pre", { class: "permission-content__mono", text: content.text }));
    }
    const scroll = el("div", { class: "permission-content__scroll" }, [box]);
    frag.appendChild(scroll);
    const expand = el("button", { type: "button", class: "permission-content__expand", text: "Expand", hidden: "" });
    expand.addEventListener("click", () => {
      const open = scroll.classList.toggle("is-expanded");
      expand.textContent = open ? "Collapse" : "Expand";
    });
    frag.appendChild(expand);
    // Shown only when the box overflows, once it's laid out.
    requestAnimationFrame(() => { if (scroll.scrollHeight > scroll.clientHeight + 4) expand.hidden = false; });
  }

  if (!dialog || !onAnswer) {
    frag.appendChild(el("div", { class: "permission-hint", text: "Answer it in the terminal." }));
    return frag;
  }

  const form = el("div", { class: "permission-choices", tabindex: "-1" });
  const error = el("div", { class: "question-form__error", role: "alert" });
  const controls = [];
  let sending = false;

  function setSending(on) {
    sending = on;
    form.classList.toggle("is-sending", on);
    for (const c of controls) c.disabled = on;
    // The feedback buttons stay off while their field is empty.
    if (!on) form.querySelectorAll("textarea").forEach((a) => a.dispatchEvent(new Event("input")));
  }
  async function send(answer) {
    if (sending) return;
    error.textContent = "";
    setSending(true);
    const err = await onAnswer({ sig: dialog.sig, ...answer });
    if (!err) return; // the banner goes once the session moves on
    error.textContent = err;
    setSending(false);
  }

  const quick = new Map(); // digit → button, for rows that need no text
  for (const row of dialog.rows) {
    const tone = choiceTone(row.label);
    const text = el("span", { class: "permission-choice__label-text", text: row.label });
    if (tone === "lasting") text.appendChild(el("span", { class: "permission-choice__tag", text: "changes settings" }));
    const label = [el("span", { class: "permission-choice__n", text: row.n + "." }), text];
    const item = el("div", { class: `permission-choice is-${tone}` });

    if (row.text === "feedback") {
      const area = el("textarea", { class: "question-form__text permission-choice__text", rows: "2", maxlength: "2000", placeholder: row.label });
      const fb = el("button", { type: "button", class: "permission-choice__btn", text: "Send feedback" });
      const approve = el("button", { type: "button", class: "permission-choice__btn", text: "Approve with this feedback", title: "shift+tab in the terminal" });
      const refresh = () => { fb.disabled = approve.disabled = sending || !area.value.trim(); };
      area.addEventListener("input", refresh);
      area.addEventListener("keydown", (e) => {
        if (e.key === "Enter" && !e.shiftKey && !e.isComposing) { e.preventDefault(); if (!fb.disabled) fb.click(); }
      });
      fb.addEventListener("click", () => send({ row: row.n, text: area.value.trim() }));
      approve.addEventListener("click", () => send({ row: row.n, text: area.value.trim(), approve: true }));
      controls.push(area, fb, approve);
      item.append(el("div", { class: "permission-choice__label" }, label), area, el("div", { class: "permission-choice__actions" }, [fb, approve]));
      refresh();
    } else {
      const btn = el("button", { type: "button", class: "permission-choice__btn is-main" }, label);
      controls.push(btn);
      item.appendChild(btn);
      if (row.text === "amend") {
        const field = el("input", { type: "text", class: "question-form__text permission-choice__text", maxlength: "2000",
          placeholder: row.label === "No" ? "…and tell Claude what to do differently" : "…and tell Claude what to do next" });
        field.addEventListener("keydown", (e) => {
          if (e.key === "Enter" && !e.isComposing) { e.preventDefault(); btn.click(); }
        });
        btn.addEventListener("click", () => send({ row: row.n, text: field.value.trim() }));
        controls.push(field);
        item.appendChild(field);
      } else {
        btn.addEventListener("click", () => send({ row: row.n }));
      }
      quick.set(String(row.n), btn);
    }
    form.appendChild(item);
  }
  form.appendChild(error);

  // A digit picks its row, as in the terminal — not while typing.
  form.addEventListener("keydown", (e) => {
    if (e.target.matches("input, textarea") || e.ctrlKey || e.metaKey || e.altKey) return;
    const btn = quick.get(e.key);
    if (btn && !btn.disabled) { e.preventDefault(); btn.click(); }
  });
  frag.appendChild(form);
  return frag;
}

// renderAnswerSummary is an answered AskUserQuestion folded: one row per
// question, its header (or the question) and the answers as chips. Typed
// ("Type something") answers are quoted and marked.
function renderAnswerSummary(qa) {
  const rows = [];
  for (const q of qa) {
    rows.push(el("dt", { class: "qa-summary__q", title: q.question, text: q.header || q.question }));
    const chips = [
      ...q.options.filter((o) => o.picked).map((o) => el("span", { class: "qa-chip", text: o.label })),
      ...q.typed.map((t) => el("span", { class: "qa-chip is-typed", title: "Typed answer", text: `“${t}”` })),
    ];
    if (!q.answered) chips.push(el("span", { class: "qa-none", text: "no answer" }));
    if (q.notes) chips.push(el("span", { class: "qa-notes", text: q.notes }));
    rows.push(el("dd", { class: "qa-summary__a" }, chips));
  }
  return el("dl", { class: "qa-summary" }, rows);
}

// renderAnswerDetail is the opened card: each question with all its
// options, the picked ones marked, plus typed answers and notes.
function renderAnswerDetail(qa) {
  return el("div", { class: "qa-detail" }, qa.map((q) => el("div", { class: "qa-detail__q" }, [
    q.header ? el("span", { class: "qa-detail__header", text: q.header + (q.multiSelect ? " · multiple" : "") }) : null,
    el("span", { class: "qa-detail__question", text: q.question }),
    el("ul", { class: "qa-detail__options" }, [
      ...q.options.map((o) => el("li", { class: o.picked ? "is-picked" : "" }, [
        el("span", { class: "qa-detail__mark", "aria-label": o.picked ? "picked" : "", text: o.picked ? "✓" : "" }),
        el("span", { class: "qa-detail__label" }, [
          el("span", { text: o.label }),
          o.description ? el("span", { class: "qa-detail__desc", text: o.description }) : null,
        ].filter(Boolean)),
      ])),
      ...q.typed.map((t) => el("li", { class: "is-picked is-typed" }, [
        el("span", { class: "qa-detail__mark", text: "✎" }),
        el("span", { class: "qa-detail__label" }, [el("span", { text: t }), el("span", { class: "qa-detail__desc", text: "Typed answer" })]),
      ])),
    ]),
    q.notes ? el("span", { class: "qa-notes", text: q.notes }) : null,
  ].filter(Boolean))));
}

// Highlighting runs when a block is first shown (a tool card opening), not
// when it's built: a long backlog holds hundreds of hidden diffs.
const pendingHighlights = new WeakMap(); // element -> fn

function deferHighlight(node, fn) {
  pendingHighlights.set(node, fn);
  node.classList.add("has-pending-hl");
}

// runHighlights highlights every deferred block under root.
function runHighlights(root) {
  for (const node of root.querySelectorAll(".has-pending-hl")) {
    const fn = pendingHighlights.get(node);
    pendingHighlights.delete(node);
    node.classList.remove("has-pending-hl");
    if (fn) fn();
  }
}

// fillSegments replaces a span's text with highlighted segments.
function fillSegments(span, segs) {
  span.replaceChildren(...segs.map((s) => s.cls ? el("span", { class: s.cls, text: s.text }) : document.createTextNode(s.text)));
}

// renderDiff turns an Edit tool's structuredPatch (array of unified-diff
// hunks, each with a "lines" array of already-prefixed +/-/space strings)
// into colored diff rows — no diffing algorithm needed, the hunks are
// already computed. path picks the syntax highlighting.
function renderDiff(structuredPatch, path) {
  const wrap = el("div", { class: "tool-card__diff" });
  const hunkSpans = [];
  let ln = null;
  (structuredPatch || []).forEach((hunk, i) => {
    // Mark skipped, unchanged lines between hunks.
    if (i > 0) wrap.appendChild(el("div", { class: "diff-line diff-gap" }, [el("span", { class: "diff-line__ln", text: "⋯" })]));
    ln = hunk.newStart;
    const spans = [];
    for (const line of hunk.lines || []) {
      const sign = line[0];
      const text = line.slice(1);
      const cls = sign === "+" ? "is-add" : sign === "-" ? "is-del" : "";
      const span = el("span", { class: "diff-line__text", text });
      spans.push(span);
      const row = el("div", { class: "diff-line" + (cls ? " " + cls : "") }, [
        el("span", { class: "diff-line__ln", text: sign === "-" ? "" : String(ln) }),
        el("span", { class: "diff-line__sign", text: sign === " " ? "" : sign }),
        span,
      ]);
      wrap.appendChild(row);
      if (sign !== "-") ln++;
    }
    hunkSpans.push([hunk.lines || [], spans]);
  });
  if (path) {
    deferHighlight(wrap, () => {
      for (const [lines, spans] of hunkSpans) {
        const hi = highlightHunk(lines, path);
        if (hi) spans.forEach((span, k) => fillSegments(span, hi[k]));
      }
    });
  }
  return wrap;
}

// renderAdded shows a new file's content as one all-added hunk, capped.
function renderAdded(content, path, max = 400) {
  const lines = content.replace(/\n$/, "").split("\n");
  const wrap = renderDiff([{ newStart: 1, lines: lines.slice(0, max).map((l) => "+" + l) }], path);
  if (lines.length > max) {
    wrap.appendChild(el("div", { class: "diff-line diff-gap" }, [
      el("span", { class: "diff-line__ln", text: "⋯" }), el("span"),
      el("span", { class: "diff-line__text", text: `${lines.length - max} more lines` }),
    ]));
  }
  return wrap;
}

// renderFileDiffs renders several files' hunks ([{path, oldPath, hunks,
// created, deleted, binary, added, removed}], the counts optional), each
// under a header naming the file. onOpen
// (repo-relative path), when given, adds an "Open" button.
function renderFileDiffs(files, onOpen) {
  return el("div", { class: "tool-card__files" }, files.map((f) => {
    const name = f.oldPath ? `${f.oldPath} → ${f.path}` : f.path;
    const tag = f.binary ? "binary" : f.created ? "new" : f.deleted ? "deleted" : "";
    const head = el("div", { class: "tool-card__file" }, [
      el("span", { class: "tool-card__file-path", text: name }),
      ...(tag ? [el("span", { class: "tool-card__file-tag", text: tag })] : []),
      ...(typeof f.added === "number" ? [el("span", { class: "tool-card__file-stat" }, [
        el("span", { class: "is-add", text: `+${f.added}` }), el("span", { class: "is-del", text: ` −${f.removed}` }),
      ])] : []),
    ]);
    if (onOpen && !f.deleted && !f.binary) {
      const open = el("button", { class: "tool-card__open", type: "button", title: `Open ${f.path}`, text: "Open" });
      open.addEventListener("click", () => onOpen(f.path));
      head.appendChild(open);
    }
    return el("div", { class: "tool-card__filediff" }, [head, ...(f.hunks?.length ? [renderDiff(f.hunks, f.path)] : [])]);
  }));
}

// renderCommand shows a Bash command highlighted as shell, with each
// heredoc body highlighted in its own language (the file it's written to,
// or the interpreter it feeds), set off from the shell around it.
function renderCommand(command) {
  const pre = el("pre", { class: "tool-card__command" });
  const parts = splitCommand(command);
  parts.forEach((part) => {
    const span = el("span", { class: part.body ? "cmd-heredoc" : "cmd-shell", text: part.text });
    if (part.body && part.path && part.write) span.title = part.path;
    pre.appendChild(span); // a heredoc is a block, so no newline goes between parts
    if (part.path) {
      deferHighlight(span, () => {
        const hi = highlightText(part.text, part.path);
        if (!hi) return;
        span.replaceChildren();
        hi.forEach((segs, k) => {
          if (k) span.appendChild(document.createTextNode("\n"));
          for (const s of segs) span.appendChild(s.cls ? el("span", { class: s.cls, text: s.text }) : document.createTextNode(s.text));
        });
      });
    }
  });
  return pre;
}

// createBashChanges keeps what the window's Bash calls changed in its
// checkout (/bash-changes, from the snapshots `mo snapshot` takes around
// each call). It's loaded when a session connects and after each Bash
// result: the snapshot after a command lands about when its result does,
// so a second load follows shortly after.
function createBashChanges() {
  let windowID = null;
  let etag = null;
  let changes = {};
  let timers = [];
  let gen = 0;
  const subs = new Set();
  // The last 50 diffs fetched: a card rebuilt after its transcript step was
  // released (transcript window) opens again without a request.
  const diffs = new Map(); // id -> Promise of the diff, oldest first
  const base = () => `/api/sessions/${encodeURIComponent(windowID)}/bash-changes`;

  async function load() {
    if (!windowID) return;
    const g = gen;
    try {
      const res = await fetch(base(), { headers: etag ? { "If-None-Match": etag } : {} });
      if (g !== gen || res.status === 304 || !res.ok) return;
      etag = res.headers.get("ETag");
      changes = await res.json();
      for (const fn of subs) fn();
    } catch (_) { /* offline: try again on the next result */ }
  }

  return {
    setWindow(id) {
      windowID = id;
      etag = null;
      changes = {};
      diffs.clear();
      gen++;
      timers.forEach(clearTimeout);
      load();
    },
    // refresh is debounced: replaying a backlog fills many Bash cards at once.
    refresh() {
      timers.forEach(clearTimeout);
      timers = [setTimeout(load, 300), setTimeout(load, 1800)];
    },
    get: (id) => changes[id] || null,
    all: () => changes,
    subscribe: (fn) => subs.add(fn),
    diff(id) {
      const hit = diffs.get(id);
      if (hit) {
        diffs.delete(id);
        diffs.set(id, hit);
        return hit;
      }
      const p = (async () => {
        const res = await fetch(`${base()}/${encodeURIComponent(id)}`);
        if (!res.ok) throw new Error((await res.text()) || res.statusText);
        return res.json();
      })();
      p.catch(() => { if (diffs.get(id) === p) diffs.delete(id); }); // a failure isn't kept
      diffs.set(id, p);
      if (diffs.size > 50) diffs.delete(diffs.keys().next().value);
      return p;
    },
  };
}

// navGroups groups the state file's live sessions by project for the left
// nav, keeping state-file order; external (stray) sessions come last.
function navGroups(projects) {
  const groups = [];
  const byKey = new Map();
  const rows = (projects || []).filter((p) => p.window_id && p.session_id);
  for (const p of [...rows.filter((p) => p.section !== "external"), ...rows.filter((p) => p.section === "external")]) {
    // Concurrent siblings are named "proj [2]" — group them under "proj".
    const key = p.section === "external" ? "External" : (p.parent || p.name.replace(/ \[\d+\]$/, ""));
    let g = byKey.get(key);
    if (!g) {
      g = { project: key, items: [] };
      byKey.set(key, g);
      groups.push(g);
    }
    g.items.push(p);
  }
  return groups;
}

// isAgentTool is true for the tool that spawns a subagent (named "Task"
// in older Claude Code versions).
function isAgentTool(name) {
  return name === "Agent" || name === "Task";
}

// transcriptGhost is the loading skeleton for a transcript: a prompt, the
// reply's lines, a tool card, another prompt and reply, sitting at the bottom
// as the real transcript will. Like the Overview's, it fades in after 150ms,
// so a quick switch never flashes it.
function transcriptGhost() {
  const prompt = (w) => el("div", { class: "msg-user ghost-user" }, [el("span"), bone(w, 14)]);
  const reply = (ws) => el("div", { class: "msg-assistant" }, ws.map((w) => bone(w, 14)));
  const tool = () => el("div", { class: "ghost-tool" }, [bone("54px", 12), bone("min(260px, 50%)", 12)]);
  return skelWrap("chat-transcript__inner transcript-ghost", "Loading the conversation…", [
    prompt("min(380px, 60%)"),
    reply(["92%", "86%", "58%"]),
    tool(),
    reply(["74%"]),
    prompt("min(220px, 40%)"),
    reply(["88%", "95%", "80%", "42%"]),
  ]);
}

// createTranscriptView renders a session's JSONL lines (as streamed by
// /api/transcript or a subagent's transcript stream) into container,
// following the conversation tree's active branch. scrollEl is the
// element that scrolls. opts.userLabel names who wrote user turns
// ("You" by default); opts.onToolCard(entry, block) is called for every
// tool card it creates, so the caller can decorate it. With
// opts.onOpenFile(absPath), file tools (Read/Edit/Write/…) get an "Open"
// button that calls it; opts.onOpenDiff(path) opens a repo-relative path
// from a diff a command printed or made. opts.bashChanges (createBashChanges)
// gives Bash cards the change their command made to the checkout.
// opts.toolImageURL(toolUseID, i) is where a tool result's i'th image can be
// fetched (the stream leaves image data out); without it the card names the
// image instead.
function createTranscriptView(container, scrollEl, opts = {}) {
  const transcript = container;
  const transcriptScroll = scrollEl;
  const userLabel = opts.userLabel || "You";
  // The conversation is a tree (parentUuid links): an edited or resubmitted
  // prompt leaves the old branch in the file. Only the active branch — the
  // chain from the newest line back to the root — is shown, like Claude
  // Code itself. nodes holds every line's parent (forwarded messages and
  // the backend's "link" stubs for lines it doesn't send); messages keeps
  // the renderable ones in arrival order for re-rendering on a branch switch.
  const nodes = new Map(); // uuid -> parent uuid (or null); doubles as the reconnect dedupe
  let messages = [];
  let leaf = null;
  const toolCards = new Map(); // tool_use_id -> {card, body, ...} — persists across messages
  let previewed = null; // the toolCards entry currently auto-opened by previewToolCard
  let previewedId = null; // its tool_use id, kept while its step is released
  const cardOpen = new Map(); // tool_use_id -> open, for cards toggled by hand
  const results = new Map(); // tool_use_id -> {block, toolUseResult}: every result seen, for cards built later
  // sink is where the renderers append rows: the step being rendered.
  let sink = transcript;
  if (opts.bashChanges) opts.bashChanges.subscribe(() => withPin(() => toolCards.forEach(applyBashChange)));

  // Auto-scroll only follows new content if the viewport was already pinned
  // to the bottom — if you've scrolled up to read something, new messages
  // (or a tool card expanding) must never yank you back down.
  function isPinned() {
    if (hi < steps.length) return false; // the bottom isn't even mounted
    return transcriptScroll.scrollHeight - transcriptScroll.scrollTop - transcriptScroll.clientHeight < 40;
  }
  function scrollToBottom() {
    stuck = true;
    requestAnimationFrame(() => { transcriptScroll.scrollTop = transcriptScroll.scrollHeight; });
  }
  function withPin(fn) {
    if (batching) { fn(); return; } // endBatch scrolls once; isPinned would force a layout per line
    const pinned = isPinned();
    fn();
    if (pinned) scrollToBottom();
  }

  // The backlog replays in one burst on every connect. Rendering it line by
  // line (a forced layout and a scroll each) is what made a long session
  // visibly "scroll down" on switch, so the replay is built with the
  // transcript out of layout and shown, already at the bottom, once the
  // server says it has caught up.
  // While the backlog streams in (seconds for a long session), a ghost of a
  // conversation stands in for the hidden transcript.
  // While batching, lines are only recorded; endBatch mounts the tail.
  let batching = false;
  let ghost = null;
  function beginBatch() {
    batching = true;
    transcript.style.display = "none";
    ghost?.remove();
    ghost = transcriptGhost();
    transcript.after(ghost);
  }
  function endBatch() {
    if (!batching) return;
    batching = false;
    ghost?.remove();
    ghost = null;
    transcript.style.display = "";
    mountTail(); // shown first, so followLateGrowth measures real heights
    transcriptScroll.scrollTop = transcriptScroll.scrollHeight;
    stuck = true;
    scrollToBottom(); // again after layout settles (images, late highlights)
  }

  // appendBubble adds one transcript row. images (user rows only) are data:
  // URLs shown as thumbnails under the text.
  // uuid (a prompt's transcript line) lets reveal() find the bubble.
  // segments (user rows) are the prompt with its pastes (envelopes.js);
  // queued marks a message Claude read in the middle of a turn.
  function appendBubble(kind, text, images = [], uuid = "", { segments = null, queued = false } = {}) {
    if (kind === "meta") {
      sink.appendChild(el("div", { class: "msg-system" }, [
        el("span", { class: "msg-system__text", text }),
        el("span", { class: "msg-system__rule" }),
      ]));
      return;
    }
    if (kind === "user") {
      const thumbs = images.map((src) => {
        const btn = el("button", { type: "button", class: "msg-user__image", "aria-label": "View image" }, [el("img", { src, alt: "" })]);
        btn.addEventListener("click", () => openImageViewer(src));
        return btn;
      });
      const parts = segments ? userSegments(segments) : text ? [document.createTextNode(text)] : [];
      sink.appendChild(el("div", { class: "msg-user", ...(uuid ? { "data-uuid": uuid } : {}) }, [
        el("span", { class: "msg-user__label", text: userLabel }),
        ...(parts.length ? [el("div", { class: "msg-user__text" }, parts)] : []),
        ...(thumbs.length ? [el("div", { class: "msg-user__images" }, thumbs)] : []),
        ...(queued ? [el("span", { class: "msg-user__tag", text: "read mid-turn" })] : []),
      ]));
      return;
    }
    sink.appendChild(el("div", { class: "msg-assistant" }, [renderMarkdown(text)]));
  }

  // Teammate colours (from the team config) mapped onto the MoMA palette.
  const TEAMMATE_COLORS = {
    blue: "var(--blue)", green: "var(--green)", yellow: "var(--yellow)", red: "var(--red)",
    purple: "#753BBD", orange: "#FF8F1C", pink: "#E93CAC", cyan: "#00AFD7",
  };

  // userSegments turns a prompt's segments into nodes: typed text as is,
  // each paste folded under "Pasted text · N lines".
  function userSegments(segments) {
    // A paste is a block of its own, so the line breaks around it (and at
    // either end of the prompt) would only add blank lines.
    const trimmed = segments.map((seg, i) => {
      if (seg.kind !== "text") return seg;
      let t = seg.text || "";
      if (i === 0) t = t.trimStart();
      else if (segments[i - 1].kind === "pasted") t = t.replace(/^[ \t]*\n/, "");
      if (i === segments.length - 1) t = t.trimEnd();
      else if (segments[i + 1].kind === "pasted") t = t.replace(/\n[ \t]*$/, "");
      return { kind: "text", text: t };
    }).filter((seg) => seg.kind !== "text" || seg.text);
    return trimmed.map((seg) => {
      if (seg.kind !== "pasted") return linkedText(seg.text);
      const n = seg.body ? seg.body.split("\n").length : 0;
      return el("details", { class: "msg-paste" }, [
        el("summary", { text: `Pasted text · ${n} line${n === 1 ? "" : "s"}` }),
        el("pre", { class: "msg-paste__body", text: seg.body }),
      ]);
    });
  }

  // appendFoldRow adds a collapsible row: a coloured square, a name, a one
  // line detail, and a body built by fill on first open.
  function appendFoldRow({ name, detail = "", color = "var(--ink-4)", extraClass = "", fill }) {
    const body = el("div", { class: "msg-teammate__body" });
    body.hidden = true;
    const action = el("span", { class: "tool-card__action", text: "Show" });
    const sq = el("span", { class: "tool-card__sq" });
    sq.style.background = color;
    const toggle = el("button", { class: "tool-card__toggle", type: "button" }, [
      sq,
      el("span", { class: "tool-card__name", text: name }),
      ...(detail ? [el("span", { class: "tool-card__detail", text: detail })] : []),
      action,
    ]);
    toggle.addEventListener("click", () => withPin(() => {
      if (body.hidden && !body.childNodes.length) fill(body);
      body.hidden = !body.hidden;
      action.textContent = body.hidden ? "Show" : "Hide";
    }));
    sink.appendChild(el("div", { class: `tool-card msg-teammate ${extraClass}`.trim() }, [toggle, body]));
  }

  const firstLine = (s) => (s || "").split("\n").map((l) => l.trim()).find(Boolean) || "";

  // appendTeammates renders each teammate message as a collapsible row —
  // the teammate, its summary, and the report as markdown on demand. An
  // idle notification is just a meta line.
  function appendTeammates(items) {
    for (const t of items) {
      let payload = null;
      try { payload = JSON.parse(t.body); } catch (_) { /* a markdown report */ }
      if (payload && payload.type === "idle_notification") {
        appendBubble("meta", `${t.id} is idle`);
        continue;
      }
      appendFoldRow({
        name: t.id, detail: t.summary, color: TEAMMATE_COLORS[t.color] || "var(--ink-4)",
        fill: (body) => { body.classList.add("msg-assistant"); body.appendChild(renderMarkdown(t.body)); },
      });
    }
  }

  // A message another Claude session sent this one (SendMessage between
  // sessions): who from, then the message, folded when long.
  const PEER_FOLD_LINES = 12;
  function appendPeer(d) {
    const body = el("div", { class: "msg-peer__body msg-assistant" }, [renderMarkdown(d.body || "")]);
    const card = el("div", { class: "msg-peer" }, [
      el("div", { class: "msg-peer__head" }, [
        el("span", { text: "From " }),
        el("strong", { text: d.name }),
        ...(d.mode ? [el("span", { text: ` · ${d.mode}` })] : []),
        ...(d.queued ? [el("span", { class: "msg-user__tag", text: "read mid-turn" })] : []),
      ]),
      body,
    ]);
    if ((d.body || "").split("\n").length > PEER_FOLD_LINES) {
      card.classList.add("is-folded");
      const more = el("button", { type: "button", class: "msg-peer__more", text: "Show all" });
      more.addEventListener("click", () => withPin(() => {
        const folded = card.classList.toggle("is-folded");
        more.textContent = folded ? "Show all" : "Show less";
      }));
      card.appendChild(more);
    }
    sink.appendChild(card);
  }

  const humanizeTag = (tag) => {
    const words = tag.replace(/[-_]+/g, " ").trim();
    return words.charAt(0).toUpperCase() + words.slice(1);
  };

  // appendDescribed renders one describeUserString / describeQueuedCommand
  // result.
  function appendDescribed(d, images = [], uuid = "") {
    switch (d.kind) {
      case "user":
        appendBubble("user", d.text, images, uuid, { segments: d.segments, queued: d.queued });
        return;
      case "meta":
        appendBubble("meta", d.text);
        return;
      case "teammates":
        appendTeammates(d.items);
        return;
      case "peer":
        appendPeer(d);
        return;
      case "agent":
        appendFoldRow({
          name: "Subagent report", detail: firstLine(d.body), color: "var(--blue)",
          fill: (body) => { body.classList.add("msg-assistant"); body.appendChild(renderMarkdown(d.body)); },
        });
        return;
      case "envelope":
        appendFoldRow({
          name: humanizeTag(d.tag), detail: firstLine(d.body),
          fill: (body) => {
            const attrs = Object.entries(d.attrs || {});
            if (attrs.length) {
              body.appendChild(el("div", { class: "msg-envelope__attrs" },
                attrs.map(([k, v]) => el("div", {}, [el("span", { class: "msg-envelope__key", text: `${k}: ` }), document.createTextNode(v)]))));
            }
            body.appendChild(el("pre", { class: "msg-paste__body", text: d.body }));
          },
        });
        return;
      default: // skip
    }
  }

  // seq orders cards by their place in the transcript (not by when they
  // were built), so a late change never previews an older card.
  function appendToolUse(block, cwd, seq) {
    const detail = toolSummaryDetail(block, cwd);
    const body = el("div", { class: "tool-card__body" });
    body.style.display = "none";
    const action = el("span", { class: "tool-card__action", text: "Show" });

    const toggle = el("button", { class: "tool-card__toggle", type: "button" }, [
      el("span", { class: "tool-card__sq" }),
      el("span", { class: "tool-card__name", text: block.name }),
      ...(detail ? [el("span", { class: "tool-card__detail" + (detail.mono ? " is-mono" : ""), text: detail.text })] : []),
      action,
    ]);
    const filePath = typeof block.input?.file_path === "string" ? block.input.file_path : null;
    let head = toggle;
    if (filePath && opts.onOpenFile) {
      const open = el("button", { class: "tool-card__open", type: "button", title: `Open ${filePath}`, text: "Open" });
      open.addEventListener("click", () => opts.onOpenFile(filePath));
      head = el("div", { class: "tool-card__head" }, [toggle, open]);
    }
    const card = el("div", { class: "tool-card" }, [head, body]);
    const entry = {
      card, body, action, name: block.name, rawInput: block.input, id: block.id, seq, historical: buildingHistory,
      input: block.name === "Bash" && typeof block.input?.command === "string"
        ? renderCommand(block.input.command)
        : el("pre", { text: JSON.stringify(block.input, null, 2) }),
    };
    toggle.addEventListener("click", () => {
      withPin(() => {
        // A click takes the card out of preview mode for good, so the next
        // preview doesn't collapse a card you chose to look at.
        if (previewed === entry) previewed = null;
        if (previewedId === entry.id) previewedId = null;
        const open = body.style.display === "none";
        cardOpen.set(entry.id, open); // kept when the step is released and rebuilt
        setCardOpen(entry, open);
      });
    });

    toolCards.set(block.id, entry);
    if (sink.cards) sink.cards.push(block.id);
    sink.appendChild(card);
    if (opts.onToolCard) opts.onToolCard(entry, block);
    // Its result may already be in: a step rendered after the fact.
    const r = results.get(block.id);
    if (r) fillToolResult(r.block, r.toolUseResult);
    // Rebuilt after a release: open as it was.
    if (entry.historical && entry.id === previewedId) {
      previewed = entry;
      setCardOpen(entry, true, true);
    }
    if (cardOpen.has(entry.id)) setCardOpen(entry, cardOpen.get(entry.id));
  }

  function setCardOpen(entry, open, preview = false) {
    entry.body.style.display = open ? "flex" : "none";
    if (open) highlightIfOpen(entry);
    entry.action.textContent = open ? "Hide" : "Show";
    entry.card.classList.toggle("is-preview", open && preview);
    entry.card.classList.toggle("is-open", open);
  }

  // highlightIfOpen highlights a card's deferred blocks a frame later, if
  // it's still open then: replaying a backlog previews (opens, then closes)
  // every diff in turn, and only the cards left open need the work.
  function highlightIfOpen(entry) {
    requestAnimationFrame(() => {
      if (entry.body.style.display !== "none") runHighlights(entry.body);
    });
  }

  // Like Claude Code's terminal, the most recent edit's diff (or command's
  // output) is shown open, in a height-capped preview, until a newer one
  // replaces it. A card you've toggled yourself is left alone.
  // A card built on scroll-up (historical) is never the newest: it never
  // takes the preview.
  function previewToolCard(entry) {
    if (entry.historical) return;
    if (previewed && previewed !== entry) setCardOpen(previewed, false);
    previewed = entry;
    previewedId = entry.id;
    setCardOpen(entry, true, true);
  }

  // applyBashChange shows what a finished Bash call changed in the
  // checkout: a +/− summary on the card, and the files' diffs, loaded
  // when the card first opens. The newest such card is previewed, like an
  // Edit's diff.
  function applyBashChange(entry) {
    if (entry.name !== "Bash" || !entry.filled || entry.change || !opts.bashChanges) return;
    const change = opts.bashChanges.get(entry.id);
    if (!change) return;
    entry.change = change;
    const t = bashChangeTotals(change);
    entry.card.classList.add("has-diff", "has-change");
    entry.action.before(el("span", {
      class: "tool-card__stat",
      title: change.overlaps ? `Ran alongside ${change.overlaps} other command${change.overlaps > 1 ? "s" : ""} that changed files: their changes show here too` : "",
    }, [
      el("span", { class: "is-add", text: `+${t.added}` }),
      el("span", { class: "is-del", text: ` −${t.removed}` }),
      el("span", { text: ` · ${t.files} file${t.files === 1 ? "" : "s"}${change.overlaps ? " · overlapping" : ""}` }),
    ]));
    const box = el("div", { class: "tool-card__files" }, [el("div", { class: "tool-card__loading", text: "Loading changes…" })]);
    entry.body.prepend(box);
    deferHighlight(box, async () => {
      try {
        const files = bashDiffFiles(await opts.bashChanges.diff(entry.id));
        withPin(() => {
          box.replaceWith(renderFileDiffs(files, opts.onOpenDiff));
          runHighlights(entry.body);
        });
      } catch (err) {
        box.replaceChildren(el("div", { class: "tool-card__loading", text: "Couldn't load the changes: " + err.message }));
      }
    });
    highlightIfOpen(entry);
    if (!previewed || previewed === entry || previewed.seq < entry.seq) previewToolCard(entry);
  }

  // toolImages is a tool result's images as thumbnails (a Read of a
  // screenshot). The stream leaves their data out, so each is fetched from
  // the server; the card's body is hidden while folded, and a lazy image
  // there isn't loaded until the card opens.
  function toolImages(block) {
    if (!opts.toolImageURL || !Array.isArray(block.content)) return [];
    const thumbs = block.content.filter((b) => b.type === "image" && b.source?.type === "omitted").map((b, i) => {
      const src = opts.toolImageURL(block.tool_use_id, i);
      const btn = el("button", { type: "button", class: "msg-user__image", "aria-label": "View image" }, [el("img", { loading: "lazy", src, alt: "" })]);
      btn.addEventListener("click", () => openImageViewer(src));
      return btn;
    });
    return thumbs.length ? [el("div", { class: "tool-card__images" }, thumbs)] : [];
  }

  function fillToolResult(block, toolUseResult) {
    const entry = toolCards.get(block.tool_use_id);
    // A result for a tool_use we never saw (e.g. truncated backlog), or one
    // whose card isn't built: dropped (the card fills itself when built).
    if (!entry || entry.resulted) return;
    entry.resulted = true;
    const { card, body } = entry;

    if (block.is_error || (toolUseResult && typeof toolUseResult === "object" && toolUseResult.toolDenialKind)) {
      card.classList.add("is-error");
    }

    // An answered question shows its answers even while folded; opening
    // it lists every option with the picks marked.
    if (entry.name === "AskUserQuestion" && !block.is_error) {
      const qa = questionAnswers(entry.rawInput, toolUseResult);
      if (qa) {
        card.insertBefore(renderAnswerSummary(qa), body);
        body.appendChild(renderAnswerDetail(qa));
        return;
      }
    }

    const tur = toolUseResult && typeof toolUseResult === "object" ? toolUseResult : null;
    const path = tur && typeof tur.filePath === "string" ? tur.filePath : null;
    if (tur?.structuredPatch?.length) {
      body.appendChild(renderDiff(tur.structuredPatch, path));
      previewToolCard(entry);
      return;
    }
    // A Write that creates a file carries an empty structuredPatch: show
    // its content as added lines.
    if (tur?.type === "create" && typeof tur.content === "string" && !block.is_error) {
      body.appendChild(renderAdded(tur.content, path));
      previewToolCard(entry);
      return;
    }

    const text = typeof toolUseResult === "string"
      ? toolUseResult
      : toolUseResult?.status === "async_launched"
        ? "Running in the background."
        : typeof block.content === "string"
          ? block.content
          : isAgentTool(entry.name) && Array.isArray(block.content)
            ? block.content.filter((b) => b.type === "text").map((b) => b.text).join("\n\n")
            // A Read of an image: transcript.go drops the image data, so name it.
            : Array.isArray(block.content) && block.content.some((b) => b.type === "image")
              ? block.content.map((b) => b.type === "image" ? `Image (${b.source?.media_type || "unknown type"})` : b.text || "").filter(Boolean).join("\n\n")
              : JSON.stringify(block.content);

    // A command whose output is a diff (git diff, git show) shows it as one.
    const diffs = entry.name === "Bash" ? parseUnifiedDiff(text) : null;
    if (diffs) {
      card.classList.add("has-diff");
      body.appendChild(renderFileDiffs(diffs, opts.onOpenDiff));
    }
    body.appendChild(el("div", { class: "tool-card__field" }, [
      el("span", { class: "tool-card__field-label", text: "Input" }),
      entry.input,
    ]));
    body.appendChild(el("div", { class: "tool-card__field is-output" }, [
      el("span", { class: "tool-card__field-label", text: "Output" }),
      ...toolImages(block),
      el("pre", { text }),
    ]));
    if (entry.name === "Bash" && (text.trim() || diffs)) previewToolCard(entry);
    if (entry.name === "Bash") {
      entry.filled = true;
      applyBashChange(entry);
      if (!entry.change && opts.bashChanges) opts.bashChanges.refresh();
    }
  }

  // renderMessage draws msg's rows into sink. index is msg's place in
  // messages (transcript order). Tool results aren't drawn here: a card
  // fills itself from results when it's built, and fillLiveResults fills
  // the cards already built when a result arrives.
  function renderMessage(msg, index) {
    if (msg.type === "assistant") {
      const content = msg.message?.content || [];
      for (const [k, block] of content.entries()) {
        if (block.type === "text") appendBubble("assistant", block.text);
        else if (block.type === "tool_use") appendToolUse(block, msg.cwd, index + k / 1000);
        // thinking blocks: skipped — empty in practice, nothing to show
      }
      return;
    }

    // A message Claude read in the middle of a turn (transcript.go forwards
    // only queued_command attachments).
    if (msg.type === "attachment") {
      const d = describeQueuedCommand(msg.attachment);
      if (d) appendDescribed(d, [], msg.uuid);
      return;
    }

    if (msg.type === "system") {
      const text = describeSystem(msg);
      if (text) appendBubble("meta", text);
      return;
    }

    if (msg.type === "user") {
      const content = msg.message?.content;
      if (typeof content === "string") {
        appendDescribed(describeUserString(msg, content), [], msg.uuid);
        return;
      }
      // A prompt with pasted images is an array of text + image blocks.
      const text = (content || []).filter((b) => b.type === "text").map((b) => b.text).join("\n");
      const images = (content || []).map(imageSrc).filter(Boolean);
      if (!text && !images.length) return;
      appendDescribed(describeUserString(msg, text), images, msg.uuid);
    }
  }

  // imageSrc turns an image block into a data: URL, for the image types
  // Claude Code attaches only (an SVG data: URL could carry script).
  function imageSrc(block) {
    const src = block.type === "image" && block.source;
    if (!src || src.type !== "base64" || !ATTACHABLE_TYPES.includes(src.media_type)) return null;
    if (typeof src.data !== "string" || !/^[A-Za-z0-9+/=]+$/.test(src.data)) return null;
    return `data:${src.media_type};base64,${src.data}`;
  }

  // steps are the indexes into messages of the active branch's rows
  // (transcript-window-model.js); each renders into its own wrapper, a
  // display: contents div, so a step's rows can be built or removed at once.
  // Only steps[lo…hi) are mounted: the tail, plus what scrolling loaded.
  // Scrolling away releases steps again, so the DOM stays bounded.
  let steps = [];
  let stepRows = []; // estimateRows of each step
  let lo = 0;
  let hi = 0;
  let unseen = 0; // rows that arrived while the bottom wasn't mounted
  // steps[unseenFrom…] arrived while the bottom wasn't mounted. They're
  // built as live lines (they may take the preview), not as history.
  let unseenFrom = Infinity;
  let buildingHistory = false; // renderStep is building steps away from the live end
  // Chrome and Firefox keep what's on screen in place when rows are built
  // above it (scroll anchoring), including a screenshot that decodes late.
  // Safari has no scroll anchoring: there keepAbove shifts the position by
  // hand, and nothing must anchor on top of that.
  const browserAnchors = typeof CSS !== "undefined" && CSS.supports("overflow-anchor", "auto");
  if (!browserAnchors) transcriptScroll.style.overflowAnchor = "none";

  // "Jump to latest", while the bottom of the conversation isn't mounted
  // (scrolled far up, or revealing an old turn).
  const latestBtn = el("button", { type: "button", class: "t-latest__btn" });
  const latest = el("div", { class: "t-latest" }, [latestBtn]);
  latest.hidden = true;
  latestBtn.addEventListener("click", () => {
    mountTail();
    transcriptScroll.scrollTop = transcriptScroll.scrollHeight;
    stuck = true;
  });
  transcript.after(latest);
  function renderLatest() {
    latest.hidden = hi >= steps.length;
    latestBtn.textContent = unseen ? `${unseen} new · Jump to latest ↓` : "Jump to latest ↓";
  }

  function renderStep(index) {
    const wrap = el("div", { class: "t-step" });
    wrap.cards = []; // tool_use ids of its cards, dropped from toolCards on release
    sink = wrap;
    try {
      renderMessage(messages[index], index);
    } finally {
      sink = transcript;
    }
    return wrap;
  }

  // appendStep adds a live line's step at the bottom: drawn if the bottom
  // is mounted, else counted on "Jump to latest".
  function appendStep(index) {
    const atEnd = hi === steps.length;
    steps.push(index);
    stepRows.push(estimateRows(messages[index]));
    if (atEnd) {
      transcript.appendChild(renderStep(index));
      hi = steps.length;
    } else {
      unseen += stepRows[stepRows.length - 1];
      unseenFrom = Math.min(unseenFrom, steps.length - 1);
      renderLatest();
    }
  }

  // mount renders steps[from…to), replacing whatever was mounted. history
  // (a range away from the end) builds them as history: none of its cards
  // takes the preview.
  function mount(from, to, history = false) {
    cancelBuild();
    transcript.replaceChildren();
    toolCards.clear();
    previewed = null;
    lo = from;
    hi = to;
    const frag = document.createDocumentFragment();
    buildingHistory = history;
    try {
      for (let k = lo; k < hi; k++) frag.appendChild(renderStep(steps[k]));
    } finally {
      buildingHistory = false;
    }
    const added = [...frag.children];
    transcript.appendChild(frag);
    if (!browserAnchors) followLateGrowth(added); // a screenshot decoding above the bottom
    if (hi === steps.length) unseen = 0;
    unseenFrom = Infinity;
    renderLatest();
  }

  // mountTail renders the active branch's last TRANSCRIPT_WINDOW.tailRows
  // rows.
  function mountTail() {
    steps = stepsFor(messages, activeChain(nodes, leaf));
    stepRows = steps.map((i) => estimateRows(messages[i]));
    mount(tailStart(stepRows, TRANSCRIPT_WINDOW.tailRows), steps.length);
  }

  // dropCards forgets the cards of released step wrappers.
  function dropCards(wraps) {
    for (const w of wraps) {
      for (const id of w.cards) {
        const entry = toolCards.get(id);
        if (entry && entry.card.parentNode === w) {
          toolCards.delete(id);
          if (previewed === entry) previewed = null;
        }
      }
    }
  }

  // Building steps happens in idle slices into a fragment, inserted in one
  // go: building 150 rows at once was a 50–60 ms task on a desktop. build is
  // the one in progress, steps[from…to) built up to k, above the mounted
  // ones (up) or below them (down). buildGen cancels it on a remount.
  let build = null;
  let buildGen = 0;

  function startBuild(rows, up) {
    const from = up ? chunkBefore(stepRows, lo, rows) : hi;
    const to = up ? lo : chunkAfter(stepRows, hi, rows);
    build = { up, from, to, k: from, frag: document.createDocumentFragment(), gen: ++buildGen };
    scheduleSlice();
  }

  function cancelBuild() {
    build = null;
    buildGen++;
  }

  // buildSome renders steps of the build until the deadline (a time from
  // performance.now(), or Infinity), and reports whether it's complete.
  function buildSome(deadline) {
    try {
      while (build.k < build.to && performance.now() < deadline) {
        buildingHistory = build.k < unseenFrom;
        build.frag.appendChild(renderStep(steps[build.k]));
        build.k++;
      }
    } finally {
      buildingHistory = false;
    }
    return build.k >= build.to;
  }

  function scheduleSlice() {
    const gen = buildGen;
    const run = (deadline) => {
      if (!build || build.gen !== gen) return;
      if (buildSome(deadline)) insertBuild(false);
      else scheduleSlice();
    };
    if (typeof requestIdleCallback === "function") {
      requestIdleCallback((d) => run(performance.now() + Math.max(4, d.timeRemaining())), { timeout: 100 });
    } else {
      setTimeout(() => run(performance.now() + 6), 0);
    }
  }

  // finishBuild completes the build now (the reader is at its edge).
  function finishBuild() {
    if (!build) return;
    buildSome(Infinity);
    insertBuild(true);
  }

  // insertBuild puts a complete build in place. Without browser anchoring
  // the shift an insert above needs would stop a momentum scroll on iOS, so
  // it waits for the scroll to settle unless urgent.
  function insertBuild(urgent) {
    if (!build || build.k < build.to) return;
    if (build.up && !urgent && !browserAnchors && scrolling) return; // settleScroll inserts it
    const { frag, from, to, up } = build;
    build = null;
    if (up) {
      const added = [...frag.children];
      keepAbove(() => transcript.prepend(frag), added);
      lo = from;
    } else {
      transcript.appendChild(frag);
      hi = to;
      if (hi === steps.length) {
        unseen = 0;
        unseenFrom = Infinity;
      }
      renderLatest();
    }
    lastTop = transcriptScroll.scrollTop; // the shift isn't the reader's scroll
    queueCheck();
  }

  // keepAbove runs change, which adds or removes rows above the viewport,
  // keeping what's on screen in place. Browser anchoring does this, except
  // at the very top (there's nothing above to anchor to). added are the
  // step wrappers change inserts.
  function keepAbove(change, added = []) {
    if (browserAnchors && transcriptScroll.scrollTop > 0) {
      change();
      return;
    }
    const before = transcriptScroll.scrollHeight;
    change();
    transcriptScroll.scrollTop += transcriptScroll.scrollHeight - before;
    if (!browserAnchors) followLateGrowth(added);
  }

  // followLateGrowth (no browser anchoring) keeps the position while rows
  // just built above the viewport finish sizing: a pasted screenshot
  // decodes after the shift above was measured.
  function followLateGrowth(wrappers) {
    const rows = wrappers.flatMap((w) => [...w.children]);
    if (!rows.length || typeof ResizeObserver === "undefined") return;
    const sizes = new Map(rows.map((r) => [r, r.offsetHeight]));
    const ro = new ResizeObserver(() => {
      const top = transcriptScroll.getBoundingClientRect().top;
      let delta = 0;
      for (const [r, h] of sizes) {
        if (!r.isConnected) continue;
        const now = r.offsetHeight;
        if (now === h) continue;
        sizes.set(r, now);
        if (r.getBoundingClientRect().bottom <= top + (now - h)) delta += now - h;
      }
      if (delta) transcriptScroll.scrollTop += delta;
    });
    for (const r of rows) ro.observe(r);
    setTimeout(() => ro.disconnect(), 5000);
  }

  // release removes steps far from the viewport (planRelease), unless
  // they hold a text selection or focus.
  let lastRelease = 0;
  function release() {
    lastRelease = performance.now();
    const view = transcriptScroll.clientHeight;
    const wraps = transcript.children; // the mounted steps, in order (lo…hi)
    if (!view || wraps.length !== hi - lo) return;
    const top = transcriptScroll.getBoundingClientRect().top;
    const box = (i) => {
      const w = wraps[i];
      const first = w.firstElementChild;
      const last = w.lastElementChild;
      if (!first) return { top: Infinity, bottom: -Infinity }; // drew nothing: never decides
      return { top: first.getBoundingClientRect().top - top, bottom: last.getBoundingClientRect().bottom - top };
    };
    const plan = planRelease({ rows: stepRows.slice(lo, hi), box, viewTop: 0, viewBottom: view, viewport: view });
    const sel = window.getSelection ? window.getSelection() : null;
    const busy = (w) => w.contains(document.activeElement) || (sel && sel.rangeCount > 0 && sel.containsNode(w, true));
    let above = 0;
    while (above < plan.above && !busy(wraps[above])) above++;
    let below = 0;
    while (below < plan.below && !busy(wraps[wraps.length - 1 - below])) below++;
    if (above) {
      const gone = [...wraps].slice(0, above);
      keepAbove(() => gone.forEach((w) => w.remove()));
      dropCards(gone);
      lo += above;
    }
    if (below) {
      const gone = [...wraps].slice(wraps.length - below);
      gone.forEach((w) => w.remove());
      dropCards(gone);
      hi -= below;
      renderLatest();
    }
    if (above || below) lastTop = transcriptScroll.scrollTop;
  }

  // Scroll speed (px/ms, upward positive) lets a fling load further
  // ahead; it drops to 0 when scrolling stops.
  let speed = 0;
  let lastTop = 0;
  let lastScrollAt = 0;
  let scrolling = false;
  let settleTimer = 0;

  function settleScroll() {
    clearTimeout(settleTimer);
    scrolling = false;
    speed = 0;
    if (build && build.k >= build.to) insertBuild(false);
    if (!build) release();
    queueCheck();
  }

  // checkWindow decides, once a frame at most, whether to build steps
  // above or below the mounted ones, and now and then whether to release.
  let windowFrame = 0;
  function queueCheck() {
    if (!windowFrame) windowFrame = requestAnimationFrame(checkWindow);
  }
  function checkWindow() {
    windowFrame = 0;
    if (batching) return;
    const view = transcriptScroll.clientHeight;
    if (!view) return; // hidden (a closed dialog, the Overview)
    const distTop = transcriptScroll.scrollTop;
    const distBottom = transcriptScroll.scrollHeight - distTop - view;
    if (build) {
      if (loadIsUrgent(build.up ? distTop : distBottom, view)) finishBuild();
      return;
    }
    const avgRow = avgRowPx();
    const upRows = lo > 0 ? planLoad({ distTop, viewport: view, speed, avgRow }) : 0;
    const downRows = hi < steps.length ? planLoad({ distTop: distBottom, viewport: view, speed: -speed, avgRow }) : 0;
    if (upRows && (!downRows || distTop <= distBottom)) {
      startBuild(upRows, true);
      if (loadIsUrgent(distTop, view)) finishBuild();
    } else if (downRows) {
      startBuild(downRows, false);
      if (loadIsUrgent(distBottom, view)) finishBuild();
    } else if (performance.now() - lastRelease > 250) {
      release();
    }
  }

  // avgRowPx is the mounted rows' average height.
  function avgRowPx() {
    let n = 0;
    for (let k = lo; k < hi; k++) n += stepRows[k];
    return n ? transcript.offsetHeight / n : 0;
  }

  // At the bottom, stay there while rows finish sizing (a screenshot
  // decoding, a diff opening): stuck is whether the reader was there at
  // their last scroll.
  let stuck = true;
  if (typeof ResizeObserver !== "undefined") {
    new ResizeObserver(() => {
      if (stuck && !batching && hi === steps.length) transcriptScroll.scrollTop = transcriptScroll.scrollHeight;
    }).observe(transcript);
  }

  transcriptScroll.addEventListener("scroll", () => {
    const now = performance.now();
    const top = transcriptScroll.scrollTop;
    // Only the reader scrolling up unsticks: content growing under a
    // pending scroll event leaves scrollTop where it was.
    if (isPinned()) stuck = true;
    else if (top < lastTop - 1) stuck = false;
    speed = scrollSpeed(speed, lastTop - top, now - lastScrollAt);
    lastTop = top;
    lastScrollAt = now;
    scrolling = true;
    clearTimeout(settleTimer);
    settleTimer = setTimeout(settleScroll, 150);
    queueCheck();
  }, { passive: true });
  transcriptScroll.addEventListener("scrollend", settleScroll);

  // fillLiveResults records msg's tool results and fills the cards already
  // built for them.
  function fillLiveResults(msg) {
    for (const r of toolResultsOf(msg)) {
      results.set(r.id, r);
      fillToolResult(r.block, r.toolUseResult);
    }
  }

  function onLine(msg) {
    if (!msg.uuid) {
      if (msg.type === "link" || msg.type === "queue-operation") return;
      messages.push(msg);
      const index = messages.length - 1;
      if (batching) {
        for (const r of toolResultsOf(msg)) results.set(r.id, r);
        return;
      }
      withPin(() => {
        fillLiveResults(msg);
        if (estimateRows(msg)) appendStep(index);
      });
      return;
    }
    if (nodes.has(msg.uuid)) return; // replayed by an EventSource reconnect
    const parent = parentOf(msg);
    nodes.set(msg.uuid, parent);
    const isLink = msg.type === "link";
    if (!isLink) messages.push(msg);
    const index = messages.length - 1;

    if (batching) {
      // Only recorded: endBatch mounts the tail of the branch.
      for (const r of toolResultsOf(msg)) results.set(r.id, r);
      if (leaf === null || parent === leaf || !isToolResultOnly(msg)) leaf = msg.uuid;
      return;
    }
    if (leaf === null || parent === leaf) {
      // Continues the active branch.
      leaf = msg.uuid;
      if (!isLink) {
        withPin(() => {
          fillLiveResults(msg);
          if (estimateRows(msg)) appendStep(index);
        });
      }
    } else if (isToolResultOnly(msg)) {
      // A parallel tool call's result hangs off an earlier assistant line;
      // it fills that call's card without moving the branch.
      withPin(() => fillLiveResults(msg));
    } else {
      // A new branch (edited/resubmitted prompt, rewind): show it instead.
      leaf = msg.uuid;
      for (const r of toolResultsOf(msg)) results.set(r.id, r);
      withPin(mountTail);
    }
  }

  function clear() {
    batching = false;
    ghost?.remove();
    ghost = null;
    transcript.style.display = "";
    nodes.clear();
    messages = [];
    leaf = null;
    toolCards.clear();
    results.clear();
    steps = [];
    stepRows = [];
    lo = 0;
    hi = 0;
    unseen = 0;
    unseenFrom = Infinity;
    cancelBuild();
    renderLatest();
    previewed = null;
    previewedId = null;
    cardOpen.clear();
    transcript.replaceChildren();
  }

  // reveal scrolls to the prompt with transcript line uuid and flashes it.
  // It's false when that prompt isn't on the branch shown. A prompt outside
  // the mounted steps gets the steps around it mounted instead.
  function reveal(uuid) {
    const k = steps.findIndex((i) => messages[i].uuid === uuid);
    if (k < 0) return false;
    if (k < lo || k >= hi) {
      const r = revealRange(stepRows, k, TRANSCRIPT_WINDOW.chunkRows);
      mount(r.from, r.to, true);
      stuck = false;
    }
    const node = [...transcript.querySelectorAll(".msg-user[data-uuid]")].find((n) => n.dataset.uuid === uuid);
    if (!node) return false;
    node.scrollIntoView({ block: "center" });
    node.classList.remove("is-flash");
    void node.offsetWidth; // restart the animation
    node.classList.add("is-flash");
    clearTimeout(node.flashTimer);
    node.flashTimer = setTimeout(() => node.classList.remove("is-flash"), 1600);
    return true;
  }

  return { onLine, clear, beginBatch, endBatch, withPin, scrollToBottom, toolCards, reveal };
}

function main() {
  const transcript = document.getElementById("transcript");
  const transcriptScroll = document.getElementById("transcript-scroll");
  const chatTitle = document.getElementById("chat-title");
  const chatMeta = document.getElementById("chat-meta");
  const statusBadge = document.getElementById("status-badge");
  const composer = document.getElementById("composer");
  const promptInput = document.getElementById("prompt-input");
  const sendNowBtn = document.getElementById("send-now-btn");
  const sendBtn = document.getElementById("send-btn");
  const sendError = document.getElementById("send-error");
  const attachments = createAttachments({
    strip: document.getElementById("attachments"),
    button: document.getElementById("attach-btn"),
    pasteTarget: promptInput,
    dropTarget: composer.closest(".chat-footer"),
    getWindowID: () => windowID,
    onChange: () => saveStoredDraft(),
    onError: (msg) => { sendError.textContent = msg; },
  });
  const permissionBanner = document.getElementById("permission-banner");
  const startupBanner = document.getElementById("startup-banner");
  const questionBanner = document.getElementById("question-banner");
  const chatNotice = document.getElementById("chat-notice");
  const stopBtn = document.getElementById("stop-btn");
  const sessionNav = document.getElementById("session-nav");
  const usageBox = document.getElementById("usage");
  const shell = document.getElementById("chat-shell");
  const filesEl = document.getElementById("files-pane");
  // The Overview tab opens branch diffs as editor tabs and jumps to turns
  // in the transcript; editor and view are defined below by the time a
  // click can happen. It reads prompts the way the transcript does.
  // insertMention adds a reference (a commit, a function) at the cursor in
  // the message box.
  function insertMention(text) {
    const { selectionStart: start, selectionEnd: end, value } = promptInput;
    const before = value.slice(0, start);
    const insert = (before && !/\s$/.test(before) ? " " : "") + text + " ";
    promptInput.value = before + insert + value.slice(end);
    promptInput.setSelectionRange(start + insert.length, start + insert.length);
    promptInput.dispatchEvent(new Event("input"));
    editor.showChat();
    promptInput.focus();
  }
  const inspectorEl = document.getElementById("inspector");
  const overview = createOverview(document.getElementById("overview-panel"), {
    onOpenDiff: (path, kind, line, hash) => editor.reveal(path, line, kind, hash),
    onOpenFile: (path, line) => editor.reveal(path, line, "file"),
    reviewList: (box) => reviewQueue.review(box),
    // While the Overview shows, the left rail holds its inspector.
    onVisible: (v) => {
      shell.classList.toggle("is-overview", v);
      inspectorEl.hidden = !v;
      filesPane.setOverview(v ? reviewQueue : null);
    },
    onMention: insertMention,
    // The × after "Selected (N)": through the Git log, which owns the selection.
    onClearSelection: () => filesPane.clearSelection(),
    describeUser: describeUserString,
    revealTurn: (uuid) => {
      editor.showChat();
      requestAnimationFrame(() => view.reveal(uuid));
    },
    strip: document.getElementById("overview-strip"),
    onShowOverview: () => editor.showOverview(),
    // Puts a prompt in the message box without sending it.
    onDraftPrompt: (text) => {
      editor.showChat();
      setPrompt(text);
      promptInput.focus();
    },
  });
  const editor = createEditorTabs({
    strip: document.getElementById("editor-tabs"),
    chatPanel: document.getElementById("chat-panel"),
    editorPanel: document.getElementById("editor-panel"),
    overview,
    diffKind: () => overview.diffKind(),
    onShowInOverview: (path) => { editor.showOverview(); overview.showFile(path); },
    onUseNote: insertMention,
  });
  const rails = createRails(shell);
  // Selecting something in the Overview (e.g. a Review row) shows it in the
  // inspector, which the Files overlay would cover. The nav overlay holds
  // the inspector, so it stays.
  overview.selection.subscribe((what) => { if (what === "select" && overview.selection.current()) rails.closeOverlay("files"); });
  createInspector(inspectorEl, overview);
  const reviewQueue = createReviewQueue(overview);
  const syncPanel = createSyncPanel(document.getElementById("sync-panel"), {
    onRail: (mark) => rails.setSync(mark, mark ? syncIcon() : null),
  });
  const filesPane = createFilesPane(filesEl, {
    onCount: rails.setCount,
    // On a phone the Files panel is an overlay: opening something closes it.
    onOpen: (path) => { rails.closeOverlay(); editor.open(path, "file"); },
    onOpenDiff: (path) => { rails.closeOverlay(); editor.open(path, "diff"); },
    onOpenCommitFile: (hash, path) => { rails.closeOverlay(); editor.open(path, "commit", hash); },
    onMention: insertMention,
    onSelectionChange: (sel) => overview.setSelection(sel),
    onShowSelection: (sel) => {
      rails.closeOverlay();
      overview.showSelection(sel);
      editor.showOverview();
    },
  });
  const drawer = createTerminalDrawer(document.getElementById("term-drawer"));
  const spinner = createSpinner(document.getElementById("spinner"));
  const modeChipRoot = document.getElementById("mode-chip");
  // A dialog Claude Code draws over its prompt box (the trust prompt, "Teach
  // auto mode about your environment?", /config…) has the keyboard, so a
  // prompt typed here is refused by the server rather than sent blind. The
  // status can still read idle, so without this the composer looks ready and
  // sending appears to do nothing. The permission and question states have
  // their own banners, which say the same thing better.
  const dialogBanner = document.getElementById("dialog-banner");
  let dialogBlocked = false;
  let bannerStatus = "none";
  function renderDialogBanner() {
    const own = bannerStatus === "permission" || bannerStatus === "question";
    dialogBanner.style.display = dialogBlocked && !own ? "flex" : "none";
  }
  // A dialog over the prompt box may be a slash-command menu (/model,
  // /config, …): while one is up, watch Claude's screen for it so the
  // banner can offer it in the browser.
  const dialogBannerText = document.getElementById("dialog-banner-text");
  const dialogBannerDefault = dialogBannerText.textContent;
  const menuOpenBtn = document.getElementById("menu-open");
  const menuDialog = createMenuDialog({ send: (payload) => menuWatcher.send(payload) });
  // A bare "/command" just sent may be about to draw a menu: look for one
  // for a few seconds (the footer poll can lag) and open it when it shows.
  let menuAutoOpenUntil = 0;
  let menuExpectTimer = null;
  function expectMenu() {
    menuAutoOpenUntil = Date.now() + 4000;
    menuWatcher.setActive(true);
    clearTimeout(menuExpectTimer);
    menuExpectTimer = setTimeout(() => {
      menuAutoOpenUntil = 0;
      menuWatcher.setActive(dialogBlocked);
    }, 4500);
  }
  const menuWatcher = createMenuWatcher((menu) => {
    if (menu && Date.now() < menuAutoOpenUntil) {
      menuAutoOpenUntil = 0;
      if (!menuDialog.isOpen()) menuDialog.open(menu);
    }
    menuOpenBtn.hidden = !menu;
    dialogBannerText.textContent = menu
      ? `A menu is open in Claude's terminal${menu.title ? ": " + menu.title : ""}.`
      : dialogBannerDefault;
    if (menu) menuDialog.update(menu);
    else menuDialog.close();
  }, (msg) => menuDialog.note(msg));
  menuOpenBtn.addEventListener("click", () => {
    const menu = menuWatcher.current();
    if (menu) menuDialog.open(menu);
  });
  const modeChip = createModeChip(modeChipRoot, composer,
    (msg) => { sendError.textContent = msg; },
    (blocked) => { dialogBlocked = blocked; menuWatcher.setActive(blocked); renderDialogBanner(); });
  const bashChanges = createBashChanges();
  bashChanges.subscribe(() => overview.setBashChanges(bashChanges.all()));
  const onOpenDiff = (path) => editor.open(path, "diff");
  // A subagent's Bash calls are recorded under the session that spawned it.
  const subagents = createSubagents(document.getElementById("agent-strip"), { bashChanges, onOpenDiff });
  // Paths in tool cards (and the permission banner) are absolute; editor
  // tabs take them relative to the repo root. Outside the checkout (or
  // before the first files poll) the path is passed as-is and the tab
  // explains it can't be opened.
  const openAbsFile = (absPath) => {
    const root = filesPane.root();
    editor.open(root && absPath.startsWith(root + "/") ? absPath.slice(root.length + 1) : absPath);
  };
  const view = createTranscriptView(transcript, transcriptScroll, {
    toolImageURL: (toolUseID, i) => authURL(`/api/sessions/${encodeURIComponent(windowID)}/tool-image/${encodeURIComponent(toolUseID)}?i=${i}`),
    onToolCard: subagents.decorateCard,
    onOpenFile: openAbsFile,
    onOpenDiff,
    bashChanges,
  });

  // Per-session state — reset by resetSession when the nav switches to
  // another window in place.
  let windowID = null;

  // The SSE stream is bound server-side to whichever Claude session ID the
  // window had when it connected. /clear (or /new) starts a fresh session —
  // new ID, new JSONL file — in the same window, so the status poll below
  // watches session_id and, on a change, wipes the log and reconnects.
  let es = null;
  let streamSessionID = null;

  // A message typed while a just-launched session is still starting is
  // held, then sent the first time the session reads idle (pollStatus).
  let heldUntilStart = null;

  // What was in the message box and image strip of the sessions switched
  // away from: windowID -> {text, items}. The items are the strip's own,
  // uploads still running included, so switching back loses nothing.
  // The shown draft is also stored (draft-model.js) for a page reload.
  const drafts = new Map();
  const draftStorage = (() => { try { return window.localStorage; } catch { return null; } })();
  let switching = false; // resetSession empties and refills the box: nothing to store

  function saveStoredDraft() {
    if (!switching && windowID) saveDraft(draftStorage, windowID, promptInput.value, attachments.items());
  }

  function stashDraft(id) {
    const text = [heldUntilStart, promptInput.value].filter((t) => t && t.trim()).join("\n");
    const items = attachments.detach();
    if (text || items.length) drafts.set(id, { text, items });
    else drafts.delete(id);
  }

  function restoreDraft(id) {
    const d = drafts.get(id);
    if (d) {
      drafts.delete(id);
      setPrompt(d.text);
      attachments.restore(d.items);
      return;
    }
    const stored = id && loadDraft(draftStorage, id);
    if (!stored) return;
    setPrompt(stored.text);
    attachments.restore(attachments.fromStored(id, stored.attachments));
  }

  // afterSend empties the box a prompt was sent from: the one shown, or
  // the draft it became if the view moved to another session meanwhile.
  function afterSend(id) {
    dropDraft(draftStorage, id);
    if (id === windowID) {
      setPrompt("");
      attachments.clear();
      return;
    }
    const d = drafts.get(id);
    if (d) attachments.discard(d.items);
    drafts.delete(id);
  }

  // Lifecycle around launches from the dashboard (?new=1): the window exists
  // before the main TUI has attributed a Claude session to it, so for a few
  // seconds there's no state row yet. Once one has been seen, its
  // disappearance means the session ended (stopped here, /exit, or killed).
  const STARTUP_GRACE_MS = 20000;
  let starting = false;
  let openedAt = 0;
  let everSeen = false;
  let ended = false;

  // What Claude has queued, from the transcript's queue-operation lines. The
  // transcript replays from its start on every connect, hence the resets.
  const queueTracker = createQueueTracker();
  const queueStrip = document.getElementById("queue-strip");
  let queueStatus = "none";
  // Collapsed, the strip is one row; the label opens it. Remembered.
  let queueOpen = false;
  try { queueOpen = localStorage.getItem("mo.queueOpen") === "1"; } catch {}
  function setQueueOpen(open) {
    queueOpen = open;
    try { localStorage.setItem("mo.queueOpen", open ? "1" : "0"); } catch {}
    queueStrip.classList.toggle("is-open", open);
    queueStrip.querySelector(".queue-strip__label")?.setAttribute("aria-expanded", String(open));
  }

  function renderQueue() {
    const items = queueStatus === "active" ? queueTracker.entries() : [];
    const key = JSON.stringify(items);
    if (queueStrip.dataset.key === key) return;
    queueStrip.dataset.key = key;
    queueStrip.hidden = items.length === 0;
    queueStrip.classList.toggle("is-open", queueOpen);
    const label = el("button", {
      type: "button", class: "queue-strip__label", "aria-expanded": String(queueOpen),
      text: items.length === 1 ? "Queued" : `Queued (${items.length})`,
    });
    label.addEventListener("click", () => setQueueOpen(!queueOpen));
    queueStrip.replaceChildren(...(items.length ? [
      label,
      ...items.map((it) => {
        const btn = el("button", {
          type: "button", class: "queue-strip__item" + (it.peer !== null ? " is-peer" : ""),
          text: envelopeSummary(it.content, 80), title: envelopeSummary(it.content, 400),
        });
        btn.addEventListener("click", () => openQueued(it));
        return btn;
      }),
      el("span", { class: "queue-strip__hint", text: "Claude reads these after its current step" }),
    ] : []));
  }

  // openQueued shows one queued message in full, drawn by the transcript's
  // own renderer: a peer's as its card, the user's with its pastes.
  const queuedTitle = el("span", { class: "agent-dialog__title" });
  const queuedClose = el("button", { class: "diff-dialog__close", type: "button", text: "Close" });
  const queuedInner = el("div", { class: "chat-transcript__inner" });
  const queuedBody = el("div", { class: "diff-dialog__body queued-dialog__body" }, [queuedInner]);
  const queuedDialog = el("dialog", { class: "diff-dialog queued-dialog", "aria-label": "Queued message" }, [
    el("div", { class: "diff-dialog__head" }, [queuedTitle, el("span", { class: "diff-dialog__spacer" }), queuedClose]),
    queuedBody,
  ]);
  document.body.appendChild(queuedDialog);
  const queuedView = createTranscriptView(queuedInner, queuedBody);
  queuedClose.addEventListener("click", () => queuedDialog.close());
  queuedDialog.addEventListener("click", (e) => { if (e.target === queuedDialog) queuedDialog.close(); });
  queuedDialog.addEventListener("close", () => queuedView.clear());

  function openQueued(it) {
    queuedView.clear();
    queuedTitle.textContent = it.peer !== null ? `Queued message from ${it.peer}` : "Your queued message";
    queuedView.onLine({
      type: "user", uuid: "queued", parentUuid: null,
      origin: { kind: it.peer !== null ? "peer" : "human" },
      message: { role: "user", content: it.content },
    });
    if (!queuedDialog.open) queuedDialog.showModal();
  }

  // The model, from the transcript (see model-name.js). A click opens
  // Claude Code's /model menu in the browser, only while the session idles:
  // mid-turn the command would be queued as a message.
  const modelTracker = createModelTracker();
  const modelChipEl = document.getElementById("model-chip");
  let modelStatus = "none";

  function renderModel() {
    const m = modelTracker.current();
    modelChipEl.hidden = !m || ended;
    if (!m) return;
    modelChipEl.textContent = m.name.toLowerCase();
    modelChipEl.dataset.family = modelFamily(m);
    modelChipEl.disabled = modelStatus !== "idle";
    modelChipEl.title = (m.id ? `${m.name} (${m.id})` : m.name) +
      (modelStatus === "idle" ? " · click to change (/model)" : "");
  }
  modelChipEl.addEventListener("click", () => {
    if (modelStatus === "idle") sendPrompt("/model");
  });

  function clearTranscript() {
    queueTracker.reset();
    renderQueue();
    modelTracker.reset();
    renderModel();
    if (es) { es.close(); es = null; }
    clearTimeout(reopenTimer);
    streamSessionID = null;
    view.clear();
    overview.resetTranscript();
  }

  // The stream resumes rather than replays (handleTranscript's ids): the
  // browser's own reconnect sends Last-Event-ID, and when it gives up (a
  // non-200, e.g. a sign-in proxy's redirect or an expired ticket)
  // openTranscript reopens it after the last line seen, with a fresh URL.
  let reopenTimer = null;
  let reopenDelay = 1000;

  function connectTranscript(sessionID) {
    clearTranscript();
    view.beginBatch();
    streamSessionID = sessionID;
    bashChanges.setWindow(windowID);
    openTranscript(sessionID, "");
  }

  function openTranscript(sessionID, after) {
    clearTimeout(reopenTimer);
    let lastID = after;
    const path = `/api/transcript/${encodeURIComponent(windowID)}` + (after ? `?after=${encodeURIComponent(after)}` : "");
    const stream = new EventSource(authURL(path));
    es = stream;
    stream.addEventListener("open", () => {
      if (es === stream) reopenDelay = 1000;
    });
    stream.addEventListener("transcript", (e) => {
      if (es !== stream) return; // a late event from a stream we've since replaced
      if (e.lastEventId) lastID = e.lastEventId;
      let line;
      try {
        line = JSON.parse(e.data);
      } catch {
        return; // a malformed line: skip it, keep the stream
      }
      view.onLine(line);
      overview.onTranscriptLine(line);
      if (queueTracker.onLine(line)) renderQueue();
      if (modelTracker.onLine(line)) renderModel();
    });
    // Sent once the stored backlog is out; live lines follow.
    stream.addEventListener("caught-up", () => {
      if (es === stream) view.endBatch();
    });
    // The server dropped this stream for falling behind, or can't resume
    // it: reconnect from the start, through here so the queue and model
    // trackers reset too.
    stream.addEventListener("resync", () => {
      if (es !== stream) return;
      stream.close();
      connectTranscript(sessionID);
    });
    stream.addEventListener("error", () => {
      if (es !== stream || stream.readyState !== EventSource.CLOSED) return; // the browser retries by itself
      reopenTimer = setTimeout(() => {
        if (es === stream && streamSessionID === sessionID) openTranscript(sessionID, lastID);
      }, reopenDelay);
      reopenDelay = Math.min(reopenDelay * 2, 30000);
    });
  }

  async function sendPrompt(text, attachmentIDs = [], sendNow = false) {
    sendError.textContent = "";
    try {
      const res = await fetch(`/api/sessions/${encodeURIComponent(windowID)}/prompt`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ text, attachments: attachmentIDs, sendNow }),
      });
      if (!res.ok) {
        const data = await res.json().catch(() => ({}));
        sendError.textContent = data.error || `request failed (${res.status})`;
        return false;
      }
      if (isBareSlashCommand(text)) expectMenu();
      return true;
    } catch (err) {
      sendError.textContent = String(err);
      return false;
    }
  }

  // The message box grows with its text, up to a cap set in CSS. An empty
  // box keeps CSS's one line: Chrome measures a wrapped placeholder too, and
  // the long "active" one would leave it tall after the placeholder changes.
  function autosize() {
    if (promptInput.value === "") {
      promptInput.style.height = "";
      return;
    }
    // Measured without a scrollbar: the one the shrunken box shows would
    // narrow it and wrap the text onto more lines.
    promptInput.style.overflowY = "hidden";
    promptInput.style.height = "auto";
    promptInput.style.height = `${promptInput.scrollHeight + promptInput.offsetHeight - promptInput.clientHeight}px`;
    promptInput.style.overflowY = "";
  }
  // Lines rewrap when the width changes (rotation, rails, the Overview).
  let promptWidth = 0;
  new ResizeObserver(() => {
    const w = promptInput.clientWidth;
    if (w === promptWidth) return;
    promptWidth = w;
    if (w > 0) autosize();
  }).observe(promptInput);
  promptInput.addEventListener("input", () => {
    autosize();
    saveStoredDraft();
  });

  function setPrompt(text) {
    promptInput.value = text;
    autosize();
    saveStoredDraft();
  }

  // Phone keyboards have no shift+enter, so there Enter adds a line and only
  // the Send button sends.
  const enterAddsLine = window.matchMedia("(pointer: coarse)").matches;
  const commandMenu = createCommandMenu(composer, promptInput,
    () => { if (!sendBtn.disabled) composer.requestSubmit(); }, enterAddsLine);

  // Up and down recall earlier prompts, as in Claude Code (history-model.js):
  // up from the first line starts, and while the box still shows the
  // recalled prompt both arrows keep walking; down past the newest brings
  // back what was being written. The list is read afresh for each browse,
  // so it has the prompt just sent and the ones typed in the terminal.
  let promptHist = { state: historyIdle(), entries: [] };

  function showRecalled(r) {
    promptHist.state = r.state;
    setPrompt(r.text);
    promptInput.setSelectionRange(r.text.length, r.text.length);
  }

  function recallHistory(up) {
    const v = promptInput.value;
    if (historyBrowsing(promptHist.state, v)) {
      const r = historyMove(promptHist.state, promptHist.entries, up ? -1 : 1, v);
      if (r) showRecalled(r);
      return true;
    }
    if (!up || !caretOnFirstLine(v, promptInput.selectionStart, promptInput.selectionEnd)) return false;
    const id = windowID;
    if (!id) return false;
    fetch(`/api/sessions/${encodeURIComponent(id)}/prompt-history`)
      .then((res) => (res.ok ? res.json() : []))
      .catch(() => [])
      .then((entries) => {
        // Typing or a switch while it loaded wins.
        if (id !== windowID || promptInput.value !== v) return;
        promptHist = { state: historyIdle(), entries: Array.isArray(entries) ? entries : [] };
        const r = historyMove(promptHist.state, promptHist.entries, -1, v);
        if (r) showRecalled(r);
        else promptInput.setSelectionRange(0, 0); // where the arrow would have gone
      });
    return true;
  }

  promptInput.addEventListener("keydown", (e) => {
    if (commandMenu.handleKey(e)) return;
    if ((e.key === "ArrowUp" || e.key === "ArrowDown") && !e.isComposing && !e.shiftKey && !e.altKey && !e.ctrlKey && !e.metaKey) {
      if (recallHistory(e.key === "ArrowUp")) e.preventDefault();
      return;
    }
    // shift+tab cycles the permission mode, as it does in Claude Code.
    if (e.key === "Tab" && e.shiftKey && !e.altKey && !e.ctrlKey && !e.metaKey) {
      e.preventDefault();
      modeChip.cycle();
      return;
    }
    // ctrl/cmd+enter sends now while Claude is working.
    if (e.key === "Enter" && !e.isComposing && (e.ctrlKey || e.metaKey) && !e.shiftKey && !e.altKey) {
      e.preventDefault();
      if (!sendNowBtn.hidden && !sendNowBtn.disabled) sendNowBtn.click();
      else if (!sendBtn.disabled) composer.requestSubmit();
      return;
    }
    // Enter sends; shift+enter or alt+enter adds a line, as in Claude Code.
    if (e.key === "Enter" && !e.isComposing && !e.shiftKey && !e.altKey && !enterAddsLine) {
      e.preventDefault();
      if (!sendBtn.disabled) composer.requestSubmit();
    }
  });

  // shift+tab also cycles the mode from anywhere in the chat view, as the
  // terminal does: while Claude is working you're usually reading the
  // transcript, not typing, and the key would otherwise just move focus.
  // Text fields keep it (the message box has its own handler above, the
  // live terminal sends it to the shell), as does an open dialog.
  document.addEventListener("keydown", (e) => {
    if (e.key !== "Tab" || !e.shiftKey || e.ctrlKey || e.metaKey || e.altKey) return;
    if (e.defaultPrevented) return;
    const t = e.target;
    if (t && (t.tagName === "INPUT" || t.tagName === "TEXTAREA" || t.tagName === "SELECT" || t.isContentEditable)) return;
    if (document.querySelector("dialog[open]")) return;
    // Only where the chip is: the composer is the view's mode indicator.
    if (modeChipRoot.hidden || !modeChipRoot.offsetParent) return;
    e.preventDefault();
    modeChip.cycle();
  });

  // sendNow: ask Claude to take the message at once (it's still queued if
  // the session isn't working, in which case this is a plain send).
  async function submitPrompt(sendNow) {
    if (!windowID) return;
    const text = promptInput.value.trim();
    if (attachments.pending()) {
      sendError.textContent = "Still uploading attachments…";
      return;
    }
    if (attachments.failed()) {
      sendError.textContent = "Remove the attachments that failed to upload first.";
      return;
    }
    const ids = attachments.ids();
    if (!text && !ids.length) return;
    if (starting && !everSeen) {
      heldUntilStart = text;
      setPrompt("");
      sendError.textContent = "";
      pollStatus();
      return;
    }
    const id = windowID;
    if (await sendPrompt(text, ids, sendNow)) afterSend(id);
  }

  composer.addEventListener("submit", (e) => {
    e.preventDefault();
    submitPrompt(false);
  });
  sendNowBtn.addEventListener("click", () => submitPrompt(true));

  function setNotice(text) {
    chatNotice.textContent = text || "";
    chatNotice.style.display = text ? "block" : "none";
  }

  function lockSend(label) {
    sendBtn.disabled = true;
    sendBtn.classList.add("is-locked");
    sendBtn.textContent = label;
  }

  function setBadge(key) {
    const meta = STATUS[key] || STATUS.none;
    statusBadge.replaceChildren(statusSquare(meta.badgeSq || meta.sq, meta.ring), document.createTextNode(meta.label));
    statusBadge.style.background = meta.bg;
    statusBadge.style.color = meta.fg || "";
    statusBadge.style.boxShadow = `inset 0 0 0 1px ${meta.border}`;
  }

  // The question banner is rebuilt only when the question changes, so a
  // click on an option that straddles the 2s poll isn't lost.
  let questionKey = null;

  function showQuestion(key, build) {
    if (key !== questionKey) {
      questionKey = key;
      questionBanner.replaceChildren(...build());
    }
    questionBanner.style.display = "flex";
  }

  function hideBanners() {
    stopPermission();
    stopStartup();
    questionBanner.style.display = "none";
    questionKey = null;
    dialogBlocked = false;
    bannerStatus = "none";
    renderDialogBanner();
  }

  // The permission banner polls /permission once a second while the
  // session waits on a permission prompt: the dialog's choices are read
  // from Claude's pane, and a parallel call's dialog can follow this one.
  // It's rebuilt only when the dialog or its content changes, so text
  // typed into it survives the polls.
  let permissionKey = null;
  let permissionTimer = null;
  let permissionSeq = 0;

  function showPermission(key, data) {
    if (key !== permissionKey) {
      permissionKey = key;
      permissionBanner.replaceChildren(renderPermissionBanner(data, answerPermission, { onOpenFile: openAbsFile }));
    }
    permissionBanner.style.display = "flex";
  }

  async function fetchPermission() {
    const seq = ++permissionSeq;
    const id = windowID;
    try {
      const res = await fetch(`/api/sessions/${encodeURIComponent(id)}/permission`);
      if (seq !== permissionSeq || id !== windowID || !permissionTimer) return;
      if (!res.ok) return; // e.g. 409 once answered: the state poll hides it
      const data = await res.json();
      if (seq !== permissionSeq || !permissionTimer) return;
      showPermission(JSON.stringify([id, data.tool || "", data.input ?? null, data.dialog ? data.dialog.sig : ""]), data);
    } catch (err) {
      // transient — keep the last banner
    }
  }

  // startPermission shows what the state file knows right away, then the
  // dialog once /permission answers.
  function startPermission(p) {
    if (!permissionTimer) {
      // Each poll is a capture of Claude's pane: none while hidden.
      permissionTimer = every(1000, fetchPermission, { now: true });
    }
    if (permissionKey === null) {
      showPermission("state", { tool: p.pending_tool || "", input: p.pending_input, dialog: null });
    }
  }

  function stopPermission() {
    if (permissionTimer) permissionTimer();
    permissionTimer = null;
    permissionSeq++;
    permissionKey = null;
    permissionBanner.style.display = "none";
  }

  // answerPermission has the server answer the dialog it showed
  // (permission.go). Resolves to "" or an error message for the banner.
  async function answerPermission(answer) {
    try {
      const res = await fetch(`/api/sessions/${encodeURIComponent(windowID)}/permission`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(answer),
      });
      if (res.ok) {
        setTimeout(fetchPermission, 400);
        return "";
      }
      const data = await res.json().catch(() => ({}));
      if (res.status === 409) permissionKey = null; // rebuild from the next poll
      return data.error || `request failed (${res.status})`;
    } catch (err) {
      return String(err);
    }
  }

  // A window with no session yet may be stopped on a dialog Claude Code
  // shows before it starts (trusting a new folder). Nothing else can see
  // it, so /startup reads it from the pane while there's no session, and
  // the banner shows its own rows like the permission banner does.
  let startupKey = null;
  let startupTimer = null;
  let startupSeq = 0;
  let startupBlocked = false;
  let startupGaveUp = false; // not a window mo launched: stop asking

  function stopStartup() {
    if (startupTimer) startupTimer();
    startupTimer = null;
    startupSeq++;
    startupKey = null;
    startupBlocked = false;
    startupBanner.style.display = "none";
  }

  function startStartup() {
    if (startupTimer || startupGaveUp) return;
    startupTimer = every(1500, fetchStartup, { now: true });
  }

  async function fetchStartup() {
    const seq = ++startupSeq;
    const id = windowID;
    try {
      const res = await fetch(`/api/windows/${encodeURIComponent(id)}/startup`);
      if (seq !== startupSeq || id !== windowID || !startupTimer) return;
      if (res.status === 400 || res.status === 404) { startupGaveUp = true; stopStartup(); return; }
      if (!res.ok) return;
      const dialog = (await res.json()).dialog;
      if (seq !== startupSeq || !startupTimer) return;
      if (!dialog) {
        startupBlocked = false;
        startupKey = null;
        startupBanner.style.display = "none";
        return;
      }
      startupBlocked = true;
      const key = JSON.stringify([id, dialog.sig]);
      if (key !== startupKey) {
        startupKey = key;
        startupBanner.replaceChildren(renderPermissionBanner({ tool: "", input: null, dialog }, answerStartup));
      }
      startupBanner.style.display = "flex";
      setNotice("Claude Code is waiting for your answer before it starts.");
    } catch (err) {
      // transient — keep the last banner
    }
  }

  // answerStartup has the server press the row of the dialog it showed
  // (startup.go). Resolves to "" or an error message for the banner.
  async function answerStartup(answer) {
    try {
      const res = await fetch(`/api/windows/${encodeURIComponent(windowID)}/startup`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(answer),
      });
      if (res.ok) {
        // Rebuilt from the next poll if the dialog is still there.
        setTimeout(() => { startupKey = null; fetchStartup(); }, 800);
        return "";
      }
      const data = await res.json().catch(() => ({}));
      if (res.status === 409) startupKey = null;
      return data.error || `request failed (${res.status})`;
    } catch (err) {
      return String(err);
    }
  }

  // answerQuestion has the server drive Claude Code's question dialog
  // (answer.go). Resolves to "" or an error message for the form.
  async function answerQuestion(questions, answers) {
    try {
      const res = await fetch(`/api/sessions/${encodeURIComponent(windowID)}/answer`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ questions, answers }),
      });
      if (res.ok) return "";
      const data = await res.json().catch(() => ({}));
      return data.error || `request failed (${res.status})`;
    } catch (err) {
      return String(err);
    }
  }

  function markEnded() {
    ended = true;
    if (es) { es.close(); es = null; }
    spinner.setActive(false);
    modeChip.setStatus("ended");
    renderModel();
    hideBanners();
    setBadge("ended");
    setNotice("Session ended. The tmux window is closed.");
    stopBtn.style.display = "none";
    lockSend("Session ended");
    filesPane.setAvailable(false, "Session ended.");
    drawer.setAvailable(false);
    subagents.setAvailable(false);
    editor.setAvailable(false);
    overview.setAvailable(false);
  }

  // resetSession points the view at another window (initial load, a nav
  // click, or back/forward) — everything per-session starts over.
  function resetSession(id, isStarting) {
    switching = true;
    if (windowID) stashDraft(windowID);
    windowID = id;
    clearTranscript();
    heldUntilStart = null;
    promptHist = { state: historyIdle(), entries: [] };
    starting = isStarting;
    openedAt = Date.now();
    everSeen = false;
    ended = false;
    startupGaveUp = false;
    setPrompt("");
    restoreDraft(id);
    switching = false;
    sendError.textContent = "";
    setNotice(id ? "" : "Pick a session on the left.");
    hideBanners();
    stopBtn.style.display = "none";
    statusBadge.replaceChildren();
    chatTitle.textContent = "—";
    chatMeta.replaceChildren();
    document.title = "Unky Mo — Chat";
    if (!id) lockSend("No session");
    filesEl.hidden = !id;
    shell.classList.toggle("has-files", !!id);
    filesPane.setWindow(id);
    syncPanel.setWindow(id);
    drawer.setWindow(id);
    spinner.setWindow(id);
    modeChip.setWindow(id);
    menuWatcher.setWindow(id);
    subagents.setWindow(id);
    commandMenu.setWindow(id);
    editor.setWindow(id);
    overview.setWindow(id);
    pollStatus();
  }

  stopBtn.addEventListener("click", async () => {
    const id = windowID;
    if (await stopSession(id, chatMeta.firstChild ? chatMeta.firstChild.textContent : id) && id === windowID) markEnded();
  });

  function switchTo(id, push) {
    rails.closeOverlay();
    if (id === windowID) return;
    if (push) history.pushState({}, "", `/chat?window=${encodeURIComponent(id)}`);
    // The Overview stays the open tab in the session switched to.
    const inOverview = shell.classList.contains("is-overview");
    resetSession(id, false);
    if (inOverview && id) editor.showOverview();
  }

  window.addEventListener("popstate", () => {
    const id = windowIDFromURL();
    if (id !== windowID) resetSession(id, new URLSearchParams(location.search).has("new"));
  });

  // The nav's links are rebuilt only when the set of sessions changes; on a
  // plain status/label change the existing rows are updated in place, so a
  // click that straddles the 2s poll isn't swallowed by a replaced node.
  let navShape = null;
  const navRows = new Map(); // window_id -> {link, sq, branch, status}

  function fillNavRow(row, p) {
    const meta = STATUS[p.status] || STATUS.none;
    const current = p.window_id === windowID;
    row.link.classList.toggle("is-current", current);
    row.link.title = `${p.name} · ${p.window_name || p.window_id}`;
    row.sq.replaceWith(row.sq = statusSquare(meta.navSq || meta.sq, meta.ring, "", current ? "var(--paper)" : "var(--ink)"));
    // Siblings share a checkout (and so a branch) — keep their "[2]" /
    // custom-title suffix so the rows stay tellable apart.
    const suffix = p.branch ? ((p.name || "").match(/ \[[^\]]+\]$/) || [""])[0] : "";
    row.branch.textContent = p.branch ? p.branch + suffix : (p.window_name || p.window_id);
    row.status.textContent = meta.short;
  }

  function newNavRow(p, project) {
    const row = {
      link: el("a", { class: "nav-session plain", href: `/chat?window=${encodeURIComponent(p.window_id)}` }),
      sq: el("span"),
      branch: el("span", { class: "nav-session__branch" }),
      status: el("span", { class: "nav-session__status" }),
    };
    // The project shows in each row only in the compact list beside the
    // Overview's inspector, which drops the group headings.
    row.link.append(row.sq, el("span", { class: "nav-session__name" }, [el("span", { class: "nav-session__project", text: project }), row.branch]), row.status);
    row.link.addEventListener("click", (e) => {
      // Modified clicks keep their browser meaning (new tab/window).
      if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
      e.preventDefault();
      switchTo(p.window_id, true);
    });
    return row;
  }

  function renderSessionNav(projects) {
    const groups = navGroups(projects);
    rails.setSessions(groups, windowID);
    const shape = JSON.stringify(groups.map((g) => [g.project, g.items.map((p) => p.window_id)]));
    if (shape !== navShape) {
      navShape = shape;
      navRows.clear();
      if (!groups.length) {
        sessionNav.replaceChildren(el("div", { class: "chat-nav__empty", text: "No live sessions." }));
        return;
      }
      sessionNav.replaceChildren(...groups.map((g) => el("div", { class: "nav-group" }, [
        el("div", { class: "nav-group__project", text: g.project }),
        ...g.items.map((p) => {
          const row = newNavRow(p, g.project);
          navRows.set(p.window_id, row);
          return row.link;
        }),
      ])));
    }
    for (const g of groups) for (const p of g.items) fillNavRow(navRows.get(p.window_id), p);
  }

  async function pollStatus() {
    try {
      const res = await fetch("/api/state");
      const data = await res.json();
      renderSessionNav(data.projects);
      setFavicon(data.projects);
      const own = windowID && (data.projects || []).find((pr) => pr.window_id === windowID);
      renderUsage(usageBox, data.usage, { compact: true, tokens: own && own.session_id ? own.tokens : 0 });
      if (!windowID || ended) return;

      // row: the window's state entry (it may have no session); p: the same
      // entry when a session is live in it.
      const row = (data.projects || []).find((pr) => pr.window_id === windowID);
      const p = row && row.session_id ? row : null;
      if (!p) {
        if (everSeen) { markEnded(); return; }
        startStartup();
        if (startupBlocked) setNotice("Claude Code is waiting for your answer before it starts.");
        else if (!starting) setNotice("No session is running in this window.");
        else if (Date.now() - openedAt < STARTUP_GRACE_MS) setNotice("Starting session…");
        else setNotice("The session hasn't come up yet. It may be waiting on a prompt in tmux (for example, trusting a new folder).");
      } else {
        everSeen = true;
        stopStartup();
        setNotice("");
      }
      // After the block above, so the poll that first sees the session
      // already counts it as started.
      const waitingToStart = starting && !everSeen;
      const status = p ? p.status : "none";
      const external = status === "external";
      // External sessions aren't mo's to stop (the TUI imports them instead).
      stopBtn.style.display = p && !external ? "" : "none";
      if (p && p.session_id !== streamSessionID) connectTranscript(p.session_id);
      setBadge(p ? status : waitingToStart ? "starting" : "none");
      filesPane.setAvailable(!!p, waitingToStart ? "Starting…" : "No live session.");
      drawer.setAvailable(!!row);
      syncPanel.setAvailable(!!row);
      subagents.setAvailable(!!p);
      editor.setAvailable(!!p);
      overview.setAvailable(!!p);

      if (row) {
        chatTitle.textContent = row.name || windowID;
        document.title = `Unky Mo — ${row.name || windowID}`;
        chatMeta.replaceChildren(
          el("span", { text: row.window_name || windowID }),
          el("span", { text: row.branch || "" })
        );
      }

      if (status === "permission") startPermission(p);
      else stopPermission();
      if (status === "question" && p.pending_tool) {
        showQuestion(JSON.stringify([p.session_id, p.pending_tool, p.pending_input]),
          () => [renderQuestionBanner(p.pending_tool, p.pending_input,
            p.pending_tool === "AskUserQuestion" ? answerQuestion : null)]);
      } else if (status === "question") {
        // Detected via `claude agents --json` rather than the PreToolUse
        // hook, so the question's text/options were never captured.
        showQuestion("uncaptured", () => [
          el("div", { class: "question-banner__tool", text: "Waiting for your answer" }),
          el("div", { class: "question-banner__question", text: "Claude is showing a question in the terminal that couldn't be read here. Answer it in the terminal, or type a reply (an option number for a simple question)." }),
        ]);
      } else {
        questionBanner.style.display = "none";
        questionKey = null;
      }

      spinner.setActive(status === "active");
      modeChip.setStatus(status);
      bannerStatus = status;
      renderDialogBanner();

      if (heldUntilStart && status === "idle") {
        const text = heldUntilStart;
        const id = windowID;
        heldUntilStart = null;
        if (await sendPrompt(text, attachments.ids())) afterSend(id);
        else if (id === windowID) setPrompt(text); // give it back to retry
        else drafts.set(id, { text, items: drafts.get(id)?.items || [] });
      }
      if (heldUntilStart) setNotice(`Starting session… your message will be sent when it's ready: “${heldUntilStart}”`);

      queueStatus = status;
      renderQueue();
      modelStatus = status;
      renderModel();
      const cs = composerState({
        status, hasSession: !!p, name: p && p.name, pendingTool: p && p.pending_tool,
        waitingToStart, held: !!heldUntilStart,
      });
      sendBtn.disabled = !cs.canSend;
      sendBtn.classList.toggle("is-locked", !cs.canSend);
      sendBtn.textContent = cs.label;
      sendNowBtn.hidden = !cs.canSendNow;
      sendNowBtn.disabled = !cs.canSendNow;
      promptInput.placeholder = cs.placeholder;
    } catch (err) {
      // transient — leave the last known status showing
    }
  }

  resetSession(windowIDFromURL(), new URLSearchParams(location.search).has("new"));
  // Hidden, more slowly: the status still keeps the tab icon current.
  every(2000, pollStatus, { hiddenMs: 10000 });
}

main();
