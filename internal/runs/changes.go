package runs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"nodevas/internal/locale"
	"nodevas/internal/runnerwire"
)

// Changes and pull requests (W3). The runner reports what a run committed
// once, and its pull request whenever the PR's state or CI moves, for as long
// as it watches the PR. The hub records both; it never touches git itself.

// ChangesGrace is how long after a run ends its changes are still accepted.
// The runner sends them before the finish, so this only covers a message that
// was delayed or resent after a reconnect.
const ChangesGrace = time.Hour

// Limits on what a changes or pr message may carry, besides runnerwire's.
const (
	MaxPathBytes   = 1024
	MaxPRURLBytes  = 512
	maxCommitBytes = 64        // a SHA-256 object name; SHA-1 is 40
	maxInteger     = 1<<31 - 1 // the most an INTEGER column holds
)

var fileStatuses = map[string]bool{
	runnerwire.FileAdded: true, runnerwire.FileModified: true,
	runnerwire.FileDeleted: true, runnerwire.FileRenamed: true,
}

var prStates = map[string]bool{
	runnerwire.PROpen: true, runnerwire.PRMerged: true, runnerwire.PRClosed: true,
}

var ciStatuses = map[string]bool{
	runnerwire.CINone: true, runnerwire.CIPending: true,
	runnerwire.CISuccess: true, runnerwire.CIFailure: true,
}

// invalidf is an ErrInvalid saying why, in both languages.
func invalidf(english, chinese string, args ...any) error {
	return locale.Errorf("%w: "+english, "%w："+chinese, append([]any{ErrInvalid}, args...)...)
}

func isHex(s string) bool {
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F') {
			return false
		}
	}
	return true
}

// validPath is a repository path as git prints it: text, no NUL (PostgreSQL
// text cannot hold one), within MaxPathBytes.
func validPath(p string, required bool) bool {
	if p == "" {
		return !required
	}
	return len(p) <= MaxPathBytes && utf8.ValidString(p) && !strings.ContainsRune(p, 0)
}

// ValidateChanges checks a changes report against the limits. A report that
// breaks them is refused whole rather than stored in part.
func ValidateChanges(ch runnerwire.RunChanges) error {
	if len(ch.Commit) > maxCommitBytes || !isHex(ch.Commit) {
		return invalidf("commit is not an object name", "commit 不是物件名稱")
	}
	if len(ch.Base) > maxShortField || !utf8.ValidString(ch.Base) || strings.ContainsRune(ch.Base, 0) {
		return invalidf("base is not a branch name", "base 不是分支名稱")
	}
	if len(ch.Files) > runnerwire.MaxChangedFiles {
		return invalidf("%d files, over %d", "%d 個檔案，超過 %d", len(ch.Files), runnerwire.MaxChangedFiles)
	}
	// 0 is a runner from before FilesTotal. A total below the list would
	// make a cut list look whole; the run's files_changed column holds it.
	if ch.FilesTotal < 0 || ch.FilesTotal > maxInteger || (ch.FilesTotal != 0 && ch.FilesTotal < len(ch.Files)) {
		return invalidf("files total %d is not between the %d files listed and %d", "檔案總數 %d 不在列出的 %d 個檔案與 %d 之間",
			ch.FilesTotal, len(ch.Files), maxInteger)
	}
	if len(ch.Patch) > runnerwire.MaxPatchBytes {
		return invalidf("patch over %d bytes", "修補檔超過 %d 位元組", runnerwire.MaxPatchBytes)
	}
	if ch.Additions < 0 || ch.Deletions < 0 {
		return invalidf("negative line counts", "行數不能是負數")
	}
	for i, f := range ch.Files {
		if !validPath(f.Path, true) || !validPath(f.OldPath, false) {
			return invalidf("file %d: path missing, over %d bytes or not text", "第 %d 個檔案：路徑缺少、超過 %d 位元組或不是文字", i, MaxPathBytes)
		}
		if !fileStatuses[f.Status] {
			return invalidf("file %d: status %q", "第 %d 個檔案：狀態「%s」", i, f.Status)
		}
		if f.Additions < 0 || f.Deletions < 0 {
			return invalidf("file %d: negative line counts", "第 %d 個檔案：行數不能是負數", i)
		}
	}
	return nil
}

