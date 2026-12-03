# Periodic Report Module (chiron events → Lark)

Status: implemented.

## Goal

Add a `report` module to the Saturnus server that periodically discovers
events through the `chiron` CLI (currently its `changes` subcommand, i.e. org
instance change events) and notifies configured recipients on Lark — either
explicit users (DM) or explicit groups (chat_id). The event source is designed
as a pluggable collector over a generic **item**: the unit a collector watches
(for the `changes` collector an item is an org, so the item id is the org id).
Future event kinds chiron can discover (`alias`, `exprcheck`, `dsl` diff,
`realtime` anomalies, …) reuse the same scheduling, deduplication and
notification path, and a future collector whose item is not an org (region,
cluster, …) gets its own item list.

## Background

`chiron` is a separate Go CLI (`~/workspace/chiron`, binary at
`bin/chiron`). Its `changes` subcommand queries an org's instances and every
instance's action history in a time window:

```sh
export CHIRON_OPS_TOKEN=<ops key>
chiron changes -org org-xxx -after 2026-11-24T00:00:00Z -until 2026-11-25T00:00:00Z -stdout
```

- Credentials are read **only** from `CHIRON_OPS_TOKEN` (env), never from CLI
  flags. `-ops-base` overrides the Ops API endpoint (`CHIRON_OPS_BASE`).
- `-stdout` emits the pure JSON `ChangesReport` to stdout (no summary noise):
  `{org_id, org_name, after, until, changes:[{instance, actions:[…]}]}`.
- `actions[].status == 7` means the action succeeded; sensitive `params`
  (e.g. `rootPwd`) are never serialized. Spec/replica deltas are surfaced as
  `oldClassId/newClassId/sourceReplica/replica`.
- Without `-stdout`, output goes to `/tmp/changes.json|md`.

Saturnus already has the pieces this module builds on: the periodic service
pattern (`prs.Service.Start`, `workermonitor.Start`), keyed deduplication in
SQLite (`worker_token_alerts`), Lark senders (`SendText`, `SendTable`,
`SendMarkdownCard`), and the `chat_modes` store. There is currently no chiron
integration.

## Scope

- A new `internal/report` package implementing the event collector
  abstraction, the `changes` collector (invokes the chiron binary), the
  periodic service, deduplication/watermark persistence, and Lark
  notification.
- Server wiring: start the service in `run()`, expose
  `GET /api/report/status`, add a `/sat report` command group and a `report`
  entry in `/sat help`.
- Notification targets are **command-settable and persisted** in the store:
  both DM recipients (open_ids) and group recipients (chat_ids) can be added
  and removed via `/sat report` commands. With nothing configured, the default
  is **DM to `SATURNUS_COMMAND_ALLOWED_USERS` only**. Sending to `report`-mode
  groups is an opt-in flag (default off).
- The watched item set is **command-configured and persisted** in the store
  (`report_items`, per collector) — there is no JSON file and no
  `SATURNUS_REPORT_ORGS`/`SATURNUS_REPORT_ORGS_FILE` env. Each collector has
  its own item list (`/sat report item add|rm <collector> <item_id>`), so a
  future non-org collector configures its own items. Per-item Ops credentials
  are stored either as an env var name reference (`ops_token_env`) or as a
  literal token (`ops_token`).

## Architecture

```
internal/report/
  event.go     # Event type + DedupKey + Collector interface
  changes.go   # changesCollector: exec chiron changes ... -stdout, parse JSON
  service.go   # periodic loop: collect → filter → build report → notify → watermark
  notify.go    # recipient resolution (store → env → default DM to command users) and render
  config.go    # env parsing (strict durations like other modules) + per-item credential resolution
cmd/saturnus-server/report.go   # /sat report commands (items + recipients), /api/report/status, help wiring
internal/store/report.go        # report_items + report_watermarks + report_events_sent + report_recipients + report_skips tables and accessors
```

### Event and collector abstraction

