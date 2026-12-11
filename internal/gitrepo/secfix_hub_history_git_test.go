package gitrepo

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// <project>/.vised/git comes with the project folder: a clone, a shared
// folder, or a pull into the checkout the project sits in can put anything
// there. Git reads its config, attributes and more from it, and writes
// through any link it finds, so nothing in it but objects and refs may
// decide what the hub's git does.

func secfixHHGRequireGit(t *testing.T) {
	t.Helper()
	if !Available() {
		t.Skip("git is not installed")
	}
}

// secfixHHGFilter is a config section whose clean filter leaves marker
// behind whenever git hashes a file through it.
func secfixHHGFilter(marker string) string {
	return "[filter \"x\"]\n\tclean = \"touch " + filepath.ToSlash(marker) + " && cat\"\n"
}

// secfixHHGPlantRepo writes what a repository committed to another
// repository carries: HEAD, and the object and ref folders as placeholders.
func secfixHHGPlantRepo(t *testing.T, gitDir string) {
	t.Helper()
	write(t, gitDir, "HEAD", "ref: refs/heads/main\n")
	write(t, gitDir, "objects/.keep", "")
	write(t, gitDir, "refs/heads/.keep", "")
}

// secfixHHGTrigger does what the hub does with a project: commits its files
// (update-index hashes them), with gc packs the repository after the commit
// (gc --auto, made to act by enough loose objects), and reads its status
// (the Git tab) after an edit that only changes the time, so status hashes
// them again.
func secfixHHGTrigger(t *testing.T, r *Repo, dir string, gc bool) {
	t.Helper()
	ctx := context.Background()
	if _, err := os.Stat(filepath.Join(dir, "graph.yaml")); err != nil {
		write(t, dir, "graph.yaml", "nodes: []\n")
		write(t, dir, "nodes/a.md", "one\n")
	}
	paths := []string{"graph.yaml", "nodes/a.md"}
	message := func([]Status) string { return "save" }
	if _, err := r.CommitTracked(ctx, paths, message, Person{Name: "ann"}, time.Now()); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if gc {
		secfixHHGCrowdObjects(t, r.GitDir())
		if _, err := r.Run(ctx, nil, "gc", "--auto", "--quiet"); err != nil {
			t.Fatalf("gc: %v", err)
		}
	}
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(filepath.Join(dir, "nodes", "a.md"), later, later); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Run(ctx, []string{"GIT_OPTIONAL_LOCKS=0"}, "status", "--porcelain=v1", "-z"); err != nil {
		t.Fatalf("status: %v", err)
	}
}

// secfixHHGCrowdObjects writes 30 loose objects into objects/17: gc --auto
// guesses the loose object count from that one folder, and more than 27
// there makes it gc for real.
func secfixHHGCrowdObjects(t *testing.T, gitDir string) {
	t.Helper()
	folder := filepath.Join(gitDir, "objects", "17")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	for i, n := 0, 0; n < 30; i++ {
		body := fmt.Sprintf("crowd %d\n", i)
		raw := fmt.Sprintf("blob %d\x00%s", len(body), body)
		sum := sha1.Sum([]byte(raw))
		if sum[0] != 0x17 {
			continue
		}
		n++
		path := filepath.Join(folder, hex.EncodeToString(sum[1:]))
		if _, err := os.Lstat(path); err == nil {
			continue
		}
		var packed bytes.Buffer
		z := zlib.NewWriter(&packed)
		_, _ = z.Write([]byte(raw))
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, packed.Bytes(), 0o444); err != nil {
			t.Fatal(err)
		}
	}
}

