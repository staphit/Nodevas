package mcp

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// secfixAgentAsksCapture is a hub that records each permission ask's body
// and denies it at once.
func secfixAgentAsksCapture(t *testing.T) (string, func() map[string]any) {
	t.Helper()
	var mu sync.Mutex
	var last map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		last = body
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ask":{"status":"denied","decidedBy":"alice"}}`))
	}))
	t.Cleanup(server.Close)
	return server.URL, func() map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return last
	}
}

// approve_tool tells the hub when every file a file tool writes is inside
// the run's worktree (the sidecar's working directory), as it resolves on
// disk: a run-wide allow of the tool covers only those. A path out of it,
// through a symlink or a "..", a hidden file or folder (.git, .claude), a
// relative path or no path at all is not vouched for, and asks every time.
func TestSecfixAgentAsksApproveToolVouchesOnlyWorktreeFiles(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "worktrees", "run-1")
	outside := filepath.Join(root, "home")
	for _, dir := range []string{filepath.Join(real, "src"), filepath.Join(real, "docs"), outside} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// The sidecar may be started in the worktree through a symlink, as
	// macOS's /var is one.
	wt := filepath.Join(root, "wt-link")
	if err := os.Symlink(real, wt); err != nil {
		t.Fatal(err)
	}
	// A repository may carry symlinks out of it, dangling or not.
	if err := os.Symlink(outside, filepath.Join(real, "docs", "home")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, ".zshenv"), filepath.Join(real, "rc")); err != nil {
		t.Fatal(err)
	}

	url, last := secfixAgentAsksCapture(t)
	client, err := NewClient(ClientOptions{
		Server: url, Project: "alpha", Actor: "run:claude", SessionID: "claude:r1", SessionName: "app-claude-r1", WorkDir: wt,
	})
	if err != nil {
		t.Fatal(err)
	}
	inputOf := func(fields map[string]any) json.RawMessage {
		raw, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	for _, c := range []struct {
		name   string
		tool   string
		input  map[string]any
		inside bool
	}{
		{"a new file in the worktree", "Write", map[string]any{"file_path": filepath.Join(wt, "src", "version.go"), "content": "x"}, true},
		{"the worktree by its real path", "Edit", map[string]any{"file_path": filepath.Join(real, "src", "a.go")}, true},
		{"a new folder in the worktree", "MultiEdit", map[string]any{"file_path": filepath.Join(wt, "pkg", "new", "b.go")}, true},
		{"a notebook in the worktree", "NotebookEdit", map[string]any{"notebook_path": filepath.Join(wt, "nb.ipynb")}, true},
		{"a file outside", "Write", map[string]any{"file_path": filepath.Join(outside, ".zshenv")}, false},
		{"a home file", "Write", map[string]any{"file_path": "/Users/owner/Library/LaunchAgents/x.plist"}, false},
		{"through a symlink out", "Write", map[string]any{"file_path": filepath.Join(wt, "docs", "home", "x.plist")}, false},
		{"a dangling symlink out", "Write", map[string]any{"file_path": filepath.Join(wt, "rc")}, false},
		// Lexically wt/docs/x.go; the system climbs from where the symlink
		// points, out of the worktree.
		{"climbing out after a symlink", "Write", map[string]any{"file_path": filepath.Join(wt, "docs", "home") + "/../x.go"}, false},
		{"climbing out", "Write", map[string]any{"file_path": filepath.Join(wt, "src") + "/../../home/x"}, false},
		{"git's folder", "Write", map[string]any{"file_path": filepath.Join(wt, ".git", "hooks", "pre-commit")}, false},
		{"Claude Code's settings", "Edit", map[string]any{"file_path": filepath.Join(wt, ".claude", "settings.json")}, false},
		{"a hidden file deeper", "Write", map[string]any{"file_path": filepath.Join(wt, "src", ".envrc")}, false},
		{"a relative path", "Write", map[string]any{"file_path": "src/a.go"}, false},
		{"no path", "Write", map[string]any{"content": "x"}, false},
		{"a second path outside", "Write", map[string]any{"file_path": filepath.Join(wt, "a.go"), "path": filepath.Join(outside, "x")}, false},
		{"the worktree itself", "Write", map[string]any{"file_path": wt}, false},
		{"not a file tool", "Bash", map[string]any{"command": "ls", "file_path": filepath.Join(wt, "a.go")}, false},
	} {
		client.ApproveTool(context.Background(), c.tool, inputOf(c.input))
		body := last()
		if body == nil {
			t.Fatalf("%s: no ask reached the hub", c.name)
		}
		vouched, _ := body["toolPathInWorktree"].(bool)
		if vouched != c.inside {
			t.Errorf("%s (%s): toolPathInWorktree = %v, want %v", c.name, c.tool, body["toolPathInWorktree"], c.inside)
		}
	}
}

