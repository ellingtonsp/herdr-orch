package daemon

// One scenario per observed dispatch/messaging failure (see CHANGELOG "Dispatch reliability").

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ellingtonsp/herdr-orch/internal/herdr"
	"github.com/ellingtonsp/herdr-orch/internal/store"
)

const rule = "────────────────────────────────"

func claudeScreen(transcript, composer string) string {
	return transcript + "\n" + rule + "\n> " + composer + "\n" + rule + "\n  esc to interrupt\n"
}

// busyClaudeHerdr renders typed text in a Claude Code composer; Enter queues it above.
type busyClaudeHerdr struct {
	*fakeHerdr
	enterLost int // Enter keystrokes that do not reach the composer
}

func (h *busyClaudeHerdr) SendText(ctx context.Context, pane, text string) error {
	_ = h.fakeHerdr.SendText(ctx, pane, text)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.enterLost > 0 {
		h.enterLost--
		h.screens[pane] = claudeScreen("✻ Working…", text)
	} else {
		h.screens[pane] = claudeScreen("✻ Working…\n  ⎿ queued: "+text, "")
	}
	return nil
}

func newBusyClaude(x *harness) *busyClaudeHerdr {
	h := &busyClaudeHerdr{fakeHerdr: x.h}
	x.h.onKeys = func(pane string, keys []string) {
		if _, composer, ok := splitComposer(x.h.screens[pane]); ok && composer != "" && keys[0] == "enter" {
			x.h.screens[pane] = claudeScreen("✻ Working…\n  ⎿ queued: "+composer, "")
		}
	}
	x.e.h = h
	return h
}

// Failure 1: `horch send` to a busy Claude pane ended "no confirmed pickup: agent did not
// become interactive and idle". It is now typed into Claude's input queue and confirmed
// in the transcript, with Enter pressed again when the text is left in the composer.
func TestReliabilityBusyClaudeDeliveryUsesQueuedInput(t *testing.T) {
	for _, lost := range []int{0, 1} {
		t.Run(map[int]string{0: "queued", 1: "enter-lost"}[lost], func(t *testing.T) {
			x, _, m := setupDelivery(t)
			h := newBusyClaude(x)
			h.enterLost = lost
			x.e.deliveryReady = 5 * time.Second
			x.e.deliveryPickup = 2 * time.Second
			h.mu.Lock()
			h.panes[m.To].AgentStatus = "working"
			h.panes[m.To].InteractiveReady = nil
			h.screens[m.To] = claudeScreen("✻ Working…", "")
			h.mu.Unlock()
			start := time.Now()
			x.e.deliverMessage(context.Background(), m)
			if time.Since(start) > 3*time.Second {
				t.Fatalf("waited for idle: %s", time.Since(start))
			}
			got, _ := x.st.GetMessage(m.ID)
			if got.DeliveryStatus != "picked_up" || got.PickupVia != "queued_input" || got.DeliveryAttempts != 1 {
				t.Fatalf("receipt: %+v", got)
			}
			typed := h.typed[m.To]
			if len(typed) != 1 || len(h.prompts[m.To]) != 0 || !strings.Contains(typed[0], "[horch message "+m.ID+"]") || strings.Contains(typed[0], "\n") || len(typed[0]) > 700 {
				t.Fatalf("typed %q prompts %d", typed, len(h.prompts[m.To]))
			}
			if enters := len(h.keys[m.To]); enters != lost {
				t.Fatalf("enter presses = %d, want %d", enters, lost)
			}
		})
	}
	t.Run("other agents keep idle delivery", func(t *testing.T) {
		x, h, m := setupDelivery(t)
		h.mu.Lock()
		codex := "codex"
		h.panes[m.To].Agent = &codex
		h.panes[m.To].AgentStatus = "working"
		h.mu.Unlock()
		x.e.deliveryReady = 20 * time.Millisecond
		x.e.deliverMessage(context.Background(), m)
		if h.promptCount(m.To) != 0 {
			t.Fatal("typed into a busy non-Claude pane")
		}
	})
}

// shellPane adds an explicit shell pane for `worker start --pane`.
func shellPane(x *harness, id string) {
	x.h.addPane(id, "", "unknown", false)
	x.h.mu.Lock()
	x.h.panes[id].Agent = nil
	x.h.pids[id] = []int{424242}
	x.h.mu.Unlock()
}

