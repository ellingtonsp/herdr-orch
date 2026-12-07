package daemon

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/ellingtonsp/herdr-orch/internal/config"
	"github.com/ellingtonsp/herdr-orch/internal/rpc"
	"github.com/ellingtonsp/herdr-orch/internal/store"
)

const ownerApp, ownerToken = "owner-app", "a-long-random-token"

// serveOn answers x's engine on a real socket, as the daemon does.
func serveOn(t *testing.T, x *harness) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "horch-callers-")
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go Serve(ctx, ln, x.e)
	t.Cleanup(func() { cancel(); ln.Close(); os.RemoveAll(dir) })
	return sock
}

func as(t *testing.T, sock, op string, who rpc.Who, args, out any) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return rpc.CallAs(ctx, sock, op, who, args, out)
}

func refused(t *testing.T, err error, code string) {
	t.Helper()
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != code {
		t.Fatalf("want refusal %s, got %v", code, err)
	}
}

func TestReservedCallerNeedsItsToken(t *testing.T) {
	x := newHarness(t)
	x.user.ReservedCallers = map[string]string{ownerApp: config.HashCallerToken(ownerToken)}
	sock := serveOn(t, x)

	// Every operation, not only gates: the name alone is worth nothing.
	for _, op := range []string{"run.list", "gate.list", "inbox", "gate.resolve"} {
		refused(t, as(t, sock, op, rpc.Who{Caller: ownerApp}, nil, nil), "reserved_caller")
		refused(t, as(t, sock, op, rpc.Who{Caller: ownerApp, Token: "a guess"}, nil, nil), "reserved_caller")
	}
	if err := as(t, sock, "run.list", rpc.Who{Caller: ownerApp, Token: ownerToken}, nil, nil); err != nil {
		t.Fatalf("the token holder was refused: %v", err)
	}
	// Other names work as before, and a token does nothing for them.
	if err := as(t, sock, "run.list", rpc.Who{Caller: "w1:p2"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := as(t, sock, "run.list", rpc.Who{Token: ownerToken}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := x.e.ReservedCallers(); !slices.Equal(got, []string{ownerApp}) {
		t.Fatalf("reserved callers: %v", got)
	}
}

func TestReservedGateIsResolvedOnlyByItsTokenHolder(t *testing.T) {
	x := newHarness(t)
	x.user.ReservedCallers = map[string]string{ownerApp: config.HashCallerToken(ownerToken)}
	sock := serveOn(t, x)
	setupRun(x, "w1:p2")
	var task store.Task
	x.mustOp(coord, "task.create", TaskCreateArgs{Title: "Deploy"}, &task)

	refused(t, as(t, sock, "gate.create", rpc.Who{Caller: coord}, GateCreateArgs{Task: task.ID, Question: "Merge?", Resolver: "nobody"}, nil), "unknown_resolver")
	var g store.Gate
	if err := as(t, sock, "gate.create", rpc.Who{Caller: coord}, GateCreateArgs{Task: task.ID, Question: "Merge the Acme deploy?", Options: []string{"merge", "hold"}, Resolver: ownerApp}, &g); err != nil {
		t.Fatal(err)
	}
	if g.Resolver != ownerApp {
		t.Fatalf("gate not reserved: %+v", g)
	}
	resolve := GateResolveArgs{ID: g.ID, Decision: "merge"}
	// The bot that made it, a worker, a terminal, and a token sent under another name.
	for _, who := range []rpc.Who{{Caller: coord}, {Caller: "w1:p2"}, {Caller: "human"}, {}, {Caller: coord, Token: ownerToken}} {
		refused(t, as(t, sock, "gate.resolve", who, resolve, nil), "gate_reserved")
	}
	refused(t, as(t, sock, "gate.resolve", rpc.Who{Caller: ownerApp}, resolve, nil), "reserved_caller")
	if x.task(task.ID).Status != store.TaskBlocked {
		t.Fatalf("a refused resolve unblocked the task: %s", x.task(task.ID).Status)
	}
	var done store.Gate
	if err := as(t, sock, "gate.resolve", rpc.Who{Caller: ownerApp, Token: ownerToken}, resolve, &done); err != nil {
		t.Fatal(err)
	}
	if done.Status != store.GateResolved || done.Decision != "merge" || done.DecidedBy != ownerApp || done.Resolver != ownerApp {
		t.Fatalf("resolved gate: %+v", done)
	}

	// An ordinary gate is as it was: anyone resolves it, and it is told apart by its fields.
	var other store.Task
	x.mustOp(coord, "task.create", TaskCreateArgs{Title: "Other"}, &other)
	var plain store.Gate
	x.mustOp(coord, "gate.create", GateCreateArgs{Task: other.ID, Question: "ok?"}, &plain)
	if err := as(t, sock, "gate.resolve", rpc.Who{Caller: coord}, GateResolveArgs{ID: plain.ID, Decision: "yes"}, &plain); err != nil {
		t.Fatal(err)
	}
	if plain.Resolver != "" || plain.DecidedBy != coord {
		t.Fatalf("plain gate: %+v", plain)
	}
}

func TestAConfigThatStopsReadingKeepsNamesReserved(t *testing.T) {
	x := newHarness(t)
	x.user.ReservedCallers = map[string]string{ownerApp: config.HashCallerToken(ownerToken)}
	sock := serveOn(t, x)
	if err := as(t, sock, "run.list", rpc.Who{Caller: ownerApp, Token: ownerToken}, nil, nil); err != nil {
		t.Fatal(err)
	}
	x.e.cfg.UserConfig = func() (config.Config, error) { return config.Config{}, errors.New("invalid TOML") }
	refused(t, as(t, sock, "run.list", rpc.Who{Caller: ownerApp}, nil, nil), "reserved_caller")
	if err := as(t, sock, "run.list", rpc.Who{Caller: ownerApp, Token: ownerToken}, nil, nil); err != nil {
		t.Fatal(err)
	}
}

func TestAChangedReservationIsNoticed(t *testing.T) {
	x := newHarness(t)
	x.user.ReservedCallers = map[string]string{ownerApp: config.HashCallerToken(ownerToken)}
	x.e.ReservedCallers()
	x.e.ReservedCallers()
	x.drain()
	if len(x.h.notes) != 0 {
		t.Fatalf("an unchanged set was announced: %v", x.h.notes)
	}
	// Someone gives the name a token of their own.
	x.user.ReservedCallers = map[string]string{ownerApp: config.HashCallerToken("another token")}
	x.e.ReservedCallers()
	x.drain()
	if len(x.h.notes) != 1 || x.h.notes[0] != "horch: reserved callers changed" {
		t.Fatalf("notes: %v", x.h.notes)
	}
	if ok, err := x.e.checkCaller(ownerApp, ownerToken); ok || err == nil {
		t.Fatal("the old token still proved the name")
	}
}