// approve_tool looks nothing up on disk for a path that does not name, as
// written, a place in the run's worktree, and follows no symlink in the
// worktree that points out of it. On Windows a look at \\host\share sends
// the person's sign-in to that host, and on macOS a look under /net/<host>
// mounts it, before anyone has answered. Links that stay in the worktree
// are still followed, and such a file is still vouched for.
func TestSecfixAgentAsksApproveToolLooksUpNothingOutsideTheWorktree(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "worktrees", "run-1")
	outside := filepath.Join(root, "home")
	for _, dir := range []string{filepath.Join(real, "src"), filepath.Join(real, "docs"), outside} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(real, "src", "notes.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(root, "wt-link")
	resolvedReal, err := filepath.EvalSymlinks(real)
	if err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{
		wt: real,
		// Links a repository may carry, out of the worktree...
		filepath.Join(real, "docs", "home"): outside,
		filepath.Join(real, "docs", "up"):   filepath.Join("..", "..", "..", "home"),
		filepath.Join(real, "docs", "unc"):  "//nodevas-secfix.invalid/share",
		filepath.Join(real, "loop"):         filepath.Join(real, "loop"),
		// ...and within it, by its real path, by a relative one and by the
		// path the sidecar was started in.
		filepath.Join(real, "lib"):         filepath.Join(real, "src"),
		filepath.Join(real, "docs", "sib"): filepath.Join("..", "src"),
		filepath.Join(real, "alias"):       filepath.Join(wt, "src"),
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}

	inside := func(p string) bool {
		for _, dir := range []string{wt, real, resolvedReal} {
			rel, err := filepath.Rel(dir, filepath.Clean(p))
			if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
				return true
			}
		}
		return false
	}
	var mu sync.Mutex
	var strays []string
	stray := func(call, p string) {
		mu.Lock()
		strays = append(strays, call+" "+p)
		mu.Unlock()
	}
	lstat, readlink, evalSymlinks := approvePathLstat, approvePathReadlink, approvePathEvalSymlinks
	t.Cleanup(func() {
		approvePathLstat, approvePathReadlink, approvePathEvalSymlinks = lstat, readlink, evalSymlinks
	})
	// A look-up outside the worktree is recorded and never made, so this
	// test reaches no network share or automounted host either way.
	approvePathLstat = func(p string) (fs.FileInfo, error) {
		if !inside(p) {
			stray("lstat", p)
			return nil, fs.ErrPermission
		}
		return lstat(p)
	}
	approvePathReadlink = func(p string) (string, error) {
		if !inside(p) {
			stray("readlink", p)
			return "", fs.ErrPermission
		}
		return readlink(p)
	}
	approvePathEvalSymlinks = func(p string) (string, error) {
		if !inside(p) {
			stray("resolve", p)
			return "", fs.ErrPermission
		}
		resolved, err := evalSymlinks(p)
		if err == nil && !inside(resolved) {
			stray("resolve", p+" (followed to "+resolved+")")
		}
		return resolved, err
	}

	url, last := secfixAgentAsksCapture(t)
	client, err := NewClient(ClientOptions{
		Server: url, Project: "alpha", Actor: "run:claude", SessionID: "claude:r1", SessionName: "app-claude-r1", WorkDir: wt,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name   string
		path   string
		inside bool
	}{
		{"a home file", "/Users/owner/Library/LaunchAgents/x.plist", false},
		{"a file outside", filepath.Join(outside, ".zshenv"), false},
		{"a network share", "//nodevas-secfix.invalid/share/x", false},
		{"a WebDAV share", `\\nodevas-secfix.invalid@SSL@443\share\x`, false},
		{"an automounted host", "/net/nodevas-secfix.invalid/x", false},
		{"through a link out", filepath.Join(wt, "docs", "home", "x.plist"), false},
		{"through a relative link climbing out", filepath.Join(wt, "docs", "up", "x"), false},
		{"through a link to a network share", filepath.Join(wt, "docs", "unc", "x"), false},
		{"through a link to itself", filepath.Join(wt, "loop", "x"), false},
		{"a file used as a folder", filepath.Join(wt, "src", "notes.txt", "x"), false},
		{"through a link in the worktree", filepath.Join(wt, "lib", "x.go"), true},
		{"through a relative link in the worktree", filepath.Join(wt, "docs", "sib", "x.go"), true},
		{"through a link by the sidecar's path", filepath.Join(real, "alias", "x.go"), true},
	} {
		mu.Lock()
		strays = nil
		mu.Unlock()
		raw, err := json.Marshal(map[string]any{"file_path": c.path, "content": "x"})
		if err != nil {
			t.Fatal(err)
		}
		client.ApproveTool(context.Background(), "Write", raw)
		body := last()
		if body == nil {
			t.Fatalf("%s: no ask reached the hub", c.name)
		}
		if vouched, _ := body["toolPathInWorktree"].(bool); vouched != c.inside {
			t.Errorf("%s: toolPathInWorktree = %v, want %v", c.name, body["toolPathInWorktree"], c.inside)
		}
		mu.Lock()
		if len(strays) > 0 {
			t.Errorf("%s: approve_tool looked up %q outside the worktree before anyone answered", c.name, strays)
		}
		mu.Unlock()
	}
}
