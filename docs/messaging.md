# Message delivery and acknowledgement

`horch send` stores the message before attempting terminal delivery. Pane recipients get a
background delivery job, serialized per pane. A busy Claude Code agent (status `working`,
`interactive_ready` not false) is not waited out: Claude Code queues text submitted while it
works and reads it at its next turn. The job types the message as a single line (line breaks
would submit early; bodies over 400 bytes are cut with a pointer to `horch inbox`) and presses
Enter. It then reads the pane: the `[horch message ID]` marker above the composer confirms
pickup (`picked_up`, via `queued_input`); the marker still in the composer gets Enter again
(at most twice); a marker already on screen is never typed again. Other busy agents have no
input queue and can finish their current turn; startup hooks, unknown status and blocked
dialogs are not input-ready states. The job waits
up to two minutes per attempt for two consecutive idle/done readiness observations, 500 ms
apart. Worker restart/release reservations also block terminal delivery; lifecycle activity
is not pickup evidence. Where herdr exposes `interactive_ready`, it must not be false.

```sh
horch send --to worker-a --body "Please inspect the new test failure." --wait-pickup
horch send --to worker-a --body - --wait-pickup --timeout 5m < message.txt
horch inbox --all --json
```

Delivery and pickup are separate evidence:

| Receipt | Meaning |
|---|---|
| `queued` | Stored durably; waiting for the recipient to read it or become ready. |
| `submitting` | A terminal submission attempt began; its outcome is not yet confirmed. |
| `delivered` | The terminal API accepted the submission; this alone does not prove a new agent turn. |
| `picked_up` | Recipient read/acknowledgement (`pickup_via=read`) or observed working state after submission (`pickup_via=working`). |
| `undelivered` | Pickup could not be confirmed after the retry, or a restart left the previous write uncertain. |

`inbox` shows the receipt status. JSON also includes `delivery_attempts`, `delivered_at`,
`picked_up_at`, `pickup_via`, `delivery_error` and the independent mailbox `read_at`.
A working-state pickup is evidence of activity, not proof the agent understood the message;
it leaves the mailbox unread. A later `check` or `ack` still consumes it.

After submission, pickup is observed for ten seconds. The job makes at most two terminal
submission attempts. On retry, Claude/Codex collapsed-paste indicators or the current
message marker cause Enter to be sent to the existing composer, without pasting a duplicate.
Otherwise the same message ID and body are submitted once more after readiness. If pickup
remains unconfirmed, the coordinator receives an `undelivered` escalation. Inspect the pane
before manually resending: unconfirmed delivery can still have reached the agent.

The normal transport is herdr's `agent.prompt`, which preserves multiline content and handles
live bracketed-paste mode. Legacy report-agent integrations retain single-line text input,
with a delay between text and Enter. A restart resumes jobs with no submission attempt;
it escalates uncertain in-flight submissions rather than replaying them.

`--wait-pickup` waits for all recipients and exits nonzero on `undelivered` or
`pickup_timeout`. Its default wait is 4m25s; `--timeout` changes the caller's wait, not the
background job. Disconnecting or timing out does not discard the message. Check `inbox`
before sending it again. Human recipients remain mailbox-only and require a read/ack.

Replies use the same receipts. A reply consumed by a still-running `horch ask` is marked
read and does not need terminal input. If the original ask has ended, the reply remains in
the mailbox and is delivered when the agent becomes ready.

## Queued steering

`horch send --kind steer` queues a note for a worker that is in the middle of a task. It does
not wait for the agent to be idle and is never typed into the terminal; the worker's own
hook delivers it at the next turn boundary.

```sh
horch send --to worker-a --kind steer --subject "scope" --body "Skip the flaky test; note it in your report."
horch inbox
```

| Receipt | Meaning |
|---|---|
| `queued` | Stored; waiting for the worker's next hook call. |
| `injected` | The hook printed it to the model (`injected_at`, `inject_count`). |
| `acknowledged` | A later hook call confirmed the earlier print succeeded (`acked_at`). |

`--wait-pickup` is refused for steering and recipients must be panes or worker names.
Steer notes are not part of the consuming mailbox: `check`, `ack` and unread badges ignore them.

