package daemon

import (
	"context"
	"time"

	"github.com/ellingtonsp/herdr-orch/internal/store"
)

// idleWaitRecheck limits screen reads while a worker sits idle in a legitimate wait.
const idleWaitRecheck = 30 * time.Second

// idleWaitNote caches the last background-job check for a dispatch.
type idleWaitNote struct {
	at    int64 // store time (ms) of the check
	shell bool
}

// legitimateWaitLocked names what an idle worker is legitimately waiting on, or "".
// An open `horch ask` blocks until answered; Claude Code's "N shell(s), N monitor(s) still
// running" notice means the agent ended its turn to wait on background jobs it started.
func (e *Engine) legitimateWaitLocked(d store.Dispatch, now int64) string {
	if e.asking[d.PaneID] > 0 {
		return "an open `horch ask`"
	}
	note, ok := e.idleWaits[d.ID]
	if !ok || now-note.at >= idleWaitRecheck.Milliseconds() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		screen, err := e.h.PaneRead(ctx, d.PaneID, 40)
		cancel()
		note = idleWaitNote{at: now, shell: err == nil && backgroundJobRunning(screen)}
		e.idleWaits[d.ID] = note
	}
	if note.shell {
		return "a background shell or monitor still running in its pane"
	}
	return ""
}

func (e *Engine) beginAsk(pane string) func() {
	e.asking[pane]++
	return func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.asking[pane]--; e.asking[pane] <= 0 {
			delete(e.asking, pane)
		}
	}
}
