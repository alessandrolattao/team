package proc

import (
	"os"
	"path/filepath"
	"testing"
)

// fakeClaude puts a claude first on PATH that prints GH_REPO ("none" when it is not set) and A.
func fakeClaude(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\necho \"${GH_REPO-none} ${A-none}\"\n"
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestClaudeWithoutGHRepo(t *testing.T) {
	fakeClaude(t)
	t.Setenv("GH_REPO", "someone/else")
	t.Setenv("A", "1")
	if got := Claude(t.TempDir()).Out(); got != "none 1" {
		t.Errorf("claude in this process's environment got %q, want no GH_REPO and the rest kept", got)
	}
	if got := (Cmd{Env: []string{"PATH=" + os.Getenv("PATH"), "GH_REPO=test/repo", "A=2"}}).Claude().Out(); got != "none 2" {
		t.Errorf("claude in an environment given got %q, want no GH_REPO and the rest kept", got)
	}
	if got := os.Getenv("GH_REPO"); got != "someone/else" {
		t.Errorf("this process's GH_REPO is %q, want it left as it was", got)
	}
}