type readCounter struct {
	*fakeHerdr
	mu     sync.Mutex
	reads  int
	before int    // reads served `loading` before the real screen
	loaded string // screen served while loading
}

func (h *readCounter) PaneRead(ctx context.Context, pane string, n int) (string, error) {
	h.mu.Lock()
	h.reads++
	r := h.reads
	h.mu.Unlock()
	if r <= h.before {
		return h.loaded, nil
	}
	return h.fakeHerdr.PaneRead(ctx, pane, n)
}

// Failure 2a: a new worker swallowed its first prompt because start returned before the
// Claude composer accepted input. Start now returns only once the composer is on screen
// and has settled.
func TestReliabilityWorkerStartReturnsWhenReadyForInput(t *testing.T) {
	x := newHarness(t)
	setupRun(x)
	shellPane(x, "w1:p5")
	h := &readCounter{fakeHerdr: x.h, before: 5, loaded: "✻ Welcome to Claude Code\n  loading MCP servers…"}
	x.e.h = h
	var w store.Worker
	x.mustOp(coord, "worker.start", WorkerStartArgs{Agent: "claude", Pane: "w1:p5", Name: "c1"}, &w)
	if w.PaneID != "w1:p5" || h.reads < h.before+2 {
		t.Fatalf("worker %+v returned after %d screen reads", w, h.reads)
	}
	x.h.mu.Lock()
	x.h.screens["w1:p6"] = "✻ Welcome to Claude Code"
	x.h.mu.Unlock()
	shellPane(x, "w1:p6")
	_, err := x.op(coord, "worker.start", WorkerStartArgs{Agent: "claude", Pane: "w1:p6", Name: "c2"})
	wantRefusal(t, err, "agent_not_ready")
}

// promptComposer leaves a dispatched paste in the composer until Enter is pressed.
type promptComposer struct {
	*fakeHerdr
	starts bool // Enter starts a turn
}

func (h *promptComposer) AgentPrompt(ctx context.Context, pane, text string) error {
	if err := h.fakeHerdr.AgentPrompt(ctx, pane, text); err != nil {
		return err
	}
	h.mu.Lock()
	h.screens[pane] = claudeScreen("", firstLine(text))
	h.mu.Unlock()
	return nil
}

func claudeWorker(x *harness, pane string, h *promptComposer) {
	x.h.addPane(pane, "claude", "idle", true)
	x.h.screens[pane] = claudeIdleScreen
	x.mustOp(coord, "worker.register", WorkerRegisterArgs{Pane: pane}, nil)
	x.h.onKeys = func(p string, keys []string) {
		if keys[0] == "enter" && h.starts {
			x.h.panes[p].AgentStatus = "working"
			x.h.screens[p] = claudeScreen("✻ Working…", "")
		}
	}
	x.e.h = h
	x.e.submitConfirm = time.Second
}

// Failure 2b: a dispatched paste was left unsubmitted. Dispatch now presses Enter for
// text sitting in the composer and confirms the agent went to working; otherwise it
// refuses and fences the dispatch instead of reporting success.
func TestReliabilityDispatchConfirmsSubmission(t *testing.T) {
	x := newHarness(t)
	setupRun(x)
	h := &promptComposer{fakeHerdr: x.h, starts: true}
	claudeWorker(x, "w1:p2", h)
	var task store.Task
	x.mustOp(coord, "task.create", TaskCreateArgs{Title: "A", Spec: "do A"}, &task)
	var d store.Dispatch
	x.mustOp(coord, "dispatch", DispatchArgs{Task: task.ID, To: "w1:p2"}, &d)
	if d.Status != store.DispatchDispatched || len(x.h.prompts["w1:p2"]) != 1 || len(x.h.keys["w1:p2"]) != 1 {
		t.Fatalf("dispatch %+v prompts %d keys %v", d, len(x.h.prompts["w1:p2"]), x.h.keys["w1:p2"])
	}

	h.starts = false
	x.h.panes["w1:p2"].AgentStatus = "idle"
	x.e.setStatus("w1:p2", "idle")
	x.e.submitConfirm = 100 * time.Millisecond
	var t2 store.Task
	x.mustOp(coord, "task.create", TaskCreateArgs{Title: "B", Spec: "do B"}, &t2)
	x.h.addPane("w1:p3", "claude", "idle", true)
	x.h.screens["w1:p3"] = claudeIdleScreen
	x.mustOp(coord, "worker.register", WorkerRegisterArgs{Pane: "w1:p3"}, nil)
	_, err := x.op(coord, "dispatch", DispatchArgs{Task: t2.ID, To: "w1:p3"})
	wantRefusal(t, err, "dispatch_unconfirmed")
	if got := x.task(t2.ID); got.Status == store.TaskDispatched {
		t.Fatalf("unconfirmed dispatch left task %s", got.Status)
	}
}

