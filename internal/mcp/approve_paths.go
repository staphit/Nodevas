package mcp

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// toolPathKeys are the input fields (lower case) in which the agent CLIs'
// file tools name the file they write: Claude Code's file_path (Write, Edit,
// MultiEdit) and notebook_path (NotebookEdit), and path.
var toolPathKeys = map[string]bool{"file_path": true, "notebook_path": true, "path": true}

// The file system look-ups the check below makes, swapped in a test to see
// that none of them reaches outside the worktree.
var (
	approvePathLstat        = os.Lstat
	approvePathReadlink     = os.Readlink
	approvePathEvalSymlinks = filepath.EvalSymlinks
)

// writesOnlyInWorkDir reports whether a file tool's input names at least one
// file and every file it names is inside c.workDir (a run's worktree: the
// sidecar runs there) as the system resolves it: no symlink out of it, no
// "..", and no hidden file or folder on the way (.git, .claude, .envrc,
// which the CLIs guard even in the worktree, and which can run code). The
// hub lets an allow for the run cover such a call and no other
// (agents.AskInput.ToolPathInWorktree); anything this cannot tell asks.
func (c *Client) writesOnlyInWorkDir(input json.RawMessage) bool {
	if c.workDir == "" {
		return false
	}
	root, err := approvePathEvalSymlinks(c.workDir)
	if err != nil {
		return false
	}
	var fields map[string]any
	if json.Unmarshal(input, &fields) != nil {
		return false
	}
	found := false
	for key, value := range fields {
		if !toolPathKeys[strings.ToLower(key)] {
			continue
		}
		path, ok := value.(string)
		if !ok || !pathInWorkDir(c.workDir, root, path) {
			return false
		}
		found = true
	}
	return found
}

// maxPathLinks bounds the symlinks one path may pass through, as the system
// does.
const maxPathLinks = 40

// pathInWorkDir reports whether the absolute path p is a file below root
// (workDir resolved already), every symlink on the way followed, with no
// part of it below root hidden. Nothing is looked up on disk unless p, as
// written, is below workDir or root, and no symlink is followed out of
// them: on Windows even a look at \\host\share sends the person's sign-in
// to that host, and on macOS a look under /net/<host> mounts it, before
// anyone has answered. Claude Code asks about such paths rather than touch
// them, so they reach approve_tool.
func pathInWorkDir(workDir, root, p string) bool {
	native := filepath.FromSlash(p)
	if !filepath.IsAbs(native) || networkPath(native) {
		return false
	}
	// The system climbs ".." from where a symlink before it points, which
	// cleaning the path would not.
	for _, part := range pathParts(native) {
		if part == ".." {
			return false
		}
	}
	clean := filepath.Clean(native)
	rel, ok := belowWorkDir(workDir, root, clean)
	if !ok || rel == "." || !linksStayIn(workDir, root, rel) {
		return false
	}
	resolved, ok := resolvedPath(clean)
	if !ok {
		return false
	}
	rel, err := filepath.Rel(root, resolved)
	if err != nil || rel == "." || filepath.IsAbs(rel) {
		return false
	}
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		// ".." (outside root) included.
		if strings.HasPrefix(part, ".") {
			return false
		}
	}
	return true
}

// pathParts is p split at its separators, empty parts dropped.
func pathParts(p string) []string {
	return strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == filepath.Separator })
}

// networkPath reports a Windows path on a UNC or device volume (\\host\share,
// \\?\..., \\.\..., \??\...): a look at one can reach another machine.
func networkPath(p string) bool {
	vol := filepath.VolumeName(p)
	return vol != "" && os.IsPathSeparator(vol[0])
}

// belowWorkDir is p relative to the worktree when p, cleaned, is the
// worktree or below it as written, by its resolved path root or by workDir,
// the path the sidecar was given (which may lead to root through a
// symlink, as macOS's /var does). It looks nothing up.
func belowWorkDir(workDir, root, p string) (string, bool) {
	for _, dir := range []string{root, workDir} {
		rel, err := filepath.Rel(dir, p)
		if err == nil && !filepath.IsAbs(rel) && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return rel, true
		}
	}
	return "", false
}

// linksStayIn walks rel down from root one part at a time, as the system
// will, and reports false at the first symlink whose target, as written, is
// not in the worktree, before anything at that target is looked up: a
// repository can carry a link to \\host\share or /net/host as well as to ~.
// Past the first part that does not exist yet there is nothing to follow.
// Anything else odd on the way (a file used as a folder, a device, a Windows
// junction, a loop) is refused too. Every look-up is in a folder below root
// with no symlink in its path.
func linksStayIn(workDir, root, rel string) bool {
	parts := pathParts(rel)
	cur, links := root, 0
	for len(parts) > 0 {
		part := parts[0]
		parts = parts[1:]
		switch part {
		case ".":
			continue
		case "..":
			// Only from a link's target. cur has no symlink in it, so its
			// parent is where the system climbs to.
			if cur == root {
				return false
			}
			cur = filepath.Dir(cur)
			continue
		}
		next := filepath.Join(cur, part)
		info, err := approvePathLstat(next)
		if errors.Is(err, fs.ErrNotExist) {
			return true
		}
		if err != nil {
			return false
		}
		mode := info.Mode()
		switch {
		case mode&fs.ModeSymlink != 0:
			links++
			if links > maxPathLinks {
				return false
			}
			target, err := approvePathReadlink(next)
			if err != nil || target == "" {
				return false
			}
			switch {
			case filepath.IsAbs(target):
				// Cleaning is safe only with no ".." to climb from a link.
				for _, tp := range pathParts(target) {
					if tp == ".." {
						return false
					}
				}
				trel, ok := belowWorkDir(workDir, root, filepath.Clean(target))
				if !ok || networkPath(target) {
					return false
				}
				cur, parts = root, append(pathParts(trel), parts...)
			case filepath.VolumeName(target) != "" || os.IsPathSeparator(target[0]):
				// Windows: C:x or \x, from a drive rather than from the link.
				return false
			default:
				parts = append(pathParts(target), parts...)
			}
		case mode.IsDir():
			cur = next
		case mode.IsRegular() && len(parts) == 0:
			return true
		default:
			return false
		}
	}
	return true
}

// resolvedPath is p with every symlink in it followed, for a p whose end may
// not exist yet: the deepest part that exists is resolved and the rest put
// back on it. ok is false when a part exists but does not resolve (a symlink
// to nothing yet, which a write would follow wherever it points).
func resolvedPath(p string) (string, bool) {
	rest := ""
	for dir := p; ; {
		if real, err := approvePathEvalSymlinks(dir); err == nil {
			return filepath.Join(real, rest), true
		}
		if _, err := approvePathLstat(dir); !errors.Is(err, fs.ErrNotExist) {
			return "", false
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		rest = filepath.Join(filepath.Base(dir), rest)
		dir = parent
	}
}
