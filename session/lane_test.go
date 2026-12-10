package session

import (
	"strings"
	"testing"
)

func TestLaneName(t *testing.T) {
	for title, want := range map[string]string{
		"iStorey MCP":           "istorey-mcp",
		"  iStorey -- Codex! ":  "istorey-codex",
		"Killam Beta (Halifax)": "killam-beta-halifax",
		"QGIS_Mapper.v2":        "qgis-mapper-v2",
		"--- ":                  "",
		"Été":                   "t",
	} {
		if got := LaneName(title); got != want {
			t.Errorf("LaneName(%q) = %q, want %q", title, got, want)
		}
	}
	long := LaneName(strings.Repeat("ab ", 40))
	if len(long) > 80 || strings.HasSuffix(long, "-") {
		t.Errorf("long title gave %q (%d)", long, len(long))
	}
}

func TestExpandLane(t *testing.T) {
	got, err := ExpandLane("/home/istall/bin/pool-agent {lane} --seat-like istorey-pm", "iStorey MCP")
	if err != nil || got != "/home/istall/bin/pool-agent istorey-mcp --seat-like istorey-pm" {
		t.Fatalf("got %q, %v", got, err)
	}
	if got, err := ExpandLane("pool-agent istorey-pm", "anything"); err != nil || got != "pool-agent istorey-pm" {
		t.Fatalf("a program without the token changed: %q, %v", got, err)
	}
	if _, err := ExpandLane("pool-agent {lane}", "!!!"); err == nil {
		t.Fatal("a title with no lane name must be refused")
	}
}