// Failure 3: a startup dialog ("Esc to start without it", the experimental Code Mode
// offer) blocked worker start, which returned a null result. Known dialogs are declined;
// an unrecognized one is a clear error.
func TestReliabilityWorkerStartDeclinesStartupDialogs(t *testing.T) {
	x := newHarness(t)
	setupRun(x)
	shellPane(x, "w1:p5")
	x.h.screens["w1:p5"] = "Connect your editor for a better experience\n\n  Enter to set it up · Esc to start without it"
	x.h.onKeys = func(pane string, keys []string) {
		if keys[0] != "escape" {
			return
		}
		switch {
		case strings.Contains(x.h.screens[pane], "start without it"):
			x.h.screens[pane] = "Try Code Mode (experimental)?\n ❯ 1. Yes, enable it\n   2. No thanks\n Enter to confirm · Esc to cancel"
		case strings.Contains(x.h.screens[pane], "Code Mode"):
			x.h.screens[pane] = claudeIdleScreen
		}
	}
	var w store.Worker
	x.mustOp(coord, "worker.start", WorkerStartArgs{Agent: "claude", Pane: "w1:p5", Name: "c1"}, &w)
	if w.PaneID != "w1:p5" || strings.Join(x.h.keys["w1:p5"], ",") != "escape,escape" {
		t.Fatalf("worker %+v keys %v", w, x.h.keys["w1:p5"])
	}

	shellPane(x, "w1:p6")
	x.h.screens["w1:p6"] = "Choose the text style\n ❯ 1. Dark mode\n   2. Light mode\n Enter to confirm · Esc to cancel"
	_, err := x.op(coord, "worker.start", WorkerStartArgs{Agent: "claude", Pane: "w1:p6", Name: "c2"})
	wantRefusal(t, err, "startup_dialog")
	if !strings.Contains(err.Error(), "Choose the text style") || len(x.h.keys["w1:p6"]) != 0 {
		t.Fatalf("err %v keys %v", err, x.h.keys["w1:p6"])
	}
	if _, err := x.st.GetWorker("w1:p6"); err == nil {
		t.Fatal("registered a worker held by an unknown dialog")
	}
}

type busyShell struct {
	*fakeHerdr
	mu    sync.Mutex
	busy  int // process_info calls that still report a foreground command
	calls int
}

func (h *busyShell) ProcessInfo(ctx context.Context, pane string) (herdr.ProcessInfo, error) {
	info, err := h.fakeHerdr.ProcessInfo(ctx, pane)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls++
	if h.calls <= h.busy {
		info.ForegroundProcessGroupID = 777
		info.ForegroundProcesses = append(info.ForegroundProcesses, struct {
			PID  int    `json:"pid"`
			Name string `json:"name"`
		}{PID: 777, Name: "make"})
	}
	return info, err
}

// Failure 4: `worker start --pane` right after the shell was created or ran a long
// command failed with "pane is not an available shell". It now waits, bounded.
func TestReliabilityWorkerStartPaneWaitsForShell(t *testing.T) {
	x := newHarness(t)
	setupRun(x)
	shellPane(x, "w1:p5")
	h := &busyShell{fakeHerdr: x.h, busy: 5}
	x.e.h = h
	x.e.shellWait = 2 * time.Second
	var w store.Worker
	x.mustOp(coord, "worker.start", WorkerStartArgs{Agent: "pi", Pane: "w1:p5", Name: "p1"}, &w)
	if w.PaneID != "w1:p5" {
		t.Fatalf("worker %+v", w)
	}
	shellPane(x, "w1:p6")
	h.busy, h.calls = 1<<30, 0
	x.e.shellWait = 30 * time.Millisecond
	_, err := x.op(coord, "worker.start", WorkerStartArgs{Agent: "pi", Pane: "w1:p6", Name: "p2"})
	wantRefusal(t, err, "pane_busy")
	if !strings.Contains(err.Error(), "make") {
		t.Fatalf("refusal does not name the foreground command: %v", err)
	}
}

