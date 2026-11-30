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
	start, end, ok := composerBounds(lines)
	if !ok {
		return screen, "", false
	}
	first, _ := promptLine(lines[start+1])
	parts := []string{first}
	for _, l := range lines[start+2 : end] {
		parts = append(parts, stripBox(l))
	}
	return strings.Join(lines[:start], "\n"), strings.TrimSpace(strings.Join(parts, "\n")), true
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

// Claude Code lists the background jobs it is waiting on, shells, monitors or both, in its
// status and footer lines: "✻ Worked for 9s · done 3:50 PM · 1 shell, 1 monitor still
// running" just above the prompt box, "⏵⏵ auto mode on · 2 shells · ↓ to manage" below it.
// The footer is cut at the pane width ("· 1 shell · ↓ to m…"), possibly mid-word, so
// detection does not depend on any text after the job list. Instead each status line is
// split into "·" segments and parsed:
//
//	segment := item { "," item } [ ["still"] "running" ]
//	item    := count ["background"] ("shell" ["s"] | "monitor" ["s"])
//
// A segment that runs to the end of the line may be any prefix of that grammar, provided
// some job noun was read at least as far as "shell" or "monito": "1 she" is not a job,
// "1 monito" and "1 shell, 1 m" are. Only status lines are parsed, never the transcript.

// statusLines returns the lines of screen that may carry Claude Code's status or footer:
// everything below the bottom-most prompt box plus the last non-blank line above it. With
// no prompt box visible, the last three non-blank lines.
func statusLines(screen string) []string {
	lines := strings.Split(strings.TrimRight(screen, "\n"), "\n")
	nonBlank := func(ls []string) []string {
		var out []string
		for _, l := range ls {
			if strings.TrimSpace(l) != "" {
				out = append(out, l)
			}
		}
		return out
	}
	if top, bottom, ok := composerBounds(lines); ok {
		above := nonBlank(lines[:top])
		if len(above) > 1 {
			above = above[len(above)-1:]
		}
		return append(above, nonBlank(lines[bottom+1:])...)
	}
	out := nonBlank(lines)
	if len(out) > 3 {
		out = out[len(out)-3:]
	}
	return out
}

// composerBounds returns the indexes of the rules above and below the bottom-most prompt
// box, as found by splitComposer.
func composerBounds(lines []string) (top, bottom int, ok bool) {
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
		if _, isPrompt := promptLine(lines[start+1]); isPrompt {
			return start, end, true
		}
	}
	return 0, 0, false
}

// statusLineHasJobs reports a status line whose "·" segments include a background-job list.
func statusLineHasJobs(line string) bool {
	t := strings.TrimSpace(line)
	t = strings.TrimSpace(strings.TrimSuffix(t, "…"))
	segs := strings.Split(t, "·")
	for i, seg := range segs {
		p := jobParser{s: strings.TrimSpace(seg), open: i == len(segs)-1}
		if p.list() && p.noun {
			return true
		}
	}
	return false
}

// jobParser reads one segment. In an open segment the input may end anywhere.
type jobParser struct {
	s    string
	open bool
	noun bool // a job noun was read at least as far as "shell" or "monito"
}

// lit consumes w, returning how many bytes of it were read (-1 on a mismatch) and whether
// an open segment ended partway through it.
func (p *jobParser) lit(w string) (n int, cut bool) {
	for n < len(w) && n < len(p.s) && p.s[n] == w[n] {
		n++
	}
	switch {
	case n == len(w):
		p.s = p.s[n:]
		return n, false
	case n == len(p.s) && p.open:
		p.s = ""
		return n, true
	}
	return -1, false
}

// space consumes blanks and reports whether there were any.
func (p *jobParser) space() bool {
	rest := strings.TrimLeft(p.s, " \t")
	had := len(rest) < len(p.s)
	p.s = rest
	return had
}

func (p *jobParser) list() bool {
	for {
		ok, cut := p.item()
		if !ok || cut {
			return ok
		}
		spaced := p.space()
		switch {
		case p.s == "":
			return true
		case p.s[0] == ',':
			p.s = p.s[1:]
			p.space()
			if p.s == "" {
				return p.open
			}
		case spaced:
			return p.tail()
		default:
			return false
		}
	}
}

// item reads one job; cut reports an open segment that ended inside it.
func (p *jobParser) item() (ok, cut bool) {
	digits := strings.TrimLeft(p.s, "0123456789")
	if len(digits) == len(p.s) {
		return false, false
	}
	p.s = digits
	if p.s == "" {
		return p.open, true
	}
	if !p.space() {
		return false, false
	}
	if strings.HasPrefix(p.s, "b") {
		if n, cut := p.lit("background"); n < 0 || cut {
			return n >= 0, cut
		}
		if !p.space() {
			return p.s == "" && p.open, true
		}
	}
	noun, min := "shell", len("shell")
	if strings.HasPrefix(p.s, "m") {
		noun, min = "monitor", len("monito")
	}
	if p.s == "" {
		return p.open, true
	}
	n, cut := p.lit(noun)
	if n < 0 {
		return false, false
	}
	if n >= min {
		p.noun = true
	}
	if cut {
		return true, true
	}
	p.s = strings.TrimPrefix(p.s, "s")
	if p.s != "" && !strings.ContainsRune(" \t,", rune(p.s[0])) {
		return false, false
	}
	return true, false
}

// tail reads "still running" or "running" after a job list.
func (p *jobParser) tail() bool {
	if strings.HasPrefix(p.s, "s") {
		if n, cut := p.lit("still"); n < 0 || cut {
			return cut
		}
		if !p.space() {
			return p.s == "" && p.open
		}
		if p.s == "" {
			return p.open
		}
	}
	n, cut := p.lit("running")
	return n >= 0 && (cut || p.s == "")
}

// backgroundJobRunning reports Claude Code's notice for background shells or monitors it
// started ("1 shell, 1 monitor still running"): the agent is idle but waiting on them.
func backgroundJobRunning(screen string) bool {
	for _, l := range statusLines(screen) {
		if statusLineHasJobs(l) {
			return true
		}
	}
	return false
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
