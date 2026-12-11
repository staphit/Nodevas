package runner

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"nodevas/internal/pathfold"
)

// What of a run's staged changes is agent config (unstageRepoConfig). The
// next run on the branch checks the commit out and opens its config by the
// usual name, and what that opens is up to the file system, not git: an
// agent that may only edit files can reach the config by a name the file
// system folds to it (ſettings.json on macOS), or through a symlink on the
// way, its own (.claude -> docs/cfg) or one the repository already has. The
// worktree is no guide to that: the agent may remove or retarget there a
// link the commit keeps, since taking the link's change out puts HEAD's
// back. So each config path is looked up as a checkout of the commit would
// open it, in the tree the index would commit, following that tree's
// symlinks and matching names folded; and in HEAD's tree too, for config the
// run deleted. Every staged change that lookup goes through is taken back
// out, and the lookup repeats on the tree that leaves, until it takes out
// nothing more.

const (
	// maxRepoConfigLinks bounds the symlinks one lookup follows, as the
	// system does (ELOOP).
	maxRepoConfigLinks = 40
	// maxRepoConfigSteps bounds all the lookups of one resetRepoConfig. A
	// repository's own layout takes a few dozen; past this the commit fails,
	// rather than leave the rest unchecked.
	maxRepoConfigSteps = 4096
)

// resetRepoConfig takes what of staged (the index's changes in the worktree
// dir against HEAD, slash-separated, a rename as its old and new path) is
// agent config back out of the index, as HEAD has it, and returns the paths
// it reset: each one, with whatever was under it ("" is the whole tree).
func resetRepoConfig(ctx context.Context, dir string, staged, configs []string) ([]string, error) {
	t := &repoConfigTrees{ctx: ctx, dir: dir, trees: map[string][]repoConfigTreeEntry{},
		links: map[string]string{}, lstat: map[string]fs.FileInfo{}}
	var roots, more []string
	covered := func(path string) bool {
		under := func(root string) bool { return repoConfigUnder(path, root) }
		return slices.ContainsFunc(roots, under) || slices.ContainsFunc(more, under)
	}
	match := func(tree string) error {
		for _, config := range configs {
			err := t.lookup(tree, config, func(path string, whole bool) {
				if covered(path) {
					return
				}
				if slices.ContainsFunc(staged, func(s string) bool {
					return !covered(s) && (s == path || whole && repoConfigUnder(s, path))
				}) {
					more = append(more, path)
				}
			})
			if err != nil {
				return err
			}
		}
		return nil
	}
	head, err := git(ctx, dir, "rev-parse", "--verify", "--quiet", "HEAD^{tree}")
	if err != nil {
		return nil, err
	}
	if err := match(strings.TrimSpace(head)); err != nil {
		return nil, err
	}
	for {
		tree, err := git(ctx, dir, "write-tree")
		if err != nil {
			return nil, err
		}
		if err := match(strings.TrimSpace(tree)); err != nil {
			return nil, err
		}
		if len(more) == 0 {
			return roots, nil
		}
		args := []string{"reset", "-q", "--"}
		for _, root := range more {
			if root == "" {
				root = "."
			}
			args = append(args, ":(literal)"+root)
		}
		if _, err := git(ctx, dir, args...); err != nil {
			return nil, err
		}
		roots, more = append(roots, more...), nil
	}
}

// repoConfigUnder reports whether path is root or in it ("" is the whole
// tree).
func repoConfigUnder(path, root string) bool {
	return root == "" || path == root || strings.HasPrefix(path, root+"/")
}

// errRepoConfigSteps is a commit's agent config that could not be checked
// in maxRepoConfigSteps.
var errRepoConfigSteps = errors.New("too many symlinks and look-alike names on the way to the agent config to check")

// repoConfigTrees looks agent config up in a worktree's git trees, reading
// each tree and symlink once.
type repoConfigTrees struct {
	ctx context.Context
	// dir is the worktree.
	dir string
	// trees is each tree's entries, by its id.
	trees map[string][]repoConfigTreeEntry
	// links is each symlink's target, by its blob's id.
	links map[string]string
	// lstat is the worktree's, nil where there is nothing.
	lstat map[string]fs.FileInfo
	steps int
}

// repoConfigTreeEntry is an entry of a git tree, as ls-tree has it.
type repoConfigTreeEntry struct {
	mode, id, name string
}

