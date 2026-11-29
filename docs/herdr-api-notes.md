# herdr API notes (herdr 0.9.1–0.9.3, protocol 22)

What the herdr socket API and plugin runtime actually do, measured on 2026-10-01 while building
herdr-orch. Useful if you are writing a herdr plugin of your own.

All experiments ran in an isolated session (`herdr --session orchtest server`), never the
default one.

## Wire protocol

- Unix socket at `$HERDR_SOCKET_PATH`, newline-delimited JSON.
- Request `{"id","method","params"}` → `{"id","result"}` or `{"id","error":{"code","message"}}`.
- **One request per connection.** A second request on the same connection gets a broken pipe.
- `events.subscribe` holds its connection open: first line is
  `{"id":"sub","result":{"type":"subscription_started"}}`, then one event per line.
- The subscription set is fixed for the life of the connection. Changing it = reconnect.

## events.subscribe

Global (no filter): `workspace.*`, `worktree.created|opened|removed`, `tab.*`,
`pane.created|closed|updated|focused|moved|exited|agent_detected`, `layout.updated`.

Per pane (`pane_id` **required**): `pane.agent_status_changed` (optional `agent_status`
filter), `pane.output_matched` (needs `source` + `match`), `pane.scroll_changed`.

So the daemon cannot watch "all agents" with one filter: it keeps one subscription whose
set includes every watched pane and reconnects when that set changes. `pane.updated` (global)
also carries `pane.agent_status`, but it can lag the per-pane stream (seen flipping a pane
back to `idle` 100ms after `working`), so herdr-orch does not use it for status. Original note:
also carries `pane.agent_status`, but it fires for many unrelated reasons.

Event names are inconsistent on the wire — match both spellings:

```json
{"event":"pane_agent_detected","data":{"agent":"fake","pane_id":"w1:p1","type":"pane_agent_detected","workspace_id":"w1"}}
{"event":"pane.agent_status_changed","data":{"agent":"fake","agent_status":"working","pane_id":"w1:p1","workspace_id":"w1"}}
{"event":"pane_created","data":{"type":"pane_created","pane":{"pane_id":"w1:p2","agent_status":"unknown","cwd":"/private/tmp","tab_id":"w1:t1","workspace_id":"w1", "...":"..."}}}
{"event":"pane_closed","data":{"pane_id":"w1:p1","type":"pane_closed","workspace_id":"w1"}}
{"event":"pane_exited","data":{"pane_id":"w1:p2","type":"pane_exited","workspace_id":"w1"}}
{"event":"pane_updated","data":{"pane":{"agent":"pi","agent_status":"idle","agent_session":{"...":"..."}, "...":"..."}}}
```

- `pane_exited` has **no exit code**. `blocked` status changes do not carry the message passed
  to `report-agent`.

### Real agents (claude, pi, codex)

| Agent | After `agent start` | Prompt | Transitions seen |
|---|---|---|---|
| pi | idle | ok | idle → working → idle |
| codex | idle | ok | idle → working → idle |
| claude | `agent_not_ready` (blocked on folder-trust dialog) | first prompt after the dialog was **swallowed** (`agent_prompt_stalled`); retry ok | blocked → idle; working → idle |

- herdr's start result is not proof Claude Code accepts input: its first prompt could be
  swallowed, and optional startup offers ("Esc to start without it", the experimental Code
  Mode offer) hold it before the composer appears. `worker start` therefore waits until herdr
  reports idle and interactive and the composer (a `>`/`❯` line between rules) is on screen
  and unchanged for two polls, declining known offers with Esc. Dispatch then confirms a
  working transition and presses Enter if the paste is still in the composer.
- No agent emitted `done` over the API; a finished turn shows as `working → idle`.
  Settlement therefore keys on `working → idle|done` **plus** the worker's `done` message.
- `agent_prompt_stalled` does not prove the prompt was lost or delivered. Dispatch records
  it and does not blindly resend.

## agent.prompt vs fake agents

`agent.prompt` / `agent.wait` only accept agents herdr started or detected itself.
Agents created with `pane report-agent` (even after `agent rename`) are refused with
`agent_not_ready: ... is not an active named agent`. Dispatch falls back to
`pane.send_text` + `pane.send_keys enter` in that case; the integration test's fake agent
relies on that path.

## Plugin lifecycle

| Trigger | Effect on `[[startup]]` process |
|---|---|
| `plugin link` | not started |
| `server reload-config` | not started, not restarted (existing one keeps running) |
| server start | started |
| `server.live_handoff` | **new server starts a second copy; the old one keeps running** |
| `session stop` | **not killed** |

Consequences for the daemon:
- **Singleton lock with takeover**: a new daemon asks the old one to exit over `orch.sock`,
  then takes the lock (`flock`). The newest instance always wins, since it is the one
  attached to the live server.