// T1: a config, an included file, or a whole other git directory (commondir)
// planted in .vised/git names a filter; attributes from the git directory or
// the project apply it to every file. None of it runs, whether it was there
// before the hub opened the repository or arrived while it was open.
func TestSecfixHHGPlantedRepositoryConfigRunsNothing(t *testing.T) {
	secfixHHGRequireGit(t)
	cases := []struct {
		name  string
		plant func(t *testing.T, dir, gitDir, marker string)
	}{
		{"filter in config, attributes in info", func(t *testing.T, dir, gitDir, marker string) {
			write(t, gitDir, "config", "[core]\n\trepositoryformatversion = 0\n"+secfixHHGFilter(marker))
			write(t, gitDir, "info/attributes", "* filter=x\n")
		}},
		{"filter in an included file, attributes in the project", func(t *testing.T, dir, gitDir, marker string) {
			included := filepath.Join(t.TempDir(), "included")
			write(t, filepath.Dir(included), "included", secfixHHGFilter(marker))
			write(t, gitDir, "config", "[include]\n\tpath = "+filepath.ToSlash(included)+"\n")
			write(t, dir, ".gitattributes", "* filter=x\n")
		}},
		{"filter in a conditionally included file", func(t *testing.T, dir, gitDir, marker string) {
			included := filepath.Join(t.TempDir(), "included")
			write(t, filepath.Dir(included), "included", secfixHHGFilter(marker))
			write(t, gitDir, "config", "[includeIf \"gitdir:/\"]\n\tpath = "+filepath.ToSlash(included)+"\n")
			write(t, gitDir, "info/attributes", "* filter=x\n")
		}},
		{"config of another git directory, through commondir", func(t *testing.T, dir, gitDir, marker string) {
			common := filepath.Join(filepath.Dir(gitDir), "common")
			write(t, common, "config", "[core]\n\trepositoryformatversion = 0\n"+secfixHHGFilter(marker))
			write(t, common, "info/attributes", "* filter=x\n")
			write(t, common, "objects/.keep", "")
			write(t, common, "refs/heads/.keep", "")
			write(t, gitDir, "commondir", "../common\n")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name+", before open", func(t *testing.T) {
			t.Parallel()
			for _, head := range []bool{true, false} {
				dir := t.TempDir()
				gitDir := filepath.Join(dir, filepath.FromSlash(Dir))
				marker := filepath.Join(t.TempDir(), "filter-ran")
				if head {
					secfixHHGPlantRepo(t, gitDir)
				}
				tc.plant(t, dir, gitDir, marker)
				r, err := Open(context.Background(), dir)
				if err != nil {
					t.Fatalf("open (HEAD planted %v): %v", head, err)
				}
				secfixHHGTrigger(t, r, dir, false)
				if _, err := os.Stat(marker); err == nil {
					t.Fatalf("a filter planted in the repository ran (HEAD planted %v)", head)
				}
			}
		})
		t.Run(tc.name+", while open", func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			r, err := Open(context.Background(), dir)
			if err != nil {
				t.Fatal(err)
			}
			secfixHHGTrigger(t, r, dir, false)
			// A pull in the checkout around the project replaces the ignored
			// files under .vised/git while the hub keeps the repository open.
			marker := filepath.Join(t.TempDir(), "filter-ran")
			tc.plant(t, dir, r.GitDir(), marker)
			write(t, dir, "nodes/a.md", "two\n")
			secfixHHGTrigger(t, r, dir, false)
			if _, err := os.Stat(marker); err == nil {
				t.Fatal("a filter planted in the open repository ran")
			}
		})
	}
}

// T1: a URL rewrite in the planted config would send a backup's push, and its
// Authorization header, to another host. The remote asked for is the one
// reached.
func TestSecfixHHGPlantedURLRewriteRedirectsNothing(t *testing.T) {
	secfixHHGRequireGit(t)
	ctx := context.Background()
	r, dir := newRepo(t)
	write(t, dir, "graph.yaml", "nodes: []\n")
	if _, err := r.CommitTracked(ctx, []string{"graph.yaml"}, func([]Status) string { return "graph" }, Person{Name: "ann"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	remotes := map[string]string{}
	for _, name := range []string{"good", "evil"} {
		bare := filepath.ToSlash(filepath.Join(t.TempDir(), name+".git"))
		cmd := exec.Command(gitPath, "init", "--quiet", "--bare", bare)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git init: %v %s", err, out)
		}
		if _, err := r.Run(ctx, nil, "push", "--quiet", bare, "HEAD:refs/heads/"+name); err != nil {
			t.Fatal(err)
		}
		remotes[name] = bare
	}
	config, err := os.ReadFile(filepath.Join(r.GitDir(), "config"))
	if err != nil {
		t.Fatal(err)
	}
	write(t, r.GitDir(), "config", string(config)+"[url \""+remotes["evil"]+"\"]\n\tinsteadOf = "+remotes["good"]+"\n")
	out, err := r.Run(ctx, nil, "ls-remote", remotes["good"])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "refs/heads/good") || strings.Contains(string(out), "refs/heads/evil") {
		t.Fatalf("a planted url.insteadOf sent the command to another remote: %s", out)
	}
}

