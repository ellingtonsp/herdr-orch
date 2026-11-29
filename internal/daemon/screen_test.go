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
	if _, ok := detectStartupDialog("Try Code Mode (experimental)?\n ❯ 1. Yes"); !ok {
		t.Error("code mode offer not recognized")
	}
	// Text that merely mentions an offer above a live composer is not a dialog.
	if _, ok := detectStartupDialog("news: experimental Code Mode\n" + rule + "\n> \n" + rule); ok {
		t.Error("composer screen treated as a dialog")
	}
	if !looksLikeDialog("Do you trust the files in this folder?\n ❯ 1. Yes, proceed\n Enter to confirm · Esc to exit") || looksLikeDialog(ruled) {
		t.Error("dialog heuristic")
	}
	for s, want := range map[string]bool{"  1 shell still running": true, "2 background shells running · ↓ to manage": true, "a shell is fine": false} {
		if backgroundShellRunning(s) != want {
			t.Errorf("backgroundShellRunning(%q) != %v", s, want)
		}
	}
}
