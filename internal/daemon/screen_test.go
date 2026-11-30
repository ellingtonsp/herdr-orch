package daemon

import "testing"

func TestScreenParsing(t *testing.T) {
	boxed := "⏺ done\n╭──────────────────────────╮\n│ > [horch dispatch d1 · x │\n╰──────────────────────────╯\n  ? for shortcuts"
	ruled := "⏺ done\n" + rule + "\n❯ draft text\n" + rule + "\n  ⏵⏵ accept edits on"
	for name, c := range map[string]struct {
		screen, transcript, composer string
		ok                           bool
	}{
		"boxed": {boxed, "⏺ done", "[horch dispatch d1 · x", true},
		"ruled": {ruled, "⏺ done", "draft text", true},
		"none":  {"$ ls\nfile", "$ ls\nfile", "", false},
	} {
		tr, co, ok := splitComposer(c.screen)
		if tr != c.transcript || co != c.composer || ok != c.ok {
			t.Errorf("%s: %q %q %v", name, tr, co, ok)
		}
	}
	if _, ok := detectStartupDialog("Some offer\n Enter to install · Esc to start without it"); !ok {
		t.Error("start-without dialog not recognized")
	}
	// As rendered by Claude Code 2.1: the offer also reads "Esc to start without it".
	codeMode := rule + "\n  Code Mode (experimental)\n\n  In Code Mode, Claude works by writing and running JavaScript.\n\n  ❯ No, start without it\n    Yes, turn on Code Mode\n\n  Enter to confirm · Esc to start without it"
	if d, ok := detectStartupDialog(codeMode); !ok || d.name != "experimental code mode offer" || d.keys[0] != "escape" {
		t.Errorf("code mode offer: %+v %v", d, ok)
	}
	// Text that merely mentions an offer above a live composer is not a dialog.
	if _, ok := detectStartupDialog("news: experimental Code Mode\n" + rule + "\n> \n" + rule); ok {
		t.Error("composer screen treated as a dialog")
	}
	if !looksLikeDialog("Do you trust the files in this folder?\n ❯ 1. Yes, proceed\n Enter to confirm · Esc to exit") || looksLikeDialog(ruled) {
		t.Error("dialog heuristic")
	}
	for s, want := range map[string]bool{
		"  1 shell still running":                                                  true,
		"2 background shells running · ↓ to manage":                                true,
		"✻ Worked for 9s · done 3:50 PM · 1 shell still running":                   true,
		"  ⏵⏵ auto mode on · 1 shell · ↓ to manage":                                true,
		"1 monitor still running":                                                  true,
		"2 shells, 1 monitor still running":                                        true,
		"1 monitor, 2 shells still running":                                        true,
		"3 monitors still running":                                                 true,
		"1 monitor · ↓ to manage":                                                  true,
		"  ⏵⏵ auto mode on · 2 shells, 1 monitor · ↓ to manage":                    true,
		"✻ Brewed for 1h 4m 18s · done 5:03 PM · 1 shell, 1 monitor still running": true,
		"  ⏵⏵ auto mode on · PR #12 · 1 shell, 1 monito":                           true,
		"  ⏵⏵ auto mode on · PR #12 · 1 shell, 1 monito  \nnext":                   true,
		"  ⏵⏵ auto mode on · 2 monitors, 1 sh":                                     true,
		"  ⏵⏵ auto mode on · 1 shell":                                              true,
		"a shell is fine":                                                          false,
		"a monitor is fine":                                                        false,
		"we ran 2 shells and 1 monitor yesterday":                                  false,
		"  ⏵⏵ auto mode on · 1 shell is fine":                                      false,
		"the shell still running the build was killed":                             false,
		"1 monitoring dashboard still running":                                     false,
	} {
		if backgroundJobRunning(s) != want {
			t.Errorf("backgroundJobRunning(%q) != %v", s, want)
		}
	}
}
