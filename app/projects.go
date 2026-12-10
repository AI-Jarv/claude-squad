package app

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
)

// project is one row of the pool's project list: the name shown in the picker and the repository a
// new agent is created in. The list's other columns (Dropbox folder, model lane) are pool-agent's.
type project struct {
	name string
	repo string
}

// projectsFile is the pool's project list on aidocker. SQUAD_PROJECTS overrides it (tests).
func projectsFile() string {
	if p := os.Getenv("SQUAD_PROJECTS"); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, "pool", "squad-projects.tsv")
}

// loadProjects reads the project list: tab-separated name, repo path, Dropbox folder, model lane; lines
// starting with # and blank lines are skipped. A row needs a name and an absolute repo path that is a
// directory. A missing or unreadable file, or one with no usable row, gives nil: "n" then behaves as
// before (the repository the dashboard was started in).
func loadProjects(path string) []project {
	if path == "" {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []project
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) < 2 {
			continue
		}
		name, repo := strings.TrimSpace(cols[0]), strings.TrimSpace(cols[1])
		if name == "" || !filepath.IsAbs(repo) {
			continue
		}
		if st, err := os.Stat(repo); err != nil || !st.IsDir() {
			continue
		}
		out = append(out, project{name: name, repo: filepath.Clean(repo)})
	}
	return out
}
