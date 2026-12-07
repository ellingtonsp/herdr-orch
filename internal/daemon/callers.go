package daemon

import (
	"context"
	"slices"
	"strings"

	"github.com/ellingtonsp/herdr-orch/internal/config"
)

// reservedConfig is the user config as far as reserved callers go. A config that cannot be
// read keeps the last set that could, so a broken file never frees a reserved name. Before
// any has loaded nothing is reserved and nothing is proven, which leaves reserved gates shut.
func (e *Engine) reservedConfig() config.Config {
	e.reservedMu.Lock()
	defer e.reservedMu.Unlock()
	if e.cfg.UserConfig == nil {
		return e.reserved
	}
	c, err := e.cfg.UserConfig()
	if err != nil {
		return e.reserved
	}
	now := config.Config{ReservedCallers: c.ReservedCallers}
	if e.reservedSeen && !sameReserved(e.reserved.ReservedCallers, now.ReservedCallers) {
		// A reserved name vouches for a person, so a change to who holds one is worth a look.
		names := strings.Join(changedReserved(e.reserved.ReservedCallers, now.ReservedCallers), ", ")
		e.logf("reserved callers changed: %s", names)
		e.async(func() {
			ctx, cancel := bg()
			defer cancel()
			_ = e.h.Notify(ctx, "horch: reserved callers changed", "Changed in the config file: "+names, true)
		})
	}
	e.reserved, e.reservedSeen = now, true
	return now
}

func sameReserved(a, b map[string]string) bool {
	return len(changedReserved(a, b)) == 0
}

// changedReserved lists the names added, removed or given a new token, sorted.
func changedReserved(a, b map[string]string) []string {
	var names []string
	for name, hash := range a {
		if b[name] != hash {
			names = append(names, name)
		}
	}
	for name := range b {
		if _, ok := a[name]; !ok {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// ReservedCallers lists the caller names this daemon refuses without their token.
func (e *Engine) ReservedCallers() []string {
	return e.reservedConfig().ReservedNames()
}

// checkCaller refuses a reserved caller name that comes without its token, for every
// operation. It reports whether the request proved a reserved name.
func (e *Engine) checkCaller(caller, token string) (bool, error) {
	c := e.reservedConfig()
	if _, reserved := c.ReservedCallers[caller]; !reserved {
		return false, nil
	}
	if !c.ProvesCaller(caller, token) {
		return false, refusal("reserved_caller", "%s is a reserved caller and needs its token", caller)
	}
	return true, nil
}

// asProven marks ctx as a request that proved its reserved caller (tests and embedders).
func asProven(ctx context.Context) context.Context {
	return context.WithValue(ctx, provenCallerKey{}, true)
}
