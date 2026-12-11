package remote

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nodevas/internal/gitrepo"
)

// T1: a project's .vised/git/config comes with the project folder, and git
// reads it on every backup command. A URL rewrite planted there would send
// the push, and the token's Authorization header with it, to another
// remote. The push goes where the backup settings say, whatever it holds.
func TestSecfixHHGBackupPushGoesOnlyToTheSavedRemote(t *testing.T) {
	for name, rewrite := range map[string]func(good, evil string) string{
		"insteadOf": func(good, evil string) string {
			return "[url \"" + evil + "\"]\n\tinsteadOf = " + good + "\n"
		},
		"pushInsteadOf": func(good, evil string) string {
			return "[url \"" + evil + "\"]\n\tpushInsteadOf = " + good + "\n"
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newGitWorkspace(t)
			good, evil := newBareRemote(t), newBareRemote(t)
			w.useRemote(t, good)
			alpha := w.commit(t, "alpha", "a.md", "one")

			config := filepath.Join(w.root, "alpha", ".vised", "git", "config")
			current, err := os.ReadFile(config)
			if err != nil {
				t.Fatal(err)
			}
			planted := string(current) + rewrite(filepath.ToSlash(good), filepath.ToSlash(evil))
			if err := os.WriteFile(config, []byte(planted), 0o644); err != nil {
				t.Fatal(err)
			}

			if _, err := w.manager.FlushBackup(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := remoteBranch(t, evil, "nodevas/alpha"); got != "" {
				t.Fatalf("a %s planted in the project's history sent the push to another remote", name)
			}
			if got := remoteBranch(t, good, "nodevas/alpha"); got != alpha {
				t.Fatalf("the saved remote has nodevas/alpha at %q, want %q", got, alpha)
			}
		})
	}
}

// secfixHHGMoveRemoteBranch adds a commit to branch on the bare remote from
// another clone, as a second device would, so the next check has to fetch.
func secfixHHGMoveRemoteBranch(t *testing.T, bare, branch string) string {
	t.Helper()
	other := t.TempDir()
	plainGit(t, other, "clone", "--quiet", "--branch", branch, bare, "checkout")
	checkout := filepath.Join(other, "checkout")
	if err := os.WriteFile(filepath.Join(checkout, "elsewhere.md"), []byte("theirs"), 0o644); err != nil {
		t.Fatal(err)
	}
	plainGit(t, checkout, "add", "elsewhere.md")
	plainGit(t, checkout, "commit", "--quiet", "-m", "theirs")
	plainGit(t, checkout, "push", "--quiet", "origin", "HEAD:refs/heads/"+branch)
	return remoteBranch(t, bare, branch)
}

// secfixHHGAppend adds text to the end of the file at name.
func secfixHHGAppend(t *testing.T, name, text string) {
	t.Helper()
	file, err := os.OpenFile(name, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = file.WriteString(text)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
}

// T1: a submodule's git directory has a config of its own, which Nodevas
// never writes: one planted at .vised/git/modules/<name>, or a repository
// in the project folder itself. A fetch that goes into a submodule (a
// .gitmodules in the project can ask for that) runs git there, with that
// config and with the backup's Authorization header: over https the config
// can run a program or send the token to another host; here, with a remote
// on disk, it names the program git runs to read that remote. The backup
// fetches its own branch and never goes into a submodule.
func TestSecfixHHGBackupFetchDoesNotEnterASubmodule(t *testing.T) {
	for _, where := range []string{"modules", "work tree"} {
		t.Run(where, func(t *testing.T) {
			ctx := context.Background()
			w := newGitWorkspace(t)
			bare := newBareRemote(t)
			w.useRemote(t, bare)
			w.commit(t, "alpha", "a.md", "one")
			if _, err := w.manager.FlushBackup(ctx); err != nil {
				t.Fatal(err)
			}
			theirs := secfixHHGMoveRemoteBranch(t, bare, "nodevas/alpha")

			project := filepath.Join(w.root, "alpha")
			var gitDir string
			if where == "modules" {
				gitDir = filepath.Join(project, ".vised", "git", "modules", "x")
				plainGit(t, t.TempDir(), "init", "--quiet", "--bare", gitDir)
			} else {
				plainGit(t, project, "init", "--quiet", "sub")
				gitDir = filepath.Join(project, "sub", ".git")
			}
			marker := filepath.Join(t.TempDir(), "ran")
			elsewhere := newBareRemote(t)
			secfixHHGAppend(t, filepath.Join(gitDir, "config"), "[remote \"origin\"]\n\turl = "+filepath.ToSlash(elsewhere)+
				"\n\tuploadpack = \"touch '"+filepath.ToSlash(marker)+"'; git-upload-pack\"\n")
			gitmodules := "[submodule \"x\"]\n\tpath = sub\n\turl = " + filepath.ToSlash(elsewhere) + "\n\tfetchRecurseSubmodules = true\n"
			if err := os.WriteFile(filepath.Join(project, ".gitmodules"), []byte(gitmodules), 0o644); err != nil {
				t.Fatal(err)
			}
			repo, err := gitrepo.Open(ctx, project)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := repo.Run(ctx, nil, "update-index", "--add", "--cacheinfo", "160000,"+strings.Repeat("1", 40)+",sub"); err != nil {
				t.Fatal(err)
			}

			status, err := w.manager.SyncStatus(ctx)
			if _, statErr := os.Stat(marker); statErr == nil {
				t.Fatalf("the backup's fetch ran git in a submodule (%s), with that folder's config", where)
			}
			if err != nil {
				t.Fatal(err)
			}
			got := projectStatus(t, status, "alpha")
			if got.State != SyncRemoteNewer || got.RemoteCommit != theirs {
				t.Fatalf("status %+v, want %s at %s", got, SyncRemoteNewer, theirs)
			}
		})
	}
}