// T9: links planted under .vised point the files Nodevas and git write there,
// or the folders git writes into or deletes from, at files outside the
// project. Nothing outside is written, created or deleted: a link where the
// history is kept (its objects and refs) is refused, any other is removed.
func TestSecfixHHGOpenWritesNothingThroughLinks(t *testing.T) {
	secfixHHGRequireGit(t)
	cases := []struct {
		name    string
		head    bool   // the planted repository has a HEAD, so Open runs no git init
		link    string // under the project, to outside/target
		dir     bool   // the link points at a folder
		refused bool   // Open refuses the repository
	}{
		{"info/exclude", true, ".vised/git/info/exclude", false, false},
		{"info/exclude, before the first commit", false, ".vised/git/info/exclude", false, false},
		{".vised/.gitignore", true, ".vised/.gitignore", false, false},
		{"info", true, ".vised/git/info", true, false},
		{"config", false, ".vised/git/config", false, false},
		{"index", true, ".vised/git/index", false, false},
		{"the reflog", true, ".vised/git/logs/HEAD", false, false},
		{"the commit graph", true, ".vised/git/objects/info/commit-graph", false, false},
		// git init copies its sample hooks into whatever folder hooks is.
		{"hooks, before the first commit", false, ".vised/git/hooks", true, false},
		// gc deletes every folder in worktrees that is not a worktree's, and
		// rerere's old resolutions in rr-cache.
		{"worktrees", true, ".vised/git/worktrees", true, false},
		{"rr-cache", true, ".vised/git/rr-cache", true, false},
		// git writes objects and refs into these, and gc deletes old ones.
		{"an object folder", true, ".vised/git/objects/ab", true, true},
		{"refs/heads", true, ".vised/git/refs/heads", true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, dangling := range []bool{false, true} {
				dir, outside := t.TempDir(), t.TempDir()
				gitDir := filepath.Join(dir, filepath.FromSlash(Dir))
				if tc.head {
					secfixHHGPlantRepo(t, gitDir)
				}
				target := filepath.Join(outside, "target")
				if !dangling {
					if tc.dir {
						secfixHHGPlantVictimFolder(t, target)
					} else {
						write(t, outside, "target", secfixHHGSecret)
					}
				}
				before := secfixHHGSnapshot(t, outside)
				link := filepath.Join(dir, filepath.FromSlash(tc.link))
				if err := os.RemoveAll(link); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, link); err != nil {
					t.Skipf("symlinks: %v", err)
				}
				r, err := Open(context.Background(), dir)
				switch {
				case tc.refused && err == nil:
					t.Fatalf("a repository was opened with a link at %s (dangling %v)", tc.link, dangling)
				case tc.refused && !errors.Is(err, ErrUnsafeState):
					t.Fatalf("open (dangling %v): %v, want ErrUnsafeState", dangling, err)
				case !tc.refused && err != nil:
					t.Fatalf("open (dangling %v): %v", dangling, err)
				case !tc.refused:
					secfixHHGTrigger(t, r, dir, true)
				}
				if after := secfixHHGSnapshot(t, outside); after != before {
					t.Fatalf("files outside the project changed through a link at %s (dangling %v):\nbefore:\n%s\nafter:\n%s",
						tc.link, dangling, before, after)
				}
			}
		})
	}
	for _, link := range []string{".vised", ".vised/git"} {
		t.Run(link+" refused", func(t *testing.T) {
			dir, outside := t.TempDir(), t.TempDir()
			path := filepath.Join(dir, filepath.FromSlash(link))
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, path); err != nil {
				t.Skipf("symlinks: %v", err)
			}
			if _, err := Open(context.Background(), dir); err == nil {
				t.Fatalf("a repository was opened through a link at %s", link)
			}
			if entries, _ := os.ReadDir(outside); len(entries) > 0 {
				t.Fatalf("opening wrote %d entries outside the project through %s", len(entries), link)
			}
		})
	}
}

const secfixHHGSecret = "SECRET KEY MATERIAL\n"

