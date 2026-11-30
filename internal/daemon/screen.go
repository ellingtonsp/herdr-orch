package daemon

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// Screen parsing for agent TUIs. herdr reports status and interactive readiness, but some
// states are visible only on screen: a Claude Code composer holding unsubmitted text, a
// startup dialog that holds the agent before its first prompt, or a background job the
// agent is waiting on. Every helper here is conservative: when a screen is not recognized
// it reports "unknown" and callers fall back to herdr's status.

// isRule reports a horizontal rule or box edge, as drawn above and below the composer.
func isRule(line string) bool {
	t := strings.TrimSpace(line)
	if utf8.RuneCountInString(t) < 8 {
		return false
	}
	for _, r := range t {
		if !strings.ContainsRune("─━═╭╮╰╯", r) {
			return false
		}
	}
	return true
}

func stripBox(line string) string {
	t := strings.TrimSpace(line)
	t = strings.TrimPrefix(t, "│")
	t = strings.TrimSuffix(t, "│")
	return strings.TrimSpace(t)
}

func promptLine(line string) (string, bool) {
	t := stripBox(line)
	for _, p := range []string{"❯", ">"} {
		if rest, ok := strings.CutPrefix(t, p); ok {
			return strings.TrimSpace(rest), true
		}
	}
	return "", false
}

// splitComposer finds the bottom-most input box (a prompt line between two rules) and
// returns the text above it and the composer's contents. ok is false when no composer is
// visible, for example while a dialog replaces it.
func splitComposer(screen string) (transcript, composer string, ok bool) {
	lines := strings.Split(strings.TrimRight(screen, "\n"), "\n")
	for end := len(lines) - 1; end > 0; end-- {
		if !isRule(lines[end]) {
			continue
		}
		start := end - 1
		for start >= 0 && !isRule(lines[start]) {
			start--
		}
		if start < 0 || start+1 >= end {
			continue
		}
		first, isPrompt := promptLine(lines[start+1])
		if !isPrompt {
			continue
		}
		parts := []string{first}
		for _, l := range lines[start+2 : end] {
			parts = append(parts, stripBox(l))
		}
		return strings.Join(lines[:start], "\n"), strings.TrimSpace(strings.Join(parts, "\n")), true
	}
	return screen, "", false
}

// startupDialog is a dialog an agent may show before its first prompt that horch declines.
type startupDialog struct {
	name string
	// all lower-case substrings must appear on a screen with no composer
	match []string
	keys  []string
}

// knownStartupDialogs are declined, never accepted: each offer is optional and declining
// it leaves the agent at its ordinary prompt. Trust and permission dialogs are not listed;
// they remain the operator's decision (see blocked startup escalation).
// Specific entries come first: the Code Mode offer also reads "Esc to start without it".
var knownStartupDialogs = []startupDialog{
	{name: "experimental code mode offer", match: []string{"code mode", "experimental"}, keys: []string{"escape"}},
	{name: "optional setup offer", match: []string{"esc to start without it"}, keys: []string{"escape"}},
}

// detectStartupDialog returns the known dialog on screen, if any.
func detectStartupDialog(screen string) (startupDialog, bool) {
	if _, _, ok := splitComposer(screen); ok {
		return startupDialog{}, false
	}
	s := strings.ToLower(screen)
	for _, d := range knownStartupDialogs {
		all := true
		for _, m := range d.match {
			if !strings.Contains(s, m) {
				all = false
				break
			}
		}
		if all {
			return d, true
		}
	}
	return startupDialog{}, false
}

var dialogHints = regexp.MustCompile(`(?im)(enter to (confirm|select|continue)|esc to (cancel|exit|skip|go back)|^\s*[❯>]\s*1\.\s|^\s*1\.\s+yes\b|\(y/n\))`)

// looksLikeDialog reports a screen that is waiting on a choice rather than a prompt.
func looksLikeDialog(screen string) bool {
	if _, _, ok := splitComposer(screen); ok {
		return false
	}
	return dialogHints.MatchString(screen)
}

// Claude Code lists the background jobs it is waiting on: shells, monitors, or both in
// either order ("· 1 shell, 1 monitor still running" after the turn, "2 shells, 1 monitor ·
// ↓ to manage" in the footer). The footer is cut at the pane width, so a "· "-led job list
// that runs to the end of the line counts too, down to a two-letter prefix of the last
// word ("· 1 shell, 1 monito").
const (
	bgJob     = `\d+[ \t]+(?:background[ \t]+)?(?:shells?|monitors?)`
	bgJobList = bgJob + `(?:[ \t]*,[ \t]*` + bgJob + `)*`
	bgJobCut  = `\d+[ \t]+(?:background[ \t]+)?(?:sh(?:e(?:l(?:ls?)?)?)?|mo(?:n(?:i(?:t(?:o(?:rs?)?)?)?)?)?)`
)

var backgroundJob = regexp.MustCompile(`(?im)\b` + bgJobList + `[ \t]+(?:(?:still[ \t]+)?running\b|·[ \t]*↓[ \t]*to[ \t]+manage)` +
	`|·[ \t]*(?:` + bgJob + `[ \t]*,[ \t]*)*` + bgJobCut + `[ \t]*$`)

// backgroundJobRunning reports Claude Code's notice for background shells or monitors it
// started ("1 shell, 1 monitor still running"): the agent is idle but waiting on them.
func backgroundJobRunning(screen string) bool {
	return backgroundJob.MatchString(screen)
}

// lastLines returns the last n non-blank lines of screen.
func lastLines(screen string, n int) string {
	var out []string
	for _, l := range strings.Split(screen, "\n") {
		if strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	if len(out) > n {
		out = out[len(out)-n:]
	}
	return strings.Join(out, "\n")
}
