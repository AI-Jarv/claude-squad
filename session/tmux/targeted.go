package tmux

import (
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

const generationVar = "CS_INSTANCE_BIRTH"

type sendBinding struct {
	pane      string
	condition string
}

var decimalID = regexp.MustCompile("^[0-9]+$")
var paneID = regexp.MustCompile("^%[0-9]+$")

func (t *TmuxSession) SetGeneration(created time.Time) {
	if !created.IsZero() {
		t.generation = created.UTC().Format(time.RFC3339Nano)
	}
}

// BindForSend observes exactly one registered agent pane. The generation is supplied
// at tmux session creation. A legacy or independently recreated session has no proof.
func (t *TmuxSession) BindForSend(created time.Time) error {
	fields := []string{"pid", "start_time", "session_id", "pane_id", "pane_pid", "pane_dead", "session_windows", "window_panes", generationVar, "pane_current_command"}
	format := make([]string, len(fields))
	for i, name := range fields {
		format[i] = "#{" + name + "}"
	}
	raw, err := t.cmdExec.Output(exec.Command("tmux", "display-message", "-p", "-t", t.exactTarget()+":", strings.Join(format, "\t")))
	if err != nil {
		return errors.New("target pane unavailable")
	}
	parts := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\t")
	if len(parts) != len(fields) || !decimalID.MatchString(parts[0]) || !decimalID.MatchString(parts[1]) ||
		!sessionIDRegex.MatchString(parts[2]) || !paneID.MatchString(parts[3]) || !decimalID.MatchString(parts[4]) ||
		parts[5] != "0" || parts[6] != "1" || parts[7] != "1" || created.IsZero() || parts[8] != created.UTC().Format(time.RFC3339Nano) {
		return errors.New("registered generation does not identify a single live agent pane")
	}
	kind := t.programKind()
	// Node hosts provider CLIs. In that case a positive idle provider screen is
	// required as well. Shells, multiplexers and unknown foreground programs fail closed.
	if !isKnownKind(kind) || (parts[9] != kind && parts[9] != "node" && !(kind == ProgramAntigravity && parts[9] == "agy")) {
		return errors.New("the pane is not running its expected agent")
	}
	// Only validated native IDs, a formatted timestamp and a known program enter
	// this tmux format. if-shell -F evaluates it without invoking a shell.
	condition := "1"
	for i, name := range fields {
		condition = "#{&&:" + condition + ",#{==:#{" + name + "}," + parts[i] + "}}"
	}
	t.send = &sendBinding{pane: parts[3], condition: condition}
	return nil
}

// ErrTargetNotIdle means delivery stopped before any input reached the pane.
var ErrTargetNotIdle = errors.New("target no longer shows an empty idle input")

func (t *TmuxSession) captureTarget() string {
	if t.send != nil {
		return t.send.pane
	}
	return t.exactTarget() + ":"
}

func (t *TmuxSession) inputCommand(verb string, args ...string) error {
	words := []string{verb}
	if verb == "paste-buffer" {
		words = append(words, args...)
		words = append(words, "-t", t.captureTarget())
	} else {
		words = append(words, "-t", t.captureTarget())
		words = append(words, args...)
	}
	if t.send == nil {
		return t.runWithMessage(exec.Command("tmux", words...))
	}
	// The branch contains only our verb, flags, generated numeric buffer name and
	// native pane ID. The message bytes enter tmux via stdin, never via a command.
	out, err := t.cmdExec.Output(exec.Command("tmux", "if-shell", "-F", "-t", t.send.pane, t.send.condition,
		strings.Join(words, " "), "display-message -p stale-target"))
	if err != nil || strings.TrimSpace(string(out)) != "" {
		return fmt.Errorf("agent pane changed or %s failed", verb)
	}
	return nil
}

// tmux capture-pane -e preserves SGR intensity. Claude's suggestion is dim;
// any ordinary text in the input box, even beside a suggestion, is a draft.
var sgrMode = regexp.MustCompile("\x1b\\[([0-9;]*)m")

func emptyClaudeInput(raw string, box claudeBox) bool {
	lines := strings.Split(raw, "\n")
	input := strings.Join(lines[box.upper+1:box.lower], "\n")
	input = strings.Replace(input, "❯", "", 1)
	dim := false
	end := 0
	for _, m := range sgrMode.FindAllStringSubmatchIndex(input, -1) {
		if held := input[end:m[0]]; strings.ContainsRune(held, '\x1b') || (!dim && strings.TrimSpace(held) != "") {
			return false
		}
		params := strings.Split(input[m[2]:m[3]], ";")
		for i := 0; i < len(params); i++ {
			switch params[i] {
			case "", "0", "22":
				dim = false
			case "2":
				dim = true
			case "38", "48", "58":
				// An extended color's mode and RGB/index values are not intensities.
				if i+1 >= len(params) {
					return false
				}
				switch params[i+1] {
				case "2":
					i += 4
				case "5":
					i += 2
				default:
					return false
				}
				if i >= len(params) {
					return false
				}
			}
		}
		end = m[1]
	}
	tail := input[end:]
	return !strings.ContainsRune(tail, '\x1b') && (dim || strings.TrimSpace(tail) == "")
}

func (t *TmuxSession) sendReady(content string) bool {
	screen := stripANSI(content)
	if t.programKind() == ProgramClaude {
		box, ok := findClaudeBox(screen)
		return ok && box.hasFooter() && !box.showsDialog() && !claudeBusy(screen) && emptyClaudeInput(content, box)
	}
	if showsChoicePrompt(screen) {
		return false
	}
	// A bare input marker with no draft, beside provider identification. A shell's
	// stable prompt, an old marker in scrollback or busy footer is not evidence.
	lines := strings.Split(strings.TrimSpace(screen), "\n")
	prompt := strings.TrimSpace(lines[len(lines)-1])
	low := strings.ToLower(screen)
	return (prompt == ">" || prompt == "›" || prompt == "❯") && strings.Contains(low, t.programKind()) &&
		!strings.Contains(low, "esc to interrupt")
}
