package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ellingtonsp/herdr-orch/internal/herdr"
	"github.com/ellingtonsp/herdr-orch/internal/store"
)

// awaitShell waits, bounded by shellWait, for pane to become an available shell. A pane
// whose shell was just created, or that just ran a long command, is briefly busy.
func (e *Engine) awaitShell(ctx context.Context, pane string) error {
	ctx, cancel := context.WithTimeout(ctx, e.shellWait)
	defer cancel()
	var last herdr.ProcessInfo
	var lastErr error
	began := time.Now()
	for {
		info, err := e.h.ProcessInfo(ctx, pane)
		if err == nil && info.AvailableShell() {
			if waited := time.Since(began); waited >= time.Second {
				e.logf("pane %s: shell available after %s", pane, waited.Round(100*time.Millisecond))
			}
			return nil
		}
		if herdr.ErrCode(err) == "pane_not_found" {
			return refusal("unknown_pane", "pane %s: %v", pane, err)
		}
		last, lastErr = info, err
		select {
		case <-ctx.Done():
			what := "a foreground process is running"
			if lastErr != nil && !errors.Is(lastErr, context.DeadlineExceeded) {
				what = lastErr.Error()
			} else if last.ShellPID <= 0 {
				what = "no shell has started"
			} else if names := foregroundNames(last); names != "" {
				what = "foreground: " + names
			}
			return refusal("pane_busy", "pane %s is not an available shell after %s (%s)", pane, e.shellWait, what)
		case <-time.After(e.startPoll):
		}
	}
}

func foregroundNames(p herdr.ProcessInfo) string {
	var out []string
	for _, f := range p.ForegroundProcesses {
		if f.PID != p.ShellPID && f.Name != "" {
			out = append(out, f.Name)
		}
	}
	return strings.Join(out, ", ")
}

// agentReady reports whether herdr considers the pane's agent idle and interactive.
func (e *Engine) agentReady(ctx context.Context, pane string) (status string, ready bool, err error) {
	p, err := e.h.PaneGet(ctx, pane)
	if err != nil {
		return "", false, err
	}
	status = p.AgentStatus
	if p.Agent == nil || *p.Agent == "" || (status != "idle" && status != "done") || (p.InteractiveReady != nil && !*p.InteractiveReady) {
		return status, false, nil
	}
	a, err := e.h.AgentGet(ctx, pane)
	if err == nil {
		if a.AgentStatus != "" {
			status = a.AgentStatus
		}
		if (a.InteractiveReady != nil && !*a.InteractiveReady) || (a.AgentStatus != "" && a.AgentStatus != "idle" && a.AgentStatus != "done") {
			return status, false, nil
		}
	} else if herdr.ErrCode(err) != "agent_not_found" && herdr.ErrCode(err) != "agent_not_ready" {
		return status, false, err
	}
	return status, true, nil
}

// errStartupBlocked marks an agent that herdr reports blocked behind a dialog horch does
// not answer (for example folder trust). The worker is registered and escalated.
var errStartupBlocked = errors.New("blocked at startup")

