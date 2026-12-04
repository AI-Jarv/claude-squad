package tmux

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

const executionVar = "CS_EXECUTION_ID"

var executionIDPattern = regexp.MustCompile("^[0-9a-f]{64}$")

func ValidExecutionID(value string) bool {
	return executionIDPattern.MatchString(value)
}

func (t *TmuxSession) SetExecutionID(value string) error {
	if !ValidExecutionID(value) {
		return errors.New("invalid execution identity")
	}
	t.executionID = value
	return nil
}

// ObserveGeneration returns the native id of the exact generation or an empty id
// for a missing session. A failed inspection is never treated as a successful hold.
func (t *TmuxSession) ObserveGeneration(birth time.Time) (string, error) {
	return t.ObserveExecution(birth, "")
}

// ObserveExecution additionally requires a matching execution when the caller supplies one.
func (t *TmuxSession) ObserveExecution(birth time.Time, executionID string) (string, error) {
	if executionID != "" && !ValidExecutionID(executionID) {
		return "", errors.New("invalid execution identity")
	}
	probe := exec.Command("tmux", "has-session", "-t", t.exactTarget())
	probe.Env = append(os.Environ(), "LC_ALL=C")
	if _, err := t.cmdExec.Output(probe); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			why := strings.TrimSpace(string(exit.Stderr))
			if strings.HasPrefix(why, "can't find session:") || strings.HasPrefix(why, "no server running on ") ||
				(strings.HasPrefix(why, "error connecting to ") && strings.HasSuffix(why, " (No such file or directory)")) {
				return "", nil
			}
		}
		return "", fmt.Errorf("cannot inspect native session: %w", err)
	}
	format := "#{session_id} #{pid} #{start_time} #{" + generationVar + "} #{session_windows} #{window_panes}"
	if executionID != "" {
		format += " #{" + executionVar + "}"
	}
	out, err := t.cmdExec.Output(exec.Command("tmux", "display-message", "-p", "-t", t.exactTarget()+":", format))
	if err != nil {
		return "", err
	}
	f := strings.Fields(string(out))
	if executionID != "" {
		if len(f) != 7 || f[6] != executionID {
			return "", errors.New("native session belongs to a different execution")
		}
		f = f[:6]
	}
	if len(f) != 6 || !sessionIDRegex.MatchString(f[0]) || !decimalID.MatchString(f[1]) || !decimalID.MatchString(f[2]) ||
		birth.IsZero() || f[3] != birth.UTC().Format(time.RFC3339Nano) || f[4] != "1" || f[5] != "1" {
		return "", errors.New("native session does not match the saved single-pane generation")
	}
	return strings.Join(f[:3], " "), nil
}

// StopGeneration issues one conditional tmux command. Both server identity and
// creation time are checked in the same server command as the stop.
func (t *TmuxSession) StopGeneration(birth time.Time, identity string) error {
	fields := strings.Fields(identity)
	if len(fields) != 3 || !sessionIDRegex.MatchString(fields[0]) || !decimalID.MatchString(fields[1]) || !decimalID.MatchString(fields[2]) || birth.IsZero() {
		return errors.New("invalid session identity")
	}
	guard := "#{==:#{" + generationVar + "}," + birth.UTC().Format(time.RFC3339Nano) + "}"
	for i, name := range []string{"session_id", "pid", "start_time", "session_windows", "window_panes"} {
		want := "1"
		if i < len(fields) {
			want = fields[i]
		}
		guard = "#{&&:" + guard + ",#{==:#{" + name + "}," + want + "}}"
	}
	out, err := t.cmdExec.Output(exec.Command("tmux", "if-shell", "-F", "-t", t.exactTarget()+":", guard,
		"kill-session -t '"+fields[0]+"'", "display-message -p changed"))
	if err != nil || strings.TrimSpace(string(out)) != "" {
		return errors.New("native stop not confirmed; retry hold on the same generation")
	}
	return nil
}