**Opt in** with `steering = true` in `~/.config/horch/config.toml` (default off, so nothing
changes for existing users). `horch worker start --agent claude` then writes
`<state>/steer/claude-steer.json` and launches Claude Code with `--settings` pointing at it,
unless you already pass your own `--settings`. The file registers `horch hook claude-steer`
on two Claude Code hooks:

- `PostToolUse` runs after every tool call, so a long turn picks up a note within one tool call.
- `UserPromptSubmit` covers the start of a turn (a worker that was idle or just got a prompt).

Both accept JSON `hookSpecificOutput.additionalContext`, which Claude Code adds to the model's
context as hook-provided context rather than as a user message. (Plain stdout is only
context for `UserPromptSubmit`, and `PostToolUse` stdout is not shown to the model, so the hook
always emits the JSON form.) The note is framed as an orchestrator note with each id and subject.
The hook identifies the worker through `HORCH_AS` or `HERDR_PANE_ID` and never fails or blocks
the agent: if the daemon is down it prints nothing and exits 0.

Delivery is exactly once in order in the normal path. The daemon marks notes `injected` on
pull; the hook records the printed ids in `<state>/steer/<pane>.state` (under a file lock, so
concurrent hooks serialize) and sends them back as acknowledgements on its next call. A failed
print releases the notes to `queued`. A hook that dies after the pull but before recording
re-injects the unacknowledged notes, so a crash can duplicate a note but never lose one.

Workers that were started without the hook, and every non-Claude agent (Codex is unsupported
for steering), fall back to today's behavior: the note is sent as an ordinary `note` with a
`steer:` subject and waits for the agent to be idle. Restarted workers keep the hook because
`--settings` is part of their saved launch arguments.

## One consumer per mailbox

A destructive `check --wait` holds a daemon lease for its recipient mailbox until the RPC
returns, times out or disconnects. A second destructive check or ack is refused with
`mailbox_busy`, naming the holder's command and hostname/PID. A daemon restart releases
these connection-scoped leases; reconnecting clients must acquire them again.

```sh
horch check --wait --timeout 30m       # one consuming coordinator loop
horch check --peek                    # inspect without consuming
horch check --peek --wait             # wait without claiming the mailbox
horch ack --id m12                    # acknowledge a specific message addressed to you
```

Ack is idempotent and recipient-scoped. `check --peek` and `inbox` never mark messages read.
Plain `check` retains its existing consuming behavior, but cannot steal messages while a
waiter holds the lease. This lease prevents concurrent consumers; it does not promise
exactly-once delivery if a client disconnects after the database read but before receiving
its response. For explicit processing acknowledgement, use peek followed by ack.

## Late completion reports and launch metadata

`horch done --task t12 --body -` accepts a report after that task's latest dispatch has
closed. It appends a late note associated with that dispatch and notifies the coordinator.
The existing task result, attempt count and dispatch settlement do not change, including
when the late report uses `--failed`. Only that dispatch's assignee can report. Without
`--task`, done still resolves the caller's active dispatch; specify the task for a late note.
`horch dispatch show --task t12 --json` includes the complete associated `reports` history.

```sh
horch worker start --agent codex --name worker-a --worktree ../myapp-a \
  --account account-a --profile profile-a --model model-id
```

`--account` and `--profile` are recorded labels, not authentication or account-switching
commands. Put agent-specific selection flags after `--`. Account, profile and model values
are also captured from `--account`, `--profile`, and `--model`/`-m` launch arguments.
`--model` before the separator adds the agent's `--model` option unless one is already
present; a model supplied in the agent arguments takes precedence. Values are supplied
launch metadata, not verified account identity or proof of the effective runtime model.
They are saved alongside restart launch arguments on the worker and snapshotted on each
dispatch. Restart replacements retain the snapshot; release hand-offs preserve each
worker's identity. Metadata is included in completion
and late-report notifications. Do not put credentials in these labels.

The messaging migrations follow the released dispatch-hold and worker-lifecycle migrations;
existing holds, usage-cap notices, restart reservations and hand-off receipts are preserved.