// awaitAgentReady returns once a freshly started agent is ready for its first prompt:
// herdr reports it idle and interactive, and (for Claude Code) its composer is on screen
// and the screen has settled for two polls. Known optional startup dialogs are declined on
// the way. An unrecognized dialog, or no readiness within startReady, is a clear error.
//
// herdrBlocked says herdr's start already reported the agent blocked (for example at
// folder trust); unless the screen shows a known optional dialog, that is returned as
// errStartupBlocked at once.
func (e *Engine) awaitAgentReady(ctx context.Context, pane, agent string, herdrBlocked bool) error {
	ctx, cancel := context.WithTimeout(ctx, e.startReady)
	defer cancel()
	needComposer := agent == "claude"
	dismissed := map[string]int{}
	var dialogSince, lastDismiss time.Time
	prev, screen := "", ""
	stable := 0
	for {
		text, readErr := e.h.PaneRead(ctx, pane, 40)
		if readErr == nil {
			screen = text
		}
		if d, ok := detectStartupDialog(screen); ok && readErr == nil {
			if dismissed[d.name] >= 3 {
				return refusal("startup_dialog", "agent in %s keeps showing the %s after %d declines:\n%s", pane, d.name, dismissed[d.name], lastLines(screen, 12))
			}
			dismissed[d.name]++
			e.logf("worker %s: declining startup dialog (%s)", pane, d.name)
			if err := e.h.SendKeys(ctx, pane, d.keys...); err != nil {
				return refusal("startup_dialog", "could not dismiss the %s in %s: %v", d.name, pane, err)
			}
			stable, prev, dialogSince, lastDismiss = 0, "", time.Time{}, time.Now()
		} else {
			status, ready, err := e.agentReady(ctx, pane)
			if err != nil && ctx.Err() == nil {
				return err
			}
			transcript, input, composer := splitComposer(screen)
			// herdr's status may still show a dialog just declined; give it a moment.
			settled := lastDismiss.IsZero() || time.Since(lastDismiss) >= e.dialogPatience
			// Compare only what the agent drew above and in its input box: a footer or
			// another agent's spinner may change on every poll.
			view := status
			if needComposer {
				view = transcript + "\x00" + input
			}
			switch {
			case (status == "blocked" || (herdrBlocked && len(dismissed) == 0)) && settled:
				return errStartupBlocked
			case ready && (!needComposer || composer) && readErr == nil:
				if view == prev {
					stable++
				} else {
					stable = 1
				}
				if stable >= 2 {
					return nil
				}
			default:
				stable = 0
			}
			prev = view
			if readErr == nil && !composer && looksLikeDialog(screen) {
				if dialogSince.IsZero() {
					dialogSince = time.Now()
				} else if time.Since(dialogSince) >= e.dialogPatience {
					return refusal("startup_dialog", "agent in %s is held by an unrecognized startup dialog; answer it in the pane or release the worker:\n%s", pane, lastLines(screen, 12))
				}
			} else {
				dialogSince = time.Time{}
			}
		}
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return refusal("agent_not_ready", "agent in %s was not ready for input within %s; last screen:\n%s", pane, e.startReady, lastLines(screen, 12))
			}
			return ctx.Err()
		case <-time.After(e.startPoll):
		}
	}
}

// confirmSubmitted waits for evidence that a dispatched prompt started a turn: a working
// (or blocked) status, a working event after seq, or the worker's report. When the prompt
// text sits unsubmitted in the composer it presses Enter (at most twice).
func (e *Engine) confirmSubmitted(ctx context.Context, d store.Dispatch, seq uint64) error {
	if e.submitConfirm <= 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, e.submitConfirm)
	defer cancel()
	marker := "[horch dispatch " + d.ID + " "
	enters, pendingSeen := 0, 0
	screen := ""
	for {
		if e.workingGeneration(d.PaneID) > seq {
			return nil
		}
		if cur, err := e.st.GetDispatch(d.ID); err == nil && (cur.SawWorking || cur.DoneMessageID != "" || !cur.Active()) {
			return nil
		}
		if p, err := e.h.PaneGet(ctx, d.PaneID); err == nil && (p.AgentStatus == "working" || p.AgentStatus == "blocked") {
			return nil
		}
		if text, err := e.h.PaneRead(ctx, d.PaneID, 40); err == nil {
			screen = text
			_, composer, ok := splitComposer(text)
			pending := ok && (strings.Contains(composer, marker) || pendingComposer(composer, ""))
			if !ok {
				pending = pendingComposer(text, "") && !strings.Contains(strings.ToLower(text), "esc to interrupt")
			}
			if pending {
				pendingSeen++
			} else {
				pendingSeen = 0
			}
			// One poll of grace: herdr's own Enter may still be in flight.
			if pendingSeen >= 2 && enters < 2 {
				enters, pendingSeen = enters+1, 0
				e.logf("dispatch %s: prompt sits unsubmitted in %s; pressing Enter (%d)", d.ID, d.PaneID, enters)
				if err := e.h.SendKeys(ctx, d.PaneID, "enter"); err != nil {
					return fmt.Errorf("submit pending prompt: %w", err)
				}
			}
		}
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return fmt.Errorf("agent did not start working within %s (Enter pressed %d time(s)); last screen:\n%s", e.submitConfirm, enters, lastLines(screen, 8))
			}
			return ctx.Err()
		case <-time.After(e.startPoll):
		}
	}
}
