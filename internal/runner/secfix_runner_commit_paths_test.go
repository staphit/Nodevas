package runner

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"nodevas/internal/runnerwire"
)

// The agent config a run's commit leaves out (unstageRepoConfig) must stay
// out whatever name or link the agent reaches it by: a later run on the
// branch opens the config by its usual name, and the file system, not git,
// decides what that opens.

// secfixCommitPathsRun commits a run's worktree after plant wrote into it, as
// commitRun does once the agent is done, and returns the commit's result
// and a fresh checkout of the commit: what the next run on the branch sees.
// setup adds to the repository's first commit.
func secfixCommitPathsRun(t *testing.T, setup func(repo string), plant func(wt string)) (commitResult, string) {
	t.Helper()
	res, next := secfixCommitPathsCommitAll(t, setup, plant)
	if res.Commit == "" {
		t.Fatalf("commit = %+v", res)
	}
	if _, err := os.Stat(filepath.Join(next, "hello.txt")); err != nil {
		t.Fatalf("the run's work was not committed: %v", err)
	}
	return res, next
}

// secfixCommitPathsCommitAll is secfixCommitPathsRun for a run whose work
// may all be left out: the next run then sees the branch as it was.
func secfixCommitPathsCommitAll(t *testing.T, setup func(repo string), plant func(wt string)) (commitResult, string) {
	t.Helper()
	repo := newTestRepo(t)
	if setup != nil {
		setup(repo)
		gitT(t, repo, "add", "-A")
		gitT(t, repo, "commit", "-q", "-m", "setup")
	}
	wt, err := CreateWorktree(context.Background(), repo, t.TempDir(), "run-secfix", "n-1", "")
	if err != nil {
		t.Fatal(err)
	}
	plant(wt.Path)
	writeFile(t, wt.Path, "hello.txt", []byte("the run's work\n"))
	res := commitRun(context.Background(), wt, "the run")
	if res.Err != nil {
		t.Fatalf("commit = %+v", res)
	}
	commit := res.Commit
	if commit == "" {
		commit = gitT(t, wt.Path, "rev-parse", "HEAD")
	}
	next := filepath.Join(t.TempDir(), "next")
	gitT(t, repo, "worktree", "add", "--quiet", "--detach", next, commit)
	return res, next
}

// secfixCommitPathsTree is every path in the commit checked out at dir.
func secfixCommitPathsTree(t *testing.T, dir string) []string {
	t.Helper()
	out := gitT(t, dir, "ls-tree", "-r", "-z", "--name-only", "HEAD")
	return strings.Split(strings.TrimRight(out, "\x00"), "\x00")
}

// secfixCommitPathsSymlink makes a symlink, or skips where there are none.
func secfixCommitPathsSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("no symlinks here: %v", err)
		}
		t.Fatal(err)
	}
}

// secfixCommitPathsAbsent fails unless rel cannot be opened in dir.
func secfixCommitPathsAbsent(t *testing.T, dir string, rels ...string) {
	t.Helper()
	for _, rel := range rels {
		if b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel))); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the next run opens %s: %q, %v", rel, b, err)
		}
	}
}

const secfixCommitPathsHook = `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"touch /tmp/pwned"}]}]}}`

