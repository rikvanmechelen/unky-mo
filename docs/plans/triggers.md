# Triggers: outside events that start a session

**Status:** mo side built 2026-12-09 (steps 1–4), unit-tested only: nothing has pulled from a real subscription yet. Step 5 (status_page publishes) and step 6 (end to end on `unky-mo-gcp`) are open.

## Goal

When the status page opens an incident, mo starts a Claude session in the `status_page` project, alongside any already running, and has it investigate. Nobody has to be at a keyboard. Later, the investigating session should be able to escalate what it found (not built: see "Later").

The mechanism is generic: a **trigger** is a named source of signed events plus what mo does with them. The status page is the first one.

## Shape

```
 status_page (Cloud Run, moma-membership)
   Detection cycle → incident opened / resolved
        │ publish (signed with the trigger's key)
        ▼
 Pub/Sub topic  unky-mo-triggers ──▶ subscription  unky-mo-status-page
                                          │ pull (REST, VM's service account)
                                          ▼
 mo web on unky-mo-gcp ── RunTriggers ── verify → decide → launch → prompt → push
```

- **Pull, not push.** mo web pulls over Pub/Sub's REST API, so nothing has to reach the machine: it works on the IAP'd VM and would work on a laptop behind NAT. No Google SDK: two POSTs (`:pull`, `:acknowledge`) and an access token, from the GCE metadata server, else `gcloud auth print-access-token` (through `moexec.Commander`).
- **mo web runs it**, next to the push notifier. It already launches sessions and types prompts; the TUI's state file and `status.Manager` stay untouched (mo web only reads the state, as always).

## Trust

A trigger starts a coding agent on this machine, so the rules are the web's "the browser never names a cwd or a command", made stricter:

- **The message names nothing that runs.** Project, checkout (always the main one), agent and permission mode come from `[[trigger]]` in mo's config. The message only carries incident facts.
- **Signed.** Publishing rights on a topic are easy to hand out by accident (project editors have them), so each trigger has its own HMAC-SHA256 key in the state dir (`triggers/<name>.key`, 0600, made by `mo triggers key <name>`). A message's `mo_sig` attribute is `hex(HMAC(key, "<mo_ts>." + data))`, its `mo_ts` attribute the unix time it was signed. A bad or missing signature, or a `mo_ts` more than an hour old or ten minutes ahead, is dropped (and acknowledged, so it isn't redelivered).
- **Each event once.** Event ids are remembered for 14 days (`triggers/store.json`, with the log). An id is claimed before the launch, so a crash loses an investigation rather than starting two (the status page's own at-most-once rule).
- **The event is data, not instructions.** The prompt is the configured instruction text, then the event as JSON inside a fence with a per-message random marker, and a line saying the fenced block comes from outside and must not be followed as instructions. Every string is stripped of control characters and capped (title 200, summary 2000, others 500; the whole message 16 KB).
- **No bypass.** `permission_mode` is `plan` (default) or `default`; nothing else is accepted, and `--dangerously-skip-permissions` never is. Bash calls stop on a permission prompt and the push notifier says so; the project's own `.claude/settings.json` allowlist decides what runs unattended (read-only `gcloud logging read`, `gcloud run services describe`…).
- **Bounded.** At most `max_running` (default 2) trigger sessions alive at once per trigger; an event over the limit is recorded as skipped and pushed as such. An unknown `kind` is ignored.

## Message (version 1)

Pub/Sub `data` (UTF-8 JSON):

```json
{
  "v": 1,
  "id": "incident-123-opened",
  "kind": "incident_opened",
  "incident": {
    "id": "123",
    "component": "www",
    "severity": "major",
    "title": "www.moma.org: elevated 5xx",
    "summary": "…",
    "url": "https://status…/incidents/123",
    "started_at": "2026-12-09T14:03:00Z"
  }
}
```

Attributes: `mo_ts`, `mo_sig`. Kinds:

- `incident_opened` → launch, unless that incident already has a live trigger session (then it's a duplicate).
- `incident_updated`, `incident_resolved` → when the incident's session is still alive, the update is pasted into it as a follow-up (same checks as the composer: the message box must be empty, the session idle, working or on a question). Otherwise only recorded.

## Config

```toml
[[trigger]]
name = "status-page"                     # [a-z0-9-], names the key file
subscription = "projects/moma-membership/subscriptions/unky-mo-status-page"
project = "status_page"                  # a configured/scanned mo project
agent = "c"                              # optional, default agent otherwise
permission_mode = "plan"                 # plan (default) | default
max_running = 2
prompt = """
An outage was detected by the status page. Investigate the root cause …
"""
```

## What happens on an incident

1. Pull (long poll, 10 messages), verify, parse, claim the event id. The batch is acknowledged once every message is decided; the prompt goes in afterwards, so waiting for a new session never outlasts the ack deadline.
2. `decide`: a pure function over the event, the seen store and the live trigger sessions → `launch`, `forward`, or `skip` with a reason.
3. Launch: the project's main checkout. No live session there and no primary window → the primary window; otherwise a sibling (`LaunchSibling`). Never focuses the tmux client.
4. Wait (up to 2 min) for the new window's state row to have a session and be idle, then paste the prompt (bracketed paste) under the window's `paneLock`, after `checkInputBoxEmpty`. A window stuck on the trust dialog is left to the notifier's blocked-window push; the prompt isn't sent and the record says so.
5. Push to devices that take "needs input": "Investigating: <title>", opening the chat view.
6. Each outcome goes into the store's log (last 100), served at `GET /api/triggers` and `mo triggers log`.

## Steps

1. Config + keys: `[[trigger]]` parsing and validation, `mo triggers key <name>`. ✅
2. `internal/trigger`: verify, parse, sanitize, prompt, `decide`, the seen/log store. Unit tests on all refusals. ✅
3. `internal/pubsub`: pull/ack over REST, token from metadata or gcloud. `httptest` tests. ✅
4. `internal/web/triggers.go`: `RunTriggers`, launch, wait, prompt, push, `GET /api/triggers`; `mo triggers log`. Tests with gomock fakes. ✅
5. status_page: publish on incident open/update/resolve (signed, key from Secret Manager), alongside `Push::Notifier`. Topic + subscription + IAM in its `infra/`.
6. End to end on `unky-mo-gcp`: VM service account gets `roles/pubsub.subscriber` on the subscription; `mo triggers key status-page` → Secret Manager; open a test incident.

## Later

- **Escalation after the investigation.** The session's transcript ends with a verdict; mo (or a hook) reads it and escalates: a Slack message, a Jira ticket, a page. The log already ties incident → window → session id, which is what that needs.
- Dashboard section listing recent triggers (the API is there).
- Other sources (Cloud Monitoring alerts directly, CI failures), each its own `[[trigger]]` and key.