- **Self-exit** when the herdr socket stays unreachable (server stopped).
- The CLI respawns the daemon if `orch.sock` is dead.

Startup environment:

```
HERDR_BIN_PATH=~/.local/bin/herdr
HERDR_PLUGIN_CONFIG_DIR=~/.config/herdr/plugins/config/<id>
HERDR_PLUGIN_CONTEXT_JSON={"invocation_source":"startup","correlation_id":"plugin.startup"}
HERDR_PLUGIN_EVENT=startup
HERDR_PLUGIN_ID=<id>
HERDR_PLUGIN_ROOT=<plugin dir>          (also the cwd)
HERDR_PLUGIN_STATE_DIR=~/.local/state/herdr/plugins/<id>
HERDR_SESSION=orchtest
HERDR_SOCKET_PATH=~/.config/herdr/sessions/orchtest/herdr.sock
```

- **`HERDR_PLUGIN_STATE_DIR` is not per session**, and the plugin registry
  (`~/.config/herdr/plugins.json`) is global: a plugin linked once runs in every session.
  State therefore lives in `$HERDR_PLUGIN_STATE_DIR/sessions/<HERDR_SESSION>/` (`orch.db`,
  `orch.sock`, `orch.lock`).
- Agent panes do not get `HERDR_SESSION`, only `HERDR_SOCKET_PATH`. `horch` derives the
  session from the socket path (`.../sessions/<name>/herdr.sock` → `<name>`, else `default`).

## Process cleanup

`pane.process_info` returns `shell_pid` and `foreground_processes[].pid`. After
`pane.close` on claude, pi and codex panes, all 9 recorded pids were gone within 2s.
Release verifies this the same way: record pids, close, poll `kill(pid, 0)`.

## Worktree shell selection

The fields below were checked against the **bundled herdr 0.9.3 protocol 22 schema**
on 2026-10-13 with `herdr api schema`. Local tests use synthetic socket fixtures;
this change has not been tested against a running herdr server.

- `workspace.list` returns `workspaces[].worktree.checkout_path`. Worktree metadata
  can be null; labels, IDs, and sidebar order do not identify a checkout.
- `worktree.open` accepts `path`, `cwd`, and `focus`. Its returned `workspace` must
  identify the requested checkout. Its `root_pane` is not assumed to be a shell.
- `pane.list` takes `workspace_id`. The schema has no pane kind field. Shell
  selection therefore checks `pane.process_info`: a positive `shell_pid` and
  foreground processes/group belonging only to that shell establish availability.
  Missing process information, widgets, agents, and foreground commands are skipped.
- The schema does not enumerate API error codes. A structured server refusal to
  inspect a candidate's processes makes that candidate unavailable; transport,
  cancellation, and decoding failures stop selection. No widget error code is assumed.
- A new `tab.create` root is checked for a positive shell PID, with a one-second
  bounded wait that respects cancellation, before agent startup. A failed shell
  check closes only the newly created pane. Reused shells are kept on startup failure.
- `pane.get` with a missing/null workspace ID returns a clear error. Workspace IDs
  are read from the response, never reconstructed by splitting pane IDs.

`horch worker start --worktree DIR` finds or opens the checkout's workspace without
changing focus, reuses an available shell in that checkout, or creates a tab there.
Clean paths and symlink aliases compare as the same directory. Multiple matching
workspaces require an explicit `--pane`. `--worktree` cannot be combined with
`--pane` or `--cwd`; legacy `--cwd DIR` keeps creating a tab in the caller's workspace.

## Plugin questions answered

1. **Plugin CLI subcommands?** No. The manifest supports `[[startup]]`, `[[panes]]`,
   `[[actions]]`, `[[events]]`, `[[build]]` only, and `herdr plugin` has no command hook.
   `horch` stays a standalone binary (symlinked onto `PATH` by `make install`).
2. **Does startup survive `live_handoff`?** The old process survives *and* a new one is
   started. Handled by the takeover lock above.

## Message delivery transport

Mailbox sends now distinguish accepted terminal writes from pickup. The
[herdr CLI reference](https://herdr.dev/docs/cli-reference/) documents that `agent.prompt`
honors live bracketed-paste mode and that success without waiting acknowledges writes,
not the start of an agent turn. Sends preserve the complete prompt through that API,
observe subsequent working state or mailbox acknowledgement, and make one bounded retry.
Known collapsed-paste indicators trigger Enter on the existing composer after rechecking
readiness. Legacy report-agent fallback separates text and Enter to allow paste buffering.
Transport and state-machine behavior have synthetic socket tests; they do not constitute
live verification of every installed agent UI version.
