// The git directory comes with the project folder: a clone, a shared folder,
// or a pull in the checkout a project sits in can put anything under
// <project>/.vised/git, at any time. Git takes its settings from there (the
// config's filters, includes and URL rewrites run programs or send a push
// elsewhere; info/attributes applies them; commondir names another git
// directory to take all of it from; alternates add another object store).
// And git writes, or deletes, through a link it finds there: the index, the
// reflog and the config are written where their link points, git init copies
// its sample hooks into whatever folder hooks is, and gc deletes folders
// through a link at worktrees or rr-cache and old files through one in the
// object store. So only the objects and refs are taken as found, as the
// history they are. Before every command everything else git reads goes back
// to what Nodevas writes, or goes, and no link is left where git would
// follow it.

package gitrepo

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"nodevas/internal/locale"
)

// ErrUnsafeState marks a .vised or .vised/git that is a link, or a link where
// the history is kept.
var ErrUnsafeState = locale.Errorf("the project's history folder is not safe to use", "專案的歷史紀錄資料夾不安全，無法使用")

// selfIgnore is .vised/.gitignore: see secure.
const selfIgnore = "# Written by Nodevas: .vised/ is its own state, not your repository's.\n*\n"

// history is what holds the history at the top of the git directory: HEAD,
// the refs and the object store. Git writes into these by name, so a link at
// one, or anywhere among the refs or the object store's folders, would have
// it write (and gc delete) wherever the link points. One is refused, never
// removed: what it holds, or points at, may be someone's history.
var history = map[string]bool{"HEAD": true, "objects": true, "refs": true}

// untrusted is what git reads or cleans up besides objects and refs, and
// Nodevas never writes, so it is always removed:
//   - commondir names another git directory to read the config, and the
//     rest, from;
//   - info/attributes assigns filters to the project's files;
//   - objects/info/alternates adds another object store, anywhere on disk;
//   - logs is the reflog, which git appends to wherever a link there points.
//     Nodevas never reads it, and its config turns it off, so none comes back;
//   - gc deletes every folder in worktrees that is not a live worktree's, and
//     rerere's old resolutions in rr-cache. The history has neither;
//   - modules holds submodules' git directories, each with a config of its
//     own that git uses when a command goes into the submodule. The history
//     has no submodule, and no command here goes into one (status and the
//     backup's fetch are told not to); none is left for one that would.
var untrusted = []string{"git/commondir", "git/info/attributes", "git/objects/info/alternates", "git/logs",
	"git/worktrees", "git/rr-cache", "git/modules"}

// realDir reports whether info is a folder and not a link to one (or a
// Windows junction).
func realDir(info fs.FileInfo) bool {
	return info.IsDir() && info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) == 0
}

// odd reports whether a folder entry of this type is neither a regular file
// nor a real folder: a link (or a Windows junction), or a pipe or a device
// that a git reading it would wait on forever.
func odd(mode fs.FileMode) bool {
	if mode.IsDir() {
		return mode&(fs.ModeSymlink|fs.ModeIrregular) != 0
	}
	return !mode.IsRegular()
}

func unsafeState(rel string) error {
	return locale.Errorf("%w: %s is a link or not a folder", "%w：%s 是連結或不是資料夾", ErrUnsafeState, rel)
}