func escalations(x *harness, subject string) int {
	n := 0
	for _, m := range x.inbox(coord) {
		if m.Kind == store.KindEscalation && strings.Contains(m.Subject, subject) {
			n++
		}
	}
	return n
}

// Failure 6: idle escalations every 3 minutes for workers legitimately waiting on a
// background shell or an open `horch ask`. Suppressed while either holds; reported once
// if the wait outlasts IdleWaitBound.
func TestReliabilityIdleEscalationSuppressedWhileWaiting(t *testing.T) {
	setup := func(t *testing.T) (*harness, store.Task) {
		x := newHarness(t)
		setupRun(x, "w1:p2")
		var task store.Task
		x.mustOp(coord, "task.create", TaskCreateArgs{Title: "A", Spec: "do A"}, &task)
		x.mustOp(coord, "dispatch", DispatchArgs{Task: task.ID, To: "w1:p2"}, nil)
		x.status("w1:p2", "working")
		return x, task
	}
	t.Run("background shell", func(t *testing.T) {
		x, _ := setup(t)
		x.h.screens["w1:p2"] = claudeScreen("⏺ Started the integration suite in the background", "") + "  1 shell still running\n"
		x.status("w1:p2", "idle")
		for i := 0; i < 9; i++ {
			x.advance(3 * time.Minute)
		}
		if n := escalations(x, "idle on task") + escalations(x, "waiting on task"); n != 0 {
			t.Fatalf("escalated %d times while a background shell runs", n)
		}
		x.advance(4 * time.Minute) // 31 minutes idle
		x.advance(3 * time.Minute)
		if n := escalations(x, "waiting on task"); n != 1 {
			t.Fatalf("bounded wait escalations = %d, want 1", n)
		}
	})
	t.Run("open ask", func(t *testing.T) {
		x, _ := setup(t)
		x.status("w1:p2", "idle")
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			raw, _ := json.Marshal(AskArgs{Question: "which database?", TimeoutMS: 60_000})
			_, _ = x.e.Ops()["ask"](ctx, "w1:p2", raw)
		}()
		deadline := time.Now().Add(2 * time.Second)
		for {
			x.e.mu.Lock()
			n := x.e.asking["w1:p2"]
			x.e.mu.Unlock()
			if n > 0 || time.Now().After(deadline) {
				break
			}
			time.Sleep(time.Millisecond)
		}
		x.advance(4 * time.Minute)
		if n := escalations(x, "idle on task"); n != 0 {
			t.Fatalf("escalated %d times during an open ask", n)
		}
		cancel()
		<-done
		x.advance(time.Second)
		if n := escalations(x, "idle on task"); n != 1 {
			t.Fatalf("idle escalation after the ask ended = %d, want 1", n)
		}
	})
}

type trustPrompt struct{ *fakeHerdr }

func (h *trustPrompt) AgentStart(ctx context.Context, name, kind, pane string, args []string) (herdr.Pane, error) {
	_, _ = h.fakeHerdr.AgentStart(ctx, name, kind, pane, args)
	h.mu.Lock()
	h.panes[pane].AgentStatus = "blocked"
	h.screens[pane] = "Do you trust the files in this folder?\n ❯ 1. Yes, proceed\n   2. No, exit\n Enter to confirm · Esc to exit"
	h.mu.Unlock()
	return herdr.Pane{}, &herdr.Error{Code: "agent_not_ready", Message: "agent " + name + " is blocked during startup"}
}

// A trust decision is never answered for the operator: the worker is registered and
// escalated, as before dialog handling.
func TestReliabilityWorkerStartLeavesTrustDialogToOperator(t *testing.T) {
	x := newHarness(t)
	setupRun(x)
	shellPane(x, "w1:p5")
	x.e.h = &trustPrompt{fakeHerdr: x.h}
	var w store.Worker
	x.mustOp(coord, "worker.start", WorkerStartArgs{Agent: "claude", Pane: "w1:p5", Name: "c1"}, &w)
	if w.PaneID != "w1:p5" || len(x.h.keys["w1:p5"]) != 0 || escalations(x, "blocked at startup") != 1 {
		t.Fatalf("worker %+v keys %v", w, x.h.keys["w1:p5"])
	}
}
