package app

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadProjects(t *testing.T) {
	dir := t.TempDir()
	repoA := filepath.Join(dir, "a")
	if err := os.Mkdir(repoA, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "squad-projects.tsv")
	body := "# name\trepo\tfolder\tlane\n" +
		"\n" +
		"Alpha\t" + repoA + "\t/x/Dropbox/A\talpha-pm\n" +
		"Missing\t" + filepath.Join(dir, "nope") + "\t/x\tl\n" +
		"Relative\trepos/a\t/x\tl\n" +
		"\t" + repoA + "\t/x\tl\n" +
		"OnlyName\n"
	if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	got := loadProjects(file)
	if len(got) != 1 || got[0].name != "Alpha" || got[0].repo != repoA {
		t.Fatalf("loadProjects = %#v, want only Alpha at %s", got, repoA)
	}
	if loadProjects(filepath.Join(dir, "absent.tsv")) != nil {
		t.Fatal("a missing file must give nil (old behaviour)")
	}
	if loadProjects("") != nil {
		t.Fatal("no path must give nil")
	}
}