// lookup calls visit with what opening config (slash-separated) in a
// checkout of tree (an id) goes through, each by its path in tree: every
// directory, symlink or file on the way, and last the config itself, whole as
// everything under it is config too ("" being the whole tree). A name
// matches every entry pathfold folds alike, or that the worktree's file
// system opens as the same file (sameName), and the lookup goes on through
// each: a checkout may hold any one of them by that name. It stops where a
// name is missing, a symlink leads out of the tree, or a symlink is one too
// many (ELOOP).
func (t *repoConfigTrees) lookup(tree, config string, visit func(path string, whole bool)) error {
	type step struct {
		dir   string   // the directory looked in, "" the tree's root
		todo  []string // the components left to look up there
		links int      // the symlinks followed to get there
	}
	stack := []step{{todo: strings.Split(config, "/")}}
	seen := map[string]int{}
	for len(stack) > 0 {
		s := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		dir, todo, ok := repoConfigClean(s.dir, s.todo)
		if !ok {
			continue
		}
		if len(todo) == 0 {
			visit(dir, true)
			continue
		}
		key := dir + "\x00" + strings.Join(todo, "/")
		if links, ok := seen[key]; ok && links <= s.links {
			continue
		}
		seen[key] = s.links
		if t.steps++; t.steps > maxRepoConfigSteps {
			return errRepoConfigSteps
		}
		entries, err := t.dirEntries(tree, dir)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if !t.sameName(dir, e.name, todo[0]) {
				continue
			}
			path := e.name
			if dir != "" {
				path = dir + "/" + e.name
			}
			switch {
			case strings.HasPrefix(e.mode, "04"): // a directory
				visit(path, false)
				stack = append(stack, step{dir: path, todo: todo[1:], links: s.links})
			case e.mode == "120000": // a symlink, relative to dir
				visit(path, false)
				if s.links >= maxRepoConfigLinks {
					continue
				}
				target, err := t.link(e.id)
				if err != nil {
					return err
				}
				// An absolute target, or one rooted at a drive, is out of
				// the tree.
				slashed := filepath.ToSlash(target)
				if slashed == "" || strings.HasPrefix(slashed, "/") || filepath.VolumeName(target) != "" {
					continue
				}
				next := append(strings.Split(slashed, "/"), todo[1:]...)
				stack = append(stack, step{dir: dir, todo: next, links: s.links + 1})
			default: // a file, or a submodule, which a checkout leaves empty
				visit(path, true)
			}
		}
	}
	return nil
}

// repoConfigClean takes "", "." and ".." off the front of todo, looked up in
// dir; not ok when ".." leads out of the tree.
func repoConfigClean(dir string, todo []string) (string, []string, bool) {
	for len(todo) > 0 {
		switch todo[0] {
		case "", ".":
		case "..":
			if dir == "" {
				return "", nil, false
			}
			if i := strings.LastIndexByte(dir, '/'); i >= 0 {
				dir = dir[:i]
			} else {
				dir = ""
			}
		default:
			return dir, todo, true
		}
		todo = todo[1:]
	}
	return dir, todo, true
}

// sameName reports whether a checkout opening want in dir may get have, an
// entry there: the names fold alike, or the worktree's file system already
// takes one for the other.
func (t *repoConfigTrees) sameName(dir, have, want string) bool {
	if pathfold.Equal(have, want) {
		return true
	}
	w := t.lstatAt(dir, want)
	if w == nil {
		return false
	}
	h := t.lstatAt(dir, have)
	return h != nil && os.SameFile(h, w)
}

func (t *repoConfigTrees) lstatAt(dir, name string) fs.FileInfo {
	path := filepath.Join(t.dir, filepath.FromSlash(dir), name)
	info, ok := t.lstat[path]
	if !ok {
		info, _ = os.Lstat(path)
		t.lstat[path] = info
	}
	return info
}

// dirEntries is what tree holds in dir, a directory in it.
func (t *repoConfigTrees) dirEntries(tree, dir string) ([]repoConfigTreeEntry, error) {
	id := tree
	if dir != "" {
		for _, name := range strings.Split(dir, "/") {
			entries, err := t.list(id)
			if err != nil {
				return nil, err
			}
			i := slices.IndexFunc(entries, func(e repoConfigTreeEntry) bool {
				return e.name == name && strings.HasPrefix(e.mode, "04")
			})
			if i < 0 {
				return nil, fmt.Errorf("no directory %s in tree %s", dir, tree)
			}
			id = entries[i].id
		}
	}
	return t.list(id)
}

// list is a tree's entries.
func (t *repoConfigTrees) list(id string) ([]repoConfigTreeEntry, error) {
	if entries, ok := t.trees[id]; ok {
		return entries, nil
	}
	out, err := git(t.ctx, t.dir, "ls-tree", "-z", id)
	if err != nil {
		return nil, err
	}
	var entries []repoConfigTreeEntry
	for _, line := range strings.Split(strings.TrimRight(out, "\x00"), "\x00") {
		// <mode> SP <type> SP <id> TAB <name>
		meta, name, ok := strings.Cut(line, "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 3 {
			continue
		}
		entries = append(entries, repoConfigTreeEntry{mode: fields[0], id: fields[2], name: name})
	}
	t.trees[id] = entries
	return entries, nil
}

// link is a symlink's target, its blob's content.
func (t *repoConfigTrees) link(id string) (string, error) {
	if target, ok := t.links[id]; ok {
		return target, nil
	}
	target, err := git(t.ctx, t.dir, "cat-file", "blob", id)
	if err != nil {
		return "", err
	}
	t.links[id] = target
	return target, nil
}
