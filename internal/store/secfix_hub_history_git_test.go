package store

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// secfixHHGPlainGit runs git in dir as someone working there would, with
// none of this machine's config.
func secfixHHGPlainGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_AUTHOR_NAME=other", "GIT_AUTHOR_EMAIL=other@example.test",
		"GIT_COMMITTER_NAME=other", "GIT_COMMITTER_EMAIL=other@example.test")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// T1: the history's index and commits come with the project folder too. A
// submodule entry there makes git status run another git inside the project
// folder it names, with that folder's own config, which the hub's settings
// do not reach. The Git tab never looks inside one.
func TestSecfixHHGGitTabDoesNotEnterASubmodule(t *testing.T) {
	s, root := newGitStore(t, time.Hour)
	sub := filepath.Join(root, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	secfixHHGPlainGit(t, sub, "init", "--quiet")
	if err := os.WriteFile(filepath.Join(sub, "f.txt"), []byte("f\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	secfixHHGPlainGit(t, sub, "add", "f.txt")
	secfixHHGPlainGit(t, sub, "commit", "--quiet", "-m", "f")
	head := secfixHHGPlainGit(t, sub, "rev-parse", "HEAD")
	if _, err := repoOf(t, root).Run(context.Background(), nil, "update-index", "--add", "--cacheinfo", "160000,"+head+",sub"); err != nil {
		t.Fatal(err)
	}

	marker := filepath.Join(t.TempDir(), "filter-ran")
	config, err := os.OpenFile(filepath.Join(sub, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = config.WriteString("[filter \"x\"]\n\tclean = \"touch " + filepath.ToSlash(marker) + " && cat\"\n")
	if closeErr := config.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, ".git", "info", "attributes"), []byte("* filter=x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(filepath.Join(sub, "f.txt"), later, later); err != nil {
		t.Fatal(err)
	}

	if _, err := s.HistoryGit(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the Git tab ran git inside a submodule the history named, with its config")
	}
}
