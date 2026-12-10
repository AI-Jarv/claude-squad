package session

import (
	"fmt"
	"regexp"
	"strings"
)

// LaneToken in a program is replaced, when an agent is created, by a lane name made from the agent's title, so that
// every agent made from one dashboard gets a lane of its own (Jarvis on the Pool, on Curtis's order, 2026-12-10).
// The substituted program is what is saved: Jarvis's lane gateway reads the lane from the saved program.
const LaneToken = "{lane}"

const laneMax = 80

var laneRun = regexp.MustCompile(`[^a-z0-9]+`)

// LaneName is the title in lower case, each run of characters outside [a-z0-9] made one "-", "-" trimmed from both
// ends, and at most 80 characters. "iStorey MCP" is istorey-mcp.
func LaneName(title string) string {
	s := strings.Trim(laneRun.ReplaceAllString(strings.ToLower(title), "-"), "-")
	if len(s) > laneMax {
		s = strings.TrimRight(s[:laneMax], "-")
	}
	return s
}

// ExpandLane replaces LaneToken in program with the title's lane name. A program without the token is returned as
// it is. A title that gives no lane name is refused.
func ExpandLane(program, title string) (string, error) {
	if !strings.Contains(program, LaneToken) {
		return program, nil
	}
	lane := LaneName(title)
	if lane == "" {
		return "", fmt.Errorf("the title %q gives no lane name: use letters or digits", title)
	}
	return strings.ReplaceAll(program, LaneToken, lane), nil
}