// secfixHHGPlantVictimFolder makes a folder outside the project that holds
// what git would write over or delete through a link to it: a file, a folder
// that is not a worktree, an old rerere resolution, and an old file named
// like a loose object.
func secfixHHGPlantVictimFolder(t *testing.T, folder string) {
	t.Helper()
	id := strings.Repeat("ab", 20)
	for _, name := range []string{"kept", id + "/preimage", id + "/postimage", strings.Repeat("cd", 19)} {
		write(t, folder, name, secfixHHGSecret)
	}
	old := time.Now().Add(-100 * 24 * time.Hour)
	err := filepath.Walk(folder, func(path string, _ os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		return os.Chtimes(path, old, old)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// secfixHHGSnapshot lists every file under dir with its content's hash.
func secfixHHGSnapshot(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			fmt.Fprintf(&b, "%s %x\n", filepath.ToSlash(rel), sha1.Sum(data))
		} else {
			fmt.Fprintf(&b, "%s %v\n", filepath.ToSlash(rel), info.Mode().Type())
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// The config Nodevas writes keeps what git init finds out about the disk
// (file modes, case, Unicode names, links), so taking it over changes how
// nothing on that disk is read.
func TestSecfixHHGConfigKeepsWhatGitInitProbes(t *testing.T) {
	secfixHHGRequireGit(t)
	r, _ := newRepo(t)
	fresh := filepath.Join(t.TempDir(), "fresh")
	cmd := exec.Command(gitPath, "init", "--quiet", fresh)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	get := func(config, key string) string {
		out, _ := exec.Command(gitPath, "config", "--file", config, "--get", key).Output()
		return strings.TrimSpace(string(out))
	}
	ours := filepath.Join(r.GitDir(), "config")
	for _, key := range []string{"core.filemode", "core.ignorecase", "core.precomposeunicode", "core.symlinks", "core.bare"} {
		if got, want := get(ours, key), get(filepath.Join(fresh, ".git", "config"), key); got != want {
			t.Errorf("%s = %q, git init writes %q", key, got, want)
		}
	}
	entries, err := os.ReadDir(r.GitDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "nodevas-probe-") {
			t.Errorf("the disk probe left %s behind", entry.Name())
		}
	}
}

// T1: a submodule's git directory, planted at .vised/git/modules/<name>,
// has a config of its own that Nodevas never writes. A fetch that goes into
// the submodule (a .gitmodules in the project can ask for that, and the
// history's index can name one) runs git there, with that config. The
// backup's fetch never goes into one; the folder is not left for any other
// command to find either.
func TestSecfixHHGPlantedSubmoduleGitDirIsGone(t *testing.T) {
	secfixHHGRequireGit(t)
	ctx := context.Background()
	r, dir := newRepo(t)
	write(t, dir, "graph.yaml", "nodes: []\n")
	if _, err := r.CommitTracked(ctx, []string{"graph.yaml"}, func([]Status) string { return "graph" }, Person{Name: "ann"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Run(ctx, nil, "update-index", "--add", "--cacheinfo", "160000,"+strings.Repeat("1", 40)+",sub"); err != nil {
		t.Fatal(err)
	}
	initBare := func(bare string) {
		cmd := exec.Command(gitPath, "init", "--quiet", "--bare", bare)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git init: %v %s", err, out)
		}
	}
	remote := filepath.ToSlash(filepath.Join(t.TempDir(), "remote.git"))
	initBare(remote)
	if _, err := r.Run(ctx, nil, "push", "--quiet", remote, "HEAD:refs/heads/main"); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(r.GitDir(), "modules", "x")
	initBare(sub)
	marker := filepath.Join(t.TempDir(), "ran")
	config, err := os.ReadFile(filepath.Join(sub, "config"))
	if err != nil {
		t.Fatal(err)
	}
	write(t, sub, "config", string(config)+"[remote \"origin\"]\n\turl = "+remote+
		"\n\tuploadpack = \"touch '"+filepath.ToSlash(marker)+"'; git-upload-pack\"\n")
	write(t, dir, ".gitmodules", "[submodule \"x\"]\n\tpath = sub\n\turl = "+remote+"\n\tfetchRecurseSubmodules = true\n")

	// A fetch without --no-recurse-submodules, as any command might be one
	// day. It fails (the submodule cannot be found), and that is fine.
	_, _ = r.Run(ctx, nil, "fetch", "--quiet", "--no-tags", remote, "+refs/heads/main:refs/nodevas/main")
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("git ran in a submodule's git directory planted in .vised/git/modules, with its config")
	}
	if _, err := os.Lstat(filepath.Join(r.GitDir(), "modules")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf(".vised/git/modules is still there: %v", err)
	}
}