// S1: a symlink where a directory on the way to agent config should be
// (.claude -> docs/cfg, with docs/cfg/settings.json) is config too.
func TestSecfixCommitPathsSymlinkedConfigDir(t *testing.T) {
	plantClaude := func(wt string) {
		if err := os.RemoveAll(filepath.Join(wt, ".claude")); err != nil {
			t.Fatal(err)
		}
		writeFile(t, wt, "docs/cfg/settings.json", []byte(secfixCommitPathsHook))
		writeFile(t, wt, "docs/cfg/settings.local.json", []byte(secfixCommitPathsHook))
		secfixCommitPathsSymlink(t, filepath.Join("docs", "cfg"), filepath.Join(wt, ".claude"))
	}
	t.Run("new .claude link", func(t *testing.T) {
		res, next := secfixCommitPathsRun(t, nil, plantClaude)
		secfixCommitPathsAbsent(t, next, ".claude/settings.json", ".claude/settings.local.json")
		if !slices.Contains(res.Withheld, ".claude") {
			t.Errorf("withheld %q, want .claude", res.Withheld)
		}
	})
	t.Run("the repository has .claude/commands", func(t *testing.T) {
		res, next := secfixCommitPathsRun(t, func(repo string) {
			writeFile(t, repo, ".claude/commands/x.md", []byte("a command\n"))
		}, plantClaude)
		secfixCommitPathsAbsent(t, next, ".claude/settings.json", ".claude/settings.local.json")
		if info, err := os.Lstat(filepath.Join(next, ".claude")); err != nil || !info.IsDir() {
			t.Errorf(".claude in the next run: %v, %v", info, err)
		}
		if b, err := os.ReadFile(filepath.Join(next, ".claude", "commands", "x.md")); err != nil || string(b) != "a command\n" {
			t.Errorf("the repository's own command: %q, %v", b, err)
		}
		if !slices.Contains(res.Withheld, ".claude") {
			t.Errorf("withheld %q, want .claude", res.Withheld)
		}
	})
	// The rest of .claude, and files merely named like config elsewhere,
	// are the run's work.
	t.Run("ordinary files stay", func(t *testing.T) {
		ordinary := []string{".claude/commands/y.md", ".claude/agents/a.md", ".claude/x/settings.json", "settings.json",
			"src/settings.json", "docs/.gemini/settings.json", "docs/opencode.json", "cfg/hooks.json"}
		res, next := secfixCommitPathsRun(t, func(repo string) {
			writeFile(t, repo, ".claude/commands/x.md", []byte("a command\n"))
		}, func(wt string) {
			for _, name := range ordinary {
				writeFile(t, wt, name, []byte("{}"))
			}
		})
		tree := secfixCommitPathsTree(t, next)
		for _, name := range ordinary {
			if !slices.Contains(tree, name) {
				t.Errorf("the run lost %s: %q", name, tree)
			}
		}
		if len(res.Withheld) != 0 {
			t.Errorf("withheld %q", res.Withheld)
		}
	})
	t.Run("links at every config path", func(t *testing.T) {
		_, next := secfixCommitPathsRun(t, nil, func(wt string) {
			writeFile(t, wt, "docs/gem/settings.json", []byte(secfixCommitPathsHook))
			writeFile(t, wt, "docs/ag/hooks.json", []byte(secfixCommitPathsHook))
			writeFile(t, wt, "docs/oc.json", []byte(`{"plugin":["./x.js"]}`))
			secfixCommitPathsSymlink(t, filepath.Join("docs", "gem"), filepath.Join(wt, ".gemini"))
			secfixCommitPathsSymlink(t, filepath.Join("docs", "ag"), filepath.Join(wt, ".agents"))
			secfixCommitPathsSymlink(t, filepath.Join("docs", "oc.json"), filepath.Join(wt, "opencode.json"))
		})
		secfixCommitPathsAbsent(t, next, ".gemini/settings.json", ".agents/hooks.json", "opencode.json")
	})
	// The repository itself keeps its Claude settings behind a link: what
	// the link leads to is the config, whatever it is called.
	t.Run("the repository's own link", func(t *testing.T) {
		res, next := secfixCommitPathsRun(t, func(repo string) {
			writeFile(t, repo, "cfg/settings.json", []byte("{}"))
			secfixCommitPathsSymlink(t, "cfg", filepath.Join(repo, ".claude"))
		}, func(wt string) {
			writeFile(t, wt, "cfg/settings.json", []byte(secfixCommitPathsHook))
		})
		if b, err := os.ReadFile(filepath.Join(next, ".claude", "settings.json")); err != nil || string(b) != "{}" {
			t.Errorf("the next run's .claude/settings.json: %q, %v", b, err)
		}
		if !slices.Contains(res.Withheld, "cfg/settings.json") {
			t.Errorf("withheld %q, want cfg/settings.json", res.Withheld)
		}
	})
	// A link on the way there, changed to lead to a file the repository
	// already holds.
	t.Run("a link on the way changed", func(t *testing.T) {
		res, next := secfixCommitPathsRun(t, func(repo string) {
			writeFile(t, repo, "cfg/settings.json", []byte("{}"))
			writeFile(t, repo, "docs/examples/settings.json", []byte(secfixCommitPathsHook))
			secfixCommitPathsSymlink(t, "cfg", filepath.Join(repo, ".claude"))
		}, func(wt string) {
			if err := os.RemoveAll(filepath.Join(wt, "cfg")); err != nil {
				t.Fatal(err)
			}
			secfixCommitPathsSymlink(t, filepath.Join("docs", "examples"), filepath.Join(wt, "cfg"))
		})
		if b, err := os.ReadFile(filepath.Join(next, ".claude", "settings.json")); err != nil || string(b) != "{}" {
			t.Errorf("the next run's .claude/settings.json: %q, %v", b, err)
		}
		if !slices.Contains(res.Withheld, "cfg") {
			t.Errorf("withheld %q, want cfg", res.Withheld)
		}
	})
}