```go
type Event struct {
    Source       string // collector name, e.g. "changes"
    OrgID        string
    OrgName      string
    InstanceID   string
    InstanceName string
    Action       string // MODIFY_CU / CREATE / STOP / …
    Status       int    // 7 = succeeded
    Time         time.Time
    Change       string // human summary of spec/replica delta; sensitive fields never included
    DedupKey     string // org|instanceId|action|createTime|status
}

type Collector interface {
    Name() string
    Collect(ctx context.Context, since, until time.Time) ([]Event, error)
}
```

An **item** is the unit one collector watches, identified by
`(collector, item_id)`; for `changes` the item_id is an org id. The registry
maps collector names to instances; the service iterates the configured
collectors, and for each collector its configured items from `report_items`.

### changesCollector (chiron binary)

Configuration:

| variable | default | meaning |
| --- | --- | --- |
| `SATURNUS_REPORT_CHIRON_BIN` | `chiron` | chiron executable path |
| `SATURNUS_REPORT_OPS_TOKEN` | – | module-level Ops API key fallback (before ambient `CHIRON_OPS_TOKEN`) |
| `SATURNUS_REPORT_OPS_BASE` | chiron default | module-level Ops API base URL fallback (before ambient `CHIRON_OPS_BASE`) |

Per-item credentials live in `report_items` (command-configured), not env:
`ops_token_env` (an env var name reference) or `ops_token` (a literal value),
plus an optional `ops_base` override.

#### Report-owned chiron environment

`chiron changes` reads credentials **only from environment variables**
(`CHIRON_OPS_TOKEN`, optional `CHIRON_OPS_BASE`) and never from CLI flags, so
the token never lands on the command line. The report module owns this
configuration and injects it into the child process environment at spawn time
instead of depending on ambient process env:

Per item, the collector resolves the token and base URL in this order
(`Config.ResolveOps`):

1. The item's `ops_token_env` — the environment variable it names is read at
   run time (recommended — the token stays in the process env, only the name
   is stored in the DB).
2. The item's literal `ops_token` (accepted via `/sat report item add
   --ops-token <value>`; discouraged, but the value is never echoed or
   serialized).
3. Module-level fallback: `SATURNUS_REPORT_OPS_TOKEN` /
   `SATURNUS_REPORT_OPS_BASE`.
4. Ambient `CHIRON_OPS_TOKEN` / `CHIRON_OPS_BASE` (existing deployments keep
   working when report has no configuration).

An item whose token resolves empty is **skipped** at run time with a logged
warning (it never blocks the rest of the pass); `/sat report item add` warns
with a `⚠` when no token resolves for the item at add time. The token is
injected into the child env (`CHIRON_OPS_TOKEN=<token>`, and
`CHIRON_OPS_BASE=<base>` when non-empty) and is never logged, echoed, or
written to reports; dry-run logs the base URL but not the token. A per-item
base different from the module-level one can alternatively be passed as
`-ops-base` (not a secret).

Per item, per window the collector runs:

```
chiron changes -org <org> -after <since RFC3339> -until <until RFC3339> -stdout
```

and decodes the `ChangesReport` JSON from stdout (8 MiB bounded read, like the
webhook payloads). Each `changes[].actions[]` row becomes an `Event`; rows
whose action timestamp is before `since` are dropped (the API is inclusive at
both bounds, so re-reading the watermark boundary can surface duplicates that
the dedup table then filters). `Change` is built only from
`oldClassId/newClassId/sourceReplica/replica` and `Action`; raw `params` are
never read or rendered. A failed run (nonzero exit, empty stdout, decode
error) is logged and does not advance the watermark, so the next tick retries
the same window.

An alternative in-process collector hitting the Ops API directly (org +
instance list + cursor-paginated action history, as chiron `internal/ops`
does) can later be added behind the same `Collector` interface without
touching the service or notify path; it would consume the same resolved
token/base per item.

### Periodic service

Follows `prs.Service.Start`: a background goroutine with a ticker and a
`stop()` returned callback, started in `run()` and stopped on shutdown.

| variable | default | meaning |
| --- | --- | --- |
| `SATURNUS_REPORT_ENABLED` | 0 | master switch |
| `SATURNUS_REPORT_INTERVAL` | `15m` | ticker delay; `0` disables scheduling (like `SATURNUS_TASKS_REFRESH_INTERVAL`) |
| `SATURNUS_REPORT_COLLECTORS` | `changes` | comma-separated collector names to run |
| `SATURNUS_REPORT_BACKFILL_ON_START` | 0 | report the lookback window on the first run instead of only recording the watermark |

Tick loop:

1. For each configured collector, load its items from `report_items` and
   filter to the requested subset (a manual `/sat report` runs all). Skip
   items whose Ops token resolves empty (logged, never blocks the pass).
2. For each (item, collector) pair, read the watermark
   (`report_watermarks(item_id, collector, last_after)`); on first run with no
   watermark, set `last_after = now - interval` and **do not notify** (just
   record the watermark). If `SATURNUS_REPORT_BACKFILL_ON_START=1`, notify the
   window on the first run instead.
3. `since = last_after`, `until = now`; call `Collect`.
4. Filter events whose `DedupKey` already exists in `report_events_sent`.
5. If any events remain, render and send the report (below).
6. On success, advance the watermark to `until` and insert the new dedup keys
   in the same transaction. Send failures do not advance the watermark and do
   not insert dedup keys, so failed notifications retry on the next tick.
7. Empty windows produce no message.

Scheduled runs never overlap: the loop waits for the previous pass to finish
before arming the timer (same serial pattern as `prs.Start`).

### State (SQLite)

```sql
-- Command-configured collector items. An item is the unit one collector
-- watches; for the changes collector the item_id is an org id. Credentials:
-- ops_token_env names an env var holding the token (recommended); ops_token
-- is a literal (discouraged, never serialized/echoed).
CREATE TABLE IF NOT EXISTS report_items (
    collector     TEXT NOT NULL,
    item_id       TEXT NOT NULL,
    ops_token_env TEXT NOT NULL DEFAULT '',
    ops_token     TEXT NOT NULL DEFAULT '',
    ops_base      TEXT NOT NULL DEFAULT '',
    added_by      TEXT NOT NULL DEFAULT '',
    created_at    TEXT NOT NULL,
    PRIMARY KEY (collector, item_id)
);