// ValidatePR checks a pull request report. URL is "" when no PR could be
// opened (Error says why); otherwise it is an https:// link and State is set.
func ValidatePR(pr runnerwire.PRInfo) error {
	if pr.URL != "" {
		if len(pr.URL) > MaxPRURLBytes || !strings.HasPrefix(pr.URL, "https://") {
			return invalidf("pr url must be https:// and at most %d bytes", "PR 網址須為 https:// 且最多 %d 位元組", MaxPRURLBytes)
		}
		if strings.IndexFunc(pr.URL, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
			return invalidf("pr url has spaces or control characters", "PR 網址含有空白或控制字元")
		}
		u, err := url.Parse(pr.URL)
		if err != nil || u.Host == "" || u.User != nil {
			return invalidf("pr url is not a link", "PR 網址不是連結")
		}
		if !prStates[pr.State] {
			return invalidf("pr state %q", "PR 狀態「%s」", pr.State)
		}
	} else if pr.State != "" && !prStates[pr.State] {
		return invalidf("pr state %q", "PR 狀態「%s」", pr.State)
	}
	if pr.Number < 0 || pr.Number > 1<<31-1 {
		return invalidf("pr number out of range", "PR 編號超出範圍")
	}
	if !ciStatuses[pr.CI] {
		return invalidf("ci status %q", "CI 狀態「%s」", pr.CI)
	}
	if len(pr.HeadSHA) > maxCommitBytes || !isHex(pr.HeadSHA) {
		return invalidf("pr head is not an object name", "PR head 不是物件名稱")
	}
	return nil
}

// acceptsChanges reports whether a run in this state may still record its
// changes: while running, or within ChangesGrace of ending after it ran.
func (s *Store) acceptsChanges(r Record) bool {
	switch r.Status {
	case runnerwire.RunRunning:
		return true
	case runnerwire.RunSucceeded, runnerwire.RunFailed, runnerwire.RunCancelled:
		if r.StartedAt == "" {
			return false // ended before it ever ran
		}
		finished, err := time.Parse(time.RFC3339Nano, r.FinishedAt)
		return err == nil && s.clock().Sub(finished) <= ChangesGrace
	}
	return false
}

// SetChanges records what a run committed, as its runner reports it, and
// copies the counts onto the run. It reports whether anything was stored: a
// run keeps the first report it gets, and a resend is ignored.
func (s *Store) SetChanges(ctx context.Context, runID, runnerID string, ch runnerwire.RunChanges) (Record, bool, error) {
	if err := ValidateChanges(ch); err != nil {
		return Record{}, false, err
	}
	current, err := s.Get(ctx, runID)
	if err != nil {
		return Record{}, false, err
	}
	if current.RunnerID != runnerID {
		return Record{}, false, ErrNotFound
	}
	if !s.acceptsChanges(current) {
		return current, false, locale.Errorf("%w: changes for a %s run", "%w：%s 執行的變更", ErrTransition, current.Status)
	}
	files := ch.Files
	if files == nil {
		files = []runnerwire.FileChange{}
	}
	rawFiles, err := json.Marshal(files)
	if err != nil {
		return Record{}, false, err
	}
	patch := strings.ReplaceAll(Truncate(ch.Patch, runnerwire.MaxPatchBytes), "\x00", "")
	truncated := 0
	if ch.PatchTruncated {
		truncated = 1
	}
	// The run counts every file the change touched, the ones its runner
	// could not list too; Changes reads it back as FilesTotal.
	total := max(ch.FilesTotal, len(files))
	// Line counts are capped at what their INTEGER columns hold rather than
	// refused: an agent can make git count billions of lines cheaply (many
	// paths naming one big blob), and a refused report is a run whose files
	// nobody can check.
	additions, deletions := min(ch.Additions, maxInteger), min(ch.Deletions, maxInteger)
	stored := false
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		stored = false
		result, err := tx.ExecContext(ctx, `
INSERT INTO run_changes (run_id, commit_sha, base, files, additions, deletions, patch, patch_truncated, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (run_id) DO NOTHING`,
			runID, ch.Commit, ch.Base, string(rawFiles), int64(additions), int64(deletions),
			patch, int64(truncated), s.stamp())
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil || n == 0 {
			return err
		}
		stored = true
		_, err = tx.ExecContext(ctx,
			`UPDATE runs SET commit_sha = ?, files_changed = ?, additions = ?, deletions = ? WHERE id = ?`,
			ch.Commit, int64(total), int64(additions), int64(deletions), runID)
		return err
	})
	if err != nil {
		return Record{}, false, err
	}
	if !stored {
		return current, false, nil
	}
	latest, err := s.Get(ctx, runID)
	return latest, true, err
}