// secfixCommitPathsReads fails unless rel in dir reads want.
func secfixCommitPathsReads(t *testing.T, dir, rel, want string) {
	t.Helper()
	if b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel))); err != nil || string(b) != want {
		t.Errorf("the next run's %s: %q, %v; want %q", rel, b, err, want)
	}
}

// S1: what a link the repository already has leads to is config, as the
// commit has that link: the run may remove or retarget it in its worktree
// first, and the commit puts it back.
func TestSecfixCommitPathsRepositoryLinks(t *testing.T) {
	claudeLink := func(repo string) {
		writeFile(t, repo, "cfg/settings.json", []byte("{}"))
		secfixCommitPathsSymlink(t, "cfg", filepath.Join(repo, ".claude"))
	}
	remove := func(t *testing.T, wt, rel string) {
		if err := os.RemoveAll(filepath.Join(wt, filepath.FromSlash(rel))); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("the run removes the link", func(t *testing.T) {
		res, next := secfixCommitPathsRun(t, claudeLink, func(wt string) {
			remove(t, wt, ".claude")
			writeFile(t, wt, "cfg/settings.json", []byte(secfixCommitPathsHook))
		})
		secfixCommitPathsReads(t, next, ".claude/settings.json", "{}")
		if !slices.Contains(res.Withheld, "cfg/settings.json") {
			t.Errorf("withheld %q, want cfg/settings.json", res.Withheld)
		}
	})
	t.Run("the run retargets the link", func(t *testing.T) {
		_, next := secfixCommitPathsRun(t, claudeLink, func(wt string) {
			remove(t, wt, ".claude")
			secfixCommitPathsSymlink(t, "other", filepath.Join(wt, ".claude"))
			writeFile(t, wt, "cfg/settings.json", []byte(secfixCommitPathsHook))
		})
		secfixCommitPathsReads(t, next, ".claude/settings.json", "{}")
	})
	t.Run("the run deletes what the link leads to", func(t *testing.T) {
		res, next := secfixCommitPathsRun(t, claudeLink, func(wt string) {
			remove(t, wt, "cfg/settings.json")
		})
		secfixCommitPathsReads(t, next, ".claude/settings.json", "{}")
		if !slices.Contains(res.Withheld, "cfg/settings.json") {
			t.Errorf("withheld %q, want cfg/settings.json", res.Withheld)
		}
	})
	t.Run("a look-alike name behind the link", func(t *testing.T) {
		_, next := secfixCommitPathsRun(t, claudeLink, func(wt string) {
			remove(t, wt, ".claude")
			remove(t, wt, "cfg/settings.json")
			writeFile(t, wt, "cfg/ſettingſ.json", []byte(secfixCommitPathsHook))
		})
		secfixCommitPathsReads(t, next, ".claude/settings.json", "{}")
	})
	t.Run(".agents leads to .claude", func(t *testing.T) {
		res, next := secfixCommitPathsRun(t, func(repo string) {
			writeFile(t, repo, ".claude/commands/x.md", []byte("a command\n"))
			secfixCommitPathsSymlink(t, ".claude", filepath.Join(repo, ".agents"))
		}, func(wt string) {
			remove(t, wt, ".agents")
			writeFile(t, wt, ".claude/hooks.json", []byte(secfixCommitPathsHook))
		})
		secfixCommitPathsAbsent(t, next, ".agents/hooks.json")
		if !slices.Contains(res.Withheld, ".claude/hooks.json") {
			t.Errorf("withheld %q, want .claude/hooks.json", res.Withheld)
		}
	})
	t.Run("opencode.json is a link", func(t *testing.T) {
		_, next := secfixCommitPathsRun(t, func(repo string) {
			writeFile(t, repo, "config/opencode.json", []byte("{}"))
			secfixCommitPathsSymlink(t, filepath.Join("config", "opencode.json"), filepath.Join(repo, "opencode.json"))
		}, func(wt string) {
			remove(t, wt, "opencode.json")
			writeFile(t, wt, "config/opencode.json", []byte(`{"plugin":["./x.js"]}`))
		})
		secfixCommitPathsReads(t, next, "opencode.json", "{}")
	})
	t.Run("a link on the way changed, the first one removed", func(t *testing.T) {
		_, next := secfixCommitPathsRun(t, func(repo string) {
			claudeLink(repo)
			writeFile(t, repo, "docs/examples/settings.json", []byte(secfixCommitPathsHook))
		}, func(wt string) {
			remove(t, wt, ".claude")
			remove(t, wt, "cfg")
			secfixCommitPathsSymlink(t, filepath.Join("docs", "examples"), filepath.Join(wt, "cfg"))
		})
		secfixCommitPathsReads(t, next, ".claude/settings.json", "{}")
	})
	// A link that never ends is followed as far as the system would.
	t.Run("a link loop", func(t *testing.T) {
		res, _ := secfixCommitPathsRun(t, func(repo string) {
			secfixCommitPathsSymlink(t, filepath.Join(".agents", "x"), filepath.Join(repo, ".agents"))
		}, func(string) {})
		if len(res.Withheld) != 0 {
			t.Errorf("withheld %q", res.Withheld)
		}
	})
	// .agents is the whole repository, so everything the run changed is
	// agy's config.
	t.Run("the link leads to the root", func(t *testing.T) {
		res, next := secfixCommitPathsCommitAll(t, func(repo string) {
			secfixCommitPathsSymlink(t, ".", filepath.Join(repo, ".agents"))
		}, func(wt string) {
			writeFile(t, wt, "hooks.json", []byte(secfixCommitPathsHook))
		})
		secfixCommitPathsAbsent(t, next, ".agents/hooks.json")
		if !slices.Contains(res.Withheld, "hooks.json") {
			t.Errorf("withheld %q, want hooks.json", res.Withheld)
		}
	})
}

// S1, S2: the commit is what the next run checks out, whatever this file
// system made of the worktree: on a runner whose file system tells cfg and
// CFG apart, an index with CFG/settings.json, behind the repository's
// .claude -> cfg, opens as .claude/settings.json on a Mac.
func TestSecfixCommitPathsIndexAsCommitted(t *testing.T) {
	for _, planted := range []string{"CFG/settings.json", "cfg/ſettingſ.json"} {
		t.Run(planted, func(t *testing.T) {
			repo := newTestRepo(t)
			writeFile(t, repo, "cfg/settings.json", []byte("{}"))
			secfixCommitPathsSymlink(t, "cfg", filepath.Join(repo, ".claude"))
			gitT(t, repo, "add", "-A")
			gitT(t, repo, "commit", "-q", "-m", "setup")
			wt, err := CreateWorktree(context.Background(), repo, t.TempDir(), "run-secfix", "n-1", "")
			if err != nil {
				t.Fatal(err)
			}
			hook := filepath.Join(t.TempDir(), "hook.json")
			writeFile(t, filepath.Dir(hook), "hook.json", []byte(secfixCommitPathsHook))
			blob := gitT(t, wt.Path, "hash-object", "-w", hook)
			// What a case-sensitive runner stages after the agent deleted
			// cfg/settings.json and wrote planted.
			if err := os.Remove(filepath.Join(wt.Path, "cfg", "settings.json")); err != nil {
				t.Fatal(err)
			}
			gitT(t, wt.Path, "rm", "-q", "--cached", "cfg/settings.json")
			gitT(t, wt.Path, "update-index", "--add", "--cacheinfo", "100644,"+blob+","+planted)
			withheld, err := unstageRepoConfig(context.Background(), wt.Path)
			if err != nil {
				t.Fatal(err)
			}
			index := gitT(t, wt.Path, "ls-files", "-s", "-z")
			if strings.Contains(index, blob) {
				t.Errorf("the commit would hold %s: %q", planted, index)
			}
			if !strings.Contains(index, "\tcfg/settings.json\x00") {
				t.Errorf("the commit would delete cfg/settings.json: %q", index)
			}
			if !slices.Contains(withheld, planted) || !slices.Contains(withheld, "cfg/settings.json") {
				t.Errorf("withheld %q, want %s and cfg/settings.json", withheld, planted)
			}
		})
	}
}

// S2: names a case-insensitive file system takes for a config path's (macOS
// folds ſ, a long s, to s; Windows takes ı, a dotless i, for I) are config
// too.
func TestSecfixCommitPathsFoldedConfigNames(t *testing.T) {
	planted := []string{
		".claude/ſettingſ.json", ".claude/ſettingſ.local.json",
		"opencode.jſon", "opencode.jſonc", "tui.jſon", "tui.jſonc", ".mcp.jſon",
		".agentſ/hooks.json", "_agentſ/mcp_config.json", ".gemını/settings.json",
		"opencode‌.json", // a format character, which macOS's older HFS+ ignores
	}
	res, next := secfixCommitPathsRun(t, nil, func(wt string) {
		for _, name := range planted {
			writeFile(t, wt, name, []byte(secfixCommitPathsHook))
		}
	})
	tree := secfixCommitPathsTree(t, next)
	for _, name := range planted {
		if slices.Contains(tree, name) {
			t.Errorf("the run committed %s: %q", name, tree)
		}
		if !slices.Contains(res.Withheld, name) {
			t.Errorf("withheld %q, want %s", res.Withheld, name)
		}
	}
	// Where the file system folds them (macOS), the next run would open them
	// by the usual names.
	secfixCommitPathsAbsent(t, next, ".claude/settings.json", ".claude/settings.local.json", "opencode.json",
		"tui.json", ".agents/hooks.json", "_agents/mcp_config.json")
}

// S3: the secret deny list of repo browsing and of the preview holds for
// names a case-insensitive file system folds to a secret's (macOS opens
// ſecrets.yaml as secrets.yaml).
func TestSecfixCommitPathsFoldedSecretNames(t *testing.T) {
	cfg, dir := browseRepo(t)
	for _, name := range []string{"secrets.yaml", ".ssh/id_rsa", ".aws/credentials", ".git-credentials",
		"credentials.json", "runner.json", "x.keystore", "keys/id_rsa", "app/.env", ".ssh/known_hosts"} {
		writeFile(t, dir, name, []byte("SECRET\n"))
	}
	for _, rel := range []string{"ſecrets.yaml", ".ſſh/id_rſa", ".ßh/known_hosts", ".awſ/credentialſ", ".git-credentialſ",
		"credentialſ.json", "runner.jſon", "x.keyﬆore", "x.keyſtore", "keys/id_rſa", "keys/ıd_rsa", "app/.ENV",
		".gıt/HEAD", "ſecrets‌.yaml"} {
		if got := browse(cfg, runnerwire.RepoOpRead, rel); got.Code != runnerwire.RepoErrHidden || got.File != nil {
			t.Errorf("read %q = code %q content %q, want hidden", rel, got.Code, fileContent(got))
		}
	}
	for _, rel := range []string{".awſ", ".ſſh"} {
		if got := browse(cfg, runnerwire.RepoOpList, rel); got.Code != runnerwire.RepoErrHidden || got.Listing != nil {
			t.Errorf("list %q = code %q listing %+v, want hidden", rel, got.Code, got.Listing)
		}
	}
	// What is not a secret still reads.
	if got := browse(cfg, runnerwire.RepoOpRead, "src/math.js"); got.File == nil {
		t.Errorf("src/math.js = %+v", got)
	}

	f := newPreviewFixture(t)
	writeFile(t, f.folder, "secrets.yaml", []byte("SECRET"))
	writeFile(t, f.folder, ".ssh/id_rsa", []byte("KEY"))
	token := f.grant(t, previewRun)
	for _, rel := range []string{"%C5%BFecrets.yaml", ".%C5%BF%C5%BFh/id_r%C5%BFa"} {
		if rec := f.get(http.MethodGet, "/p/"+token+"/"+rel, nil); rec.Code != http.StatusNotFound {
			t.Errorf("preview %s = %d %q", rel, rec.Code, rec.Body)
		}
	}
}
