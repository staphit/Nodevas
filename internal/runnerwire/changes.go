package runnerwire

// Changes and pull requests (W3). After the agent exits, the runner commits
// whatever it changed in the run's worktree, pushes the branch and opens a pull
// request with the owner's own gh login, then keeps watching that PR (state and
// CI) until it is merged or closed, when it removes the worktree. The hub only
// records what the runner reports.
//
//	runner → hub  changes {runId, changes}   before finish; at most once per run
//	runner → hub  pr      {runId, pr}        when the PR opens and whenever its
//	                                         state or CI changes, also after finish

// Message types.
const (
	TypeChanges = "changes"
	TypePR      = "pr"
)

// File change statuses.
const (
	FileAdded    = "added"
	FileModified = "modified"
	FileDeleted  = "deleted"
	FileRenamed  = "renamed"
)

// PR states.
const (
	PROpen   = "open"
	PRMerged = "merged"
	PRClosed = "closed"
)

// CI statuses, rolled up over the PR's checks.
const (
	CINone    = ""        // no checks reported (yet)
	CIPending = "pending" // at least one check still running, none failed
	CISuccess = "success"
	CIFailure = "failure"
)

// Limits.
const (
	// MaxPatchBytes caps RunChanges.Patch; a bigger diff keeps the file list
	// and counts and drops the patch (PatchTruncated).
	MaxPatchBytes = 1 << 20
	// MaxChangedFiles caps RunChanges.Files; FilesTotal still counts every
	// file.
	MaxChangedFiles = 2000
	// MaxChangesMessageBytes caps one changes message, in place of
	// MaxMessageBytes: a full MaxPatchBytes patch escapes to well over 1 MiB
	// of JSON (Go writes < > & as six bytes each), plus the file list.
	MaxChangesMessageBytes = 8 << 20
)

// FileChange is one file in a run's commit.
type FileChange struct {
	Path   string `json:"path"`
	Status string `json:"status"`
	// OldPath is set for a rename.
	OldPath   string `json:"oldPath,omitempty"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	// Binary files have no line counts.
	Binary bool `json:"binary,omitempty"`
}

// RunChanges is what a run changed: `git diff <base>...<commit>`.
type RunChanges struct {
	// Commit is the run's commit SHA; "" when the agent changed nothing.
	Commit string       `json:"commit"`
	Base   string       `json:"base"`
	Files  []FileChange `json:"files"`
	// FilesTotal is how many files the change touched, counted before the
	// runner cut Files to MaxChangedFiles or to fit the message, or left out
	// a file whose path is too long to send: more than len(Files) says the
	// list leaves files out. A runner from before it sends none (0); see
	// FilesIncomplete.
	FilesTotal int `json:"filesTotal,omitempty"`
	Additions  int `json:"additions"`
	Deletions  int `json:"deletions"`
	// Patch is the unified diff, at most MaxPatchBytes.
	Patch          string `json:"patch,omitempty"`
	PatchTruncated bool   `json:"patchTruncated,omitempty"`
	// PatchPruned says history retention cleared a run's patch on the hub;
	// the files and counts are what is left. The hub ignores it in a
	// runner's report.
	PatchPruned bool `json:"patchPruned,omitempty"`
}

// FilesIncomplete reports whether Files may leave out a file the change
// touched. A check that looks for a path in Files (the autopilot's merge
// hold, the staged pipeline's diff guard) must then fail closed: an agent
// can pad its change until the path that matters is the one cut. It is
// incomplete when:
//   - the runner counted more files than it listed (FilesTotal);
//   - the list is at MaxChangedFiles, where a runner from before FilesTotal
//     cut it without saying so (one that dropped files to fit the message
//     said nothing either and cannot be told apart: such runners must be
//     upgraded);
//   - there is a commit but no file listed, which is what a runner sends
//     when git could not list them.
func (c *RunChanges) FilesIncomplete() bool {
	return c.FilesTotal > len(c.Files) || len(c.Files) >= MaxChangedFiles ||
		(c.Commit != "" && len(c.Files) == 0)
}

// PRInfo is a run's pull request as the runner last saw it.
type PRInfo struct {
	URL    string `json:"url"`
	Number int    `json:"number"`
	State  string `json:"state"`
	Draft  bool   `json:"draft,omitempty"`
	CI     string `json:"ci"`
	// HeadSHA is the commit the CI status belongs to.
	HeadSHA string `json:"headSha,omitempty"`
	// Error says why no PR could be opened (no origin remote, gh missing or
	// not signed in, push refused). URL is then "".
	Error string `json:"error,omitempty"`
}

// Run fields filled from W3 (added to Run in runs.go): Commit, FilesChanged,
// Additions, Deletions, PRNumber, PRState, PRError — alongside the existing
// PRURL and CIStatus.

// RunChangesResponse is the body of GET /api/runs/:id/changes. Changes is nil
// for a run that reported none (yet).
type RunChangesResponse struct {
	Changes *RunChanges `json:"changes"`
}