// ownDir creates the folder path where it is missing and refuses a link or a
// file there, so nothing made inside it lands somewhere else.
func ownDir(path, rel string) error {
	if err := os.Mkdir(path, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !realDir(info) {
		return unsafeState(rel)
	}
	return nil
}

// secure makes .vised/git Nodevas's own again (see the top of this file). It
// runs before every git command, and costs a few file checks when nothing
// changed.
func (r *Repo) secure() error {
	vised := filepath.Dir(r.gitDir)
	info, err := os.Lstat(vised)
	if err != nil {
		return err
	}
	if !realDir(info) {
		return unsafeState(".vised")
	}
	// Everything below goes through the folder just checked: nothing in it
	// can lead out of it.
	root, err := os.OpenRoot(vised)
	if err != nil {
		return err
	}
	defer root.Close()
	if opened, err := root.Stat("."); err != nil || !os.SameFile(info, opened) {
		return unsafeState(".vised")
	}
	if info, err := root.Lstat("git"); err != nil {
		return err
	} else if !realDir(info) {
		return unsafeState(Dir)
	}
	// A link anywhere else at the top (the index, packed-refs, hooks, info,
	// the config...) goes, and git writes a new file where it needs one. So
	// does one in objects/info (alternates, the commit graph).
	if err := sweep(root, "git", history, false); err != nil {
		return err
	}
	if err := sweep(root, "git/refs", nil, true); err != nil {
		return err
	}
	if err := sweep(root, "git/objects", nil, false); err != nil {
		return err
	}
	if err := sweep(root, "git/objects/info", map[string]bool{}, false); err != nil {
		return err
	}
	// info/ holds only the exclude list Nodevas writes; a file in its place
	// is replaced by a folder.
	gitInfo := filepath.FromSlash("git/info")
	info, err = root.Lstat(gitInfo)
	if err == nil && !realDir(info) {
		if err = root.RemoveAll(gitInfo); err == nil {
			err = fs.ErrNotExist
		}
	}
	if errors.Is(err, fs.ErrNotExist) {
		if err = root.Mkdir(gitInfo, 0o755); errors.Is(err, fs.ErrExist) {
			err = nil // made by another command meanwhile, and checked by the next
		}
	}
	if err != nil {
		return err
	}
	for _, name := range untrusted {
		if err := root.RemoveAll(filepath.FromSlash(name)); err != nil {
			return err
		}
	}
	if err := putBack(root, "git/config", r.config); err != nil {
		return err
	}
	if err := putBack(root, "git/info/exclude", exclude); err != nil {
		return err
	}
	// A project folder can sit inside the user's own repository, where the
	// object store would show up as thousands of untracked files and go in
	// with the next `git add -A`. A .gitignore of "*" in .vised/ makes any
	// enclosing repository ignore the whole folder; this repository
	// excludes .vised/ on its own. One the user edited is theirs.
	if info, err := root.Lstat(".gitignore"); err != nil || !info.Mode().IsRegular() {
		return putBack(root, ".gitignore", selfIgnore)
	}
	return nil
}

// sweep deals with each odd entry (a link, a pipe) in dir, under root: one
// keep names, or any one when keep is nil, is refused; any other is removed,
// the link itself and never what it points at. With deep, the folders in dir
// are swept as well. A missing dir holds nothing. The loose objects and packs
// in the object store's folders are not looked at: git writes a new one
// beside them, never through one, and gc's prune removes a link there, not
// what it points at.
func sweep(root *os.Root, dir string, keep map[string]bool, deep bool) error {
	entries, err := fs.ReadDir(root.FS(), dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := path.Join(dir, entry.Name())
		if odd(entry.Type()) {
			if keep == nil || keep[entry.Name()] {
				return unsafeState(".vised/" + name)
			}
			if err := root.Remove(filepath.FromSlash(name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			continue
		}
		if deep && entry.IsDir() {
			if err := sweep(root, name, keep, deep); err != nil {
				return err
			}
		}
	}
	return nil
}

// putBack makes name, under root, a regular file holding exactly content.
// One that already does is left alone. Anything else (other content, a link,
// a folder) is replaced by a new file renamed over it: a rename replaces a
// link instead of writing where it points, and git never reads a file half
// written.
func putBack(root *os.Root, name, content string) error {
	name = filepath.FromSlash(name)
	info, err := root.Lstat(name)
	switch {
	case err == nil && info.Mode().IsRegular():
		if info.Size() == int64(len(content)) {
			if current, err := root.ReadFile(name); err == nil && string(current) == content {
				return nil
			}
		}
	case err == nil && info.IsDir():
		if err := root.RemoveAll(name); err != nil {
			return err
		}
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return err
	}
	token := make([]byte, 8)
	if _, err := rand.Read(token); err != nil {
		return err
	}
	temp := name + ".nodevas-" + hex.EncodeToString(token)
	file, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = file.WriteString(content)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = root.Rename(temp, name)
	}
	if err != nil {
		_ = root.Remove(temp)
	}
	return err
}

// ownConfig is the repository config Nodevas keeps: what git init writes for
// a repository on this disk and nothing else, but with the reflog off (see
// untrusted). git init probes the disk for file modes, links, case and, on a
// Mac, Unicode names; the same probes run here, in the git directory, so
// putting this config in place of another never changes how the files on
// that disk are read. They run in a folder of their own, where another
// command's secure never removes the probe link.
func ownConfig(gitDir string) (string, error) {
	folder, err := os.MkdirTemp(gitDir, "nodevas-probe-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(folder)
	name := filepath.Join(folder, "probe")
	probe, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return "", err
	}
	if err := probe.Close(); err != nil {
		return "", err
	}
	// File modes count unless the disk cannot keep them: Windows, or a disk
	// that makes every file executable or ignores chmod.
	filemode := false
	if before, err := os.Lstat(name); runtime.GOOS != "windows" && err == nil && before.Mode()&0o100 == 0 &&
		os.Chmod(name, before.Mode()|0o100) == nil {
		after, err := os.Lstat(name)
		filemode = err == nil && after.Mode() != before.Mode()
	}
	// A disk that finds the probe under another case ignores case.
	_, err = os.Lstat(filepath.Join(folder, strings.ToUpper(filepath.Base(name))))
	ignoreCase := err == nil
	symlinks := false
	if err := os.Symlink("testing", name+"-link"); err == nil {
		info, err := os.Lstat(name + "-link")
		symlinks = err == nil && info.Mode()&fs.ModeSymlink != 0
		_ = os.Remove(name + "-link")
	}
	// A Mac disk that finds a name written precomposed (ä) when asked for it
	// decomposed (a and a combining diaeresis).
	precompose := ""
	if runtime.GOOS == "darwin" {
		if file, err := os.OpenFile(name+"-\u00e4", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600); err == nil {
			_ = file.Close()
			_, err := os.Lstat(name + "-a\u0308")
			precompose = strconv.FormatBool(err == nil)
			_ = os.Remove(name + "-\u00e4")
		}
	}

	var b strings.Builder
	b.WriteString("# Written by Nodevas, and written again before every git command it runs here.\n")
	b.WriteString("[core]\n\trepositoryformatversion = 0\n")
	fmt.Fprintf(&b, "\tfilemode = %t\n", filemode)
	b.WriteString("\tbare = false\n\tlogallrefupdates = false\n")
	if !symlinks {
		b.WriteString("\tsymlinks = false\n")
	}
	if ignoreCase {
		b.WriteString("\tignorecase = true\n")
	}
	if precompose != "" {
		fmt.Fprintf(&b, "\tprecomposeunicode = %s\n", precompose)
	}
	return b.String(), nil
}