// Changes returns what a run committed, or nil when its runner has reported
// nothing (yet).
func (s *Store) Changes(ctx context.Context, runID string) (*runnerwire.RunChanges, error) {
	var out runnerwire.RunChanges
	var files string
	var additions, deletions, truncated, total int64
	// The run's files_changed is FilesTotal (SetChanges); before it was
	// reported, it was the length of the list.
	err := s.db.QueryRowContext(ctx, `
SELECT c.commit_sha, c.base, c.files, c.additions, c.deletions, c.patch, c.patch_truncated, c.patch_pruned, r.files_changed
FROM run_changes c JOIN runs r ON r.id = c.run_id WHERE c.run_id = ?`, runID).Scan(
		&out.Commit, &out.Base, &files, &additions, &deletions, &out.Patch, &truncated, &out.PatchPruned, &total)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(files), &out.Files); err != nil {
		return nil, err
	}
	if out.Files == nil {
		out.Files = []runnerwire.FileChange{}
	}
	out.Additions, out.Deletions, out.PatchTruncated = int(additions), int(deletions), truncated != 0
	out.FilesTotal = max(int(total), len(out.Files))
	return &out, nil
}

// SetPR records a run's pull request as its runner last saw it, in whatever
// status the run is: the runner keeps watching the PR long after the run
// ends. It reports whether anything the API shows changed.
func (s *Store) SetPR(ctx context.Context, runID, runnerID string, pr runnerwire.PRInfo) (Record, bool, error) {
	_, latest, changed, err := s.setPR(ctx, runID, runnerID, pr)
	return latest, changed, err
}

// setPR is SetPR that also returns the run as it was before, so the caller
// can tell what moved (CI turning red).
func (s *Store) setPR(ctx context.Context, runID, runnerID string, pr runnerwire.PRInfo) (Record, Record, bool, error) {
	if err := ValidatePR(pr); err != nil {
		return Record{}, Record{}, false, err
	}
	current, err := s.Get(ctx, runID)
	if err != nil {
		return Record{}, Record{}, false, err
	}
	if current.RunnerID != runnerID {
		return Record{}, Record{}, false, ErrNotFound
	}
	prError := strings.ReplaceAll(Truncate(pr.Error, MaxErrorBytes), "\x00", "")
	if current.PRURL == pr.URL && current.PRNumber == pr.Number && current.PRState == pr.State &&
		current.CIStatus == pr.CI && current.PRError == prError && current.PRHeadSHA == pr.HeadSHA {
		return current, current, false, nil
	}
	if _, err := s.db.ExecContext(ctx, `
UPDATE runs SET pr_url = ?, pr_number = ?, pr_state = ?, ci_status = ?, pr_error = ?, pr_head_sha = ?
WHERE id = ? AND runner_id = ?`,
		pr.URL, int64(pr.Number), pr.State, pr.CI, prError, pr.HeadSHA, runID, runnerID); err != nil {
		return Record{}, Record{}, false, err
	}
	latest, err := s.Get(ctx, runID)
	return current, latest, true, err
}