CREATE TABLE IF NOT EXISTS report_watermarks (
    item_id    TEXT NOT NULL,
    collector  TEXT NOT NULL,
    last_after TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    PRIMARY KEY (item_id, collector)
);

CREATE TABLE IF NOT EXISTS report_events_sent (
    dedup_key TEXT PRIMARY KEY,
    sent_at   TEXT NOT NULL
);

-- Command-set recipients: dm = open_id, chat = chat_id. item_id = '' means
-- the target is global (every item without its own list); a non-empty item_id
-- scopes the target to that item only.
CREATE TABLE IF NOT EXISTS report_recipients (
    item_id    TEXT NOT NULL DEFAULT '', -- '' = global
    kind       TEXT NOT NULL,            -- 'dm' | 'chat'
    recipient  TEXT NOT NULL,
    added_by   TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    PRIMARY KEY (item_id, kind, recipient)
);

-- Command-set per-collector action skip rules: events whose action equals a
-- rule are dropped before render/send (exact match, applies to every item of
-- that collector; skipped events are neither sent nor deduped and never touch
-- the watermark).
CREATE TABLE IF NOT EXISTS report_skips (
    collector  TEXT NOT NULL,
    action     TEXT NOT NULL,
    added_by   TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    PRIMARY KEY (collector, action)
);
```

Watermark is stored as RFC3339 UTC. `report_events_sent` doubles as a
bounded audit trail; rows are only cleaned up by a future retention policy —
for now the row count is small (one per event). `report_items` /
`report_recipients` are the source of truth for command-set items and targets;
they are never deleted on server restart or config change. `report_skips`
holds the command-set skip rules (`/sat report skip add|rm`).

**Migration**: databases created before the item abstraction keyed
`report_watermarks` / `report_recipients` on an `org` column. On startup the
migrator detects the `org` column and rebuilds each table as item-keyed
(`org → item_id`) while preserving the rows (`migrateReportItems` /
`renameReportOrgColumn`, validated by `TestReportOrgToItemMigration`).

### Notification targets

Recipients are resolved at send time **per item** (each item has its own
DM/group list, scoped by `item_id` alone — there is no collector dimension on
recipients); the module sends the item's report to that item's resolved
recipients. An item without any resolvable target falls back to the global
layers below; with nothing resolvable at all the pass only advances the
watermark and logs.

**Resolution (per item, per kind, first non-empty wins):**

| kind | 1. command-set for this item | 2. global command-set (store) | 3. env fallback | 4. default |
| --- | --- | --- | --- | --- |
| DM | stored `dm` for this item (`/sat report recipients add dm <item_id> …`) | stored global `dm` (`… add dm …`) | `SATURNUS_REPORT_RECIPIENT_OPEN_IDS` | `SATURNUS_COMMAND_ALLOWED_USERS` |
| chat | stored `chat` for this item (`… add chat <item_id> …`) | stored global `chat` (`… add chat …`) | `SATURNUS_REPORT_CHAT_IDS` | none |

So with nothing configured, reports go **only as DM to the command-allowed
users** — matching "默认只有 DM SATURNUS_COMMAND_ALLOWED_USERS". Adding the
first `dm` recipient for an item (or globally) takes over that scope's DM
delivery from the lower layers; adding a `chat` recipient enables group
delivery for that scope. An item with its own list is decoupled from the
global/default layers for that kind.

Optional extra:

| variable | default | meaning |
| --- | --- | --- |
| `SATURNUS_REPORT_REPORT_MODE_GROUPS` | 0 | opt-in: also send to every group in `report` mode (`chat_modes`) |

If no recipient resolves for an item, the item's pass only advances the
watermark and logs (no message). A missing recipient is logged, not fatal.
`SATURNUS_REPORT_DRY_RUN=1` renders and logs the report instead of sending
(useful for validating rendering/targets).

Message rendering: one text summary per item (`实例 / 时间 / 动作 / 状态 /
变化`), plus an optional native table card (`lark.TableCard`, same approach
as `cloudops.Reply`). Long event lists are bounded (e.g. newest 50) with a
count line so a busy window never floods the chat.

### Commands and API

- `/sat report` — run one manual pass now and reply with the summary (same
  rendering as the scheduled report, replies to the invoking chat).
- `/sat report status` — show switch, interval, collectors, items (with their
  credential config, token redacted), command-set recipients (with their item
  scope), each item's resolved recipients (dm/chat with their source: store /
  env / default), and watermarks.
- `/sat report item` — list the command-configured collector items (grouped by
  collector). Token values are never rendered.
- `/sat report item add <collector> <item_id> [--ops-token-env NAME]
  [--ops-token VALUE] [--ops-base URL]` — add an item for a collector. For the
  `changes` collector the item_id is an org id. Credentials: `--ops-token-env
  NAME` stores an env var name reference (recommended — the token stays in the
  process env); `--ops-token VALUE` stores a literal (never echoed back);
  `--ops-base` overrides the Ops endpoint. The reply warns with `⚠` when no
  token resolves for the item.
- `/sat report item rm <collector> <item_id>` — remove an item.
- `/sat report preview <collector> <item_id> --since <RFC3339> [--until <RFC3339>]`
  — collect one item over an explicit window and render the report to the
  invoking chat. **Read-only**: nothing is sent to recipients and no
  watermark/dedup is written, so it is safe to use to inspect a window's
  events and iterate on the output format (the scheduler still owns
  delivery). `--until` defaults to now; the reply shows the window, event
  count, and the rendered report (or "无事件" for an empty window).
- `/sat report recipients` — list command-set recipients (item scope, dm +
  chat), each with `added_by` and time.
- `/sat report recipients add dm [item_id] <@user|ou_xxx>` — add a DM recipient,
  optionally scoped to one item. Mentioning a user resolves to their open_id
  (same resolution as the review requester attribution); passing an `ou_`
  open_id works directly. Deduplicated on `(item_id, kind, recipient)`.
- `/sat report recipients add chat [item_id] [chat_id]` — add a group recipient,
  optionally scoped to one item; omit `chat_id` inside a group to use the
  current chat (same sensing as `/sat group mode`). An `org-…` first argument
  is the item scope (the changes collector's items are org ids); otherwise it
  is the chat_id.
- `/sat report recipients rm dm|chat [item_id] <target>` — remove a recipient.
  Removing the last `dm` recipient for a scope restores the env/default
  fallback for DM delivery; removing the last `chat` recipient disables group
  delivery for that scope again.
- `/sat help report` — new help module entry (keep `satHelpModules` in sync).
- `GET /api/report/status` — same status payload as the command, for the web UI.

All `/sat report` commands go through the existing `SATURNUS_COMMAND_ALLOWED_USERS`
gating. Manual runs reuse the same dedup and watermark machinery; they do not
re-notify events already sent by the scheduler.

### Command reference (`/sat report`)

All commands are gated by the existing `SATURNUS_COMMAND_ALLOWED_USERS` access
control. Parsing follows the current server conventions: `strings.Fields`
tokenization (`fields[2:]` = subcommand args), mention resolution via the
message `mentions` list, and current-chat sensing via `msg.ChatType`/
`msg.ChatID`.

#### `/sat report`
Run one manual pass now: for every configured collector, every configured item
of that collector, filter by watermark + dedup, and send the same rendered
report as a scheduled run to the resolved recipients. The invoking chat gets a
summary of what was sent.

| param | required | default | notes |
| --- | --- | --- | --- |
| — | no | all items + collectors | runs the full configured set |

Reuses the same watermark/dedup, so events the scheduler already sent are not
re-notified. No params to configure — scope is defined by the stored
`report_items` plus `SATURNUS_REPORT_COLLECTORS`.

#### `/sat report status`
No params. Shows module switch, interval, collectors, items (credential
config, token redacted); per `(item, collector)` watermark and last run; the
command-set recipients (with their item scope); and each item's resolved
recipients per kind with their source (`store` / `env` / `default`).

#### `/sat report item`
No params (or `list [collector]`). Lists stored items grouped by collector:
`collector/item_id`, credential config (`ops_token_env=NAME`,
`ops_token: set (hidden)`, `base=…`), `added_by`, `created_at`. A literal
token value is never rendered.

#### `/sat report item add <collector> <item_id> [--ops-token-env NAME] [--ops-token VALUE] [--ops-base URL]`
| param | required | default | notes |
| --- | --- | --- | --- |
| collector | yes | — | must be one of `SATURNUS_REPORT_COLLECTORS` |
| item_id | yes | — | the unit the collector watches; for `changes` it is an org id |
| `--ops-token-env NAME` | no | — | store an env var name reference; the token is read from that var at run time (recommended) |
| `--ops-token VALUE` | no | — | store a literal token; never echoed, never serialized |
| `--ops-base URL` | no | — | per-item Ops API base override |

Only one of `--ops-token-env` / `--ops-token` may be set. Idempotent:
re-adding an existing `(collector, item_id)` reports "already present". The
reply warns with `⚠` when no token resolves for the item (per-item ref/literal
or the module-level/ambient fallback).

#### `/sat report item rm <collector> <item_id>`
Removes a stored item; unknown `(collector, item_id)` reports "no stored
item". Watermarks and dedup keys for that item are left in place.

#### `/sat report preview <collector> <item_id> --since <RFC3339> [--until <RFC3339>]`
| param | required | default | notes |
| --- | --- | --- | --- |
| collector | yes | — | must be one of `SATURNUS_REPORT_COLLECTORS` |
| item_id | yes | — | must be a stored item of that collector |
| `--since` | yes | — | window start, RFC3339 (e.g. `2026-11-20T00:00:00Z`) |
| `--until` | no | now | window end, RFC3339; must be after `--since` |

Runs one collection over the explicit window and renders the report to the
invoking chat. **Read-only**: it never sends to recipients and never writes a
watermark or dedup key, so repeated/preview runs are safe and the scheduler
keeps full control of delivery. Empty windows reply "窗口内无事件". This is
the intended way to verify a historical window's events and iterate on the
report rendering (`/sat report item add` first, then preview, then adjust
`renderReport`).

#### `/sat report skip`
No params. Lists the stored per-collector action skip rules
(`collector: action (added_by, created_at)`); the bare form and
`list [collector]` are equivalent.

#### `/sat report skip add <collector> <action>`
Adds a skip rule: events of `action` (exact match against the Ops action
name) are dropped for **every item** of that collector before render and
send. The rule lives in `report_skips`, keyed `(collector, action)`; adding
it again reports "already present" (idempotent). Unknown collectors are
rejected up front.

Semantics of a skipped event:
- never appears in the rendered/sent report,
- never inserts a dedup key in `report_events_sent` (so it is not
  "consumed" by the skip — if the rule is later removed the event can still
  be reported on its next window only if it falls inside it),
- never blocks watermark advance (the pass still marks the window read).

The same filter applies to `/sat report preview`, so a preview reflects the
skip rules exactly like a real pass.

#### `/sat report recipients`
No params. Lists stored recipients: `item` ('' = global), `kind` (dm/chat),
`recipient`, `added_by`, `created_at`.

#### `/sat report recipients add dm [item_id] <@user|ou_xxx>`
| param | required | default | notes |
| --- | --- | --- | --- |
| item_id | no | global ('' = applies to every item) | scope the recipient to one item; recognized by the `org-` prefix |
| target | yes | — | `@user` mention, or explicit `ou_` open_id |

Resolution order: a mention in the command message (bot/`@all` excluded, same
helper as `/sat requester`) → otherwise an `ou_`-prefixed argument. Idempotent:
re-adding an existing recipient reports "already present". Adding the first
`dm` recipient for a scope switches that scope's DM delivery from the
env/default fallback to the stored list.

#### `/sat report recipients add chat [item_id] [chat_id]`
| param | required | default | notes |
| --- | --- | --- | --- |
| item_id | no | global | scope the recipient to one item; a leading `org-` argument is the item scope |
| chat_id | no | current chat, when run inside a group | must be a real group chat |

Omitted `chat_id` is only valid inside a group (`msg.ChatType == "group"`),
using `msg.ChatID`; otherwise a usage error. An explicit `chat_id` different
from the current chat is validated with `lark.GetChat` so typos fail fast
(same behavior as `/sat group mode`). Adding the first `chat` recipient
enables group delivery for that scope.

#### `/sat report recipients rm dm [item_id] <ou_xxx>`
| param | required | default | notes |
| --- | --- | --- | --- |
| item_id | no | global | scope of the recipient to remove; a leading `org-` argument is the item scope |
| open_id | yes | — | must be an existing stored `dm` recipient, else error |

Removing the last `dm` recipient of a scope restores the env/default DM
fallback for that scope.

#### `/sat report recipients rm chat [item_id] <chat_id>`
| param | required | default | notes |
| --- | --- | --- | --- |
| item_id | no | global | scope of the recipient to remove; a leading `org-` argument is the item scope |
| chat_id | yes | — | must be an existing stored `chat` recipient, else error |

Removing the last `chat` recipient of a scope disables group delivery for that
scope.

## Configuration summary

| variable | default | meaning |
| --- | --- | --- |
| `SATURNUS_REPORT_ENABLED` | 0 | module master switch |
| `SATURNUS_REPORT_COLLECTORS` | `changes` | collector names to run |
| `SATURNUS_REPORT_CHIRON_BIN` | `chiron` | chiron executable |
| `SATURNUS_REPORT_INTERVAL` | `15m` | tick interval; `0` disables scheduling |
| `SATURNUS_REPORT_OPS_TOKEN` | – | module-level Ops API key fallback (before ambient `CHIRON_OPS_TOKEN`) |
| `SATURNUS_REPORT_OPS_BASE` | chiron default | module-level Ops API base URL fallback (before ambient `CHIRON_OPS_BASE`) |
| `SATURNUS_REPORT_RECIPIENT_OPEN_IDS` | – | DM recipient fallback (command-set store wins) |
| `SATURNUS_REPORT_CHAT_IDS` | – | group recipient fallback (command-set store wins) |
| `SATURNUS_COMMAND_ALLOWED_USERS` | – | default DM recipients when nothing is configured |
| `SATURNUS_REPORT_REPORT_MODE_GROUPS` | 0 | also send to `report`-mode groups |
| `SATURNUS_REPORT_BACKFILL_ON_START` | 0 | notify the first window instead of only recording the watermark |
| `SATURNUS_REPORT_DRY_RUN` | 0 | log instead of send |

The watched items and per-item credentials are **not** env-configured: they
are command-written to `report_items` (`/sat report item add|rm`). The
module-level Ops token/base and ambient `CHIRON_OPS_TOKEN` / `CHIRON_OPS_BASE`
act as fallbacks when an item has no per-item credential.

Invalid intervals fail startup (strict parsing, consistent with
`SATURNUS_TASKS_REFRESH_INTERVAL`).

## Implementation order

1. `internal/store/report.go` — tables + watermark/dedup/recipient accessors
   (+ tests).
2. `internal/report` — `Event`/`Collector`, `changesCollector` (including the
   report-owned Ops token/base resolution and child-env injection),
   `service` loop, `notify`, `config` (+ tests; collector and notify are
   fakeable).
3. `cmd/saturnus-server/report.go` — `/sat report` commands, `/api/report/status`,
   `satHelpModules` entry, wire `Start` into `run()`.
4. README + this document marked implemented, following existing plan-doc
   conventions.

## Notes / decisions

- Event discovery goes through the chiron binary (user decision) to avoid
  duplicating the org/instance/action query logic; the `Collector` interface
  keeps a future direct-API port open.
- Chiron credentials/endpoint are owned by the report module (module-level
  `SATURNUS_REPORT_OPS_TOKEN` / `SATURNUS_REPORT_OPS_BASE` + per-item
  `ops_token_env`/`ops_token`/`ops_base` in `report_items`), injected into the
  child process environment at spawn time per chiron's env-only token contract;
  ambient `CHIRON_*` is only a fallback. The token is never logged or put on
  the command line.
- First run only establishes the watermark (user decision) so a fresh server
  does not flood recipients with historical events.
- Notification targets are command-settable and persisted (`report_recipients`,
  user decision): DM recipients and group recipients are added/removed via
  `/sat report recipients`. With nothing configured, the default is **DM to
  `SATURNUS_COMMAND_ALLOWED_USERS` only**; env vars act as the fallback layer
  and `report`-mode groups are an opt-in extra.
- The org item list is generalized to a per-collector **item** list
  (user decision): the "org item 清单" abstraction becomes a generic item, so
  a future collector whose item is not an org (region, cluster, …) has its own
  items. The list is **command-configured and persisted in `report_items`**
  (`/sat report item add|rm <collector> <item_id>`); the
  `SATURNUS_REPORT_ORGS` / `SATURNUS_REPORT_ORGS_FILE` env and the JSON file
  are removed. Each collector runs against its own configured items. The
  `changes` collector's item_id is an org id.
- Item credentials are stored both ways (user decision): `ops_token_env` (an
  env var name reference, recommended) **or** a literal `ops_token` value;
  resolution order is per-item env-ref → per-item literal → module-level
  fallback → ambient. A literal token is stored in the DB but never echoed or
  serialized (`json:"-"`), and status views only expose `HasOpsToken`/
  `TokenOK`. An item with no resolvable token is skipped at run time (logged)
  instead of failing startup; `/sat report item add` warns `⚠` when no token
  resolves.
- Each item has its own DM/group list (user decision, command-set only):
  `/sat report recipients add|rm dm|chat [item_id] …` scopes a recipient to
  one item; without `item_id` the recipient is global. Recipient scope is
  `item_id` alone (no collector dimension). An item's own list wins over the
  global store list, which wins over env, which wins over the default (per
  kind, first non-empty wins). `report_recipients` keys on
  `(item_id, kind, recipient)`; the old `org`-keyed
  `report_watermarks`/`report_recipients` tables are rebuilt in place
  (`org → item_id`) with data preserved.
- Action skip rules are **by action type, exact match, per collector**
  (user decision): `/sat report skip add|rm <collector> <action>` drops
  events of that action for every item of the collector, at the exact action
  string (no glob). Skipped events are dropped before render/send, never
  insert dedup keys, and never block watermark advance; the filter also
  applies to `/sat report preview`. Rules live in `report_skips`, keyed
  `(collector, action)`, command-configured only.
- Sensitive action params are never read or rendered; only spec/replica
  deltas are summarized.
