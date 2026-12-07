package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ellingtonsp/herdr-orch/internal/client"
	"github.com/ellingtonsp/herdr-orch/internal/rpc"
	"github.com/ellingtonsp/herdr-orch/internal/store"
)

func refusedCLI(t *testing.T, err error, code string) {
	t.Helper()
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != code {
		t.Fatalf("want refusal %s, got %v", code, err)
	}
}

// The whole path a decision app takes: reserve a name, have a gate reserved for it, and
// resolve the gate with the token file, while everyone else is refused.
func TestCallerReserveAndReservedGateCLI(t *testing.T) {
	t.Setenv("HORCH_CONFIG", filepath.Join(t.TempDir(), "config.toml"))
	t.Setenv(rpc.TokenFileEnv, "")
	startLeaseCLIDaemon(t)
	tokenFile := filepath.Join(t.TempDir(), "owner.token")
	out := mustHorch(t, "human", "caller", "reserve", "owner-app", "--token-file", tokenFile)
	token, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, strings.TrimSpace(string(token))) {
		t.Fatal("the token was printed")
	}
	_, err = horch(t, "human", "caller", "reserve", "owner-app", "--token-file", tokenFile)
	refusedCLI(t, err, "not_reserved")

	mustHorch(t, "w1:p1", "run", "create", "--title", "acme deploy")
	var task store.Task
	if err := json.Unmarshal([]byte(mustHorch(t, "w1:p1", "task", "create", "--title", "Deploy", "--json")), &task); err != nil {
		t.Fatal(err)
	}
	_, err = horch(t, "w1:p1", "gate", "create", "--task", task.ID, "--question", "Merge?", "--resolver", "someone-else")
	refusedCLI(t, err, "unknown_resolver")
	var g store.Gate
	out = mustHorch(t, "w1:p1", "gate", "create", "--task", task.ID, "--question", "Merge the Acme deploy?", "--options", "merge,hold", "--resolver", "owner-app", "--json")
	if err := json.Unmarshal([]byte(out), &g); err != nil || g.Resolver != "owner-app" {
		t.Fatalf("gate create: %s", out)
	}
	if out := mustHorch(t, "w1:p1", "gate", "list"); !strings.Contains(out, "reserved for owner-app") {
		t.Fatalf("gate list does not show the reservation: %s", out)
	}

	_, err = horch(t, "w1:p1", "gate", "resolve", "--id", g.ID, "--decision", "merge")
	refusedCLI(t, err, "gate_reserved")
	_, err = horch(t, "human", "gate", "resolve", "--id", g.ID, "--decision", "merge")
	refusedCLI(t, err, "gate_reserved")
	// The name alone, as HORCH_AS=owner-app would give it.
	_, err = horch(t, "owner-app", "gate", "resolve", "--id", g.ID, "--decision", "merge")
	refusedCLI(t, err, "reserved_caller")

	// With the token file named, as the app's own process has it.
	t.Setenv(rpc.TokenFileEnv, tokenFile)
	withToken, err := client.New()
	if err != nil {
		t.Fatal(err)
	}
	cli = withToken
	out = mustHorch(t, "owner-app", "gate", "resolve", "--id", g.ID, "--decision", "merge", "--json")
	if err := json.Unmarshal([]byte(out), &g); err != nil || g.Status != store.GateResolved || g.DecidedBy != "owner-app" || g.Resolver != "owner-app" || g.Decision != "merge" {
		t.Fatalf("gate resolve: %s", out)
	}

	// A token file that cannot be read stops the command; it never falls back to no token.
	t.Setenv(rpc.TokenFileEnv, filepath.Join(t.TempDir(), "missing"))
	if _, err := client.New(); err == nil || strings.Contains(err.Error(), "missing") {
		t.Fatalf("unreadable token file: %v", err)
	}
}
