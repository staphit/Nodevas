package runs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"

	"nodevas/internal/engine"
	"nodevas/internal/runnerwire"
)

// A runner cuts a run's file list at MaxChangedFiles and, to fit the changes
// message, drops more. An agent can pad its change so the paths that matter
// are the ones cut, so every check that looks for a path in the list must
// fail closed on a list that is not whole: the staged pipeline's diff guard,
// its review skip and the Tester's test-files-only check.

// secfixTruncReport is a changes report as a runner sends it over the wire:
// total is its filesTotal, left out when 0 (a runner from before it).
func secfixTruncReport(t *testing.T, commit string, total int, files []runnerwire.FileChange) runnerwire.RunChanges {
	t.Helper()
	wire := map[string]any{"commit": commit, "base": "main", "files": files}
	lines := 0
	for _, f := range files {
		lines += f.Additions + f.Deletions
	}
	wire["additions"] = lines
	if total != 0 {
		wire["filesTotal"] = total
	}
	raw, err := json.Marshal(wire)
	if err != nil {
		t.Fatal(err)
	}
	var ch runnerwire.RunChanges
	if err := json.Unmarshal(raw, &ch); err != nil {
		t.Fatal(err)
	}
	return ch
}

// secfixTruncPadding is n empty added files that sort before anything else.
func secfixTruncPadding(n int) []runnerwire.FileChange {
	files := make([]runnerwire.FileChange, n)
	for i := range files {
		files[i] = runnerwire.FileChange{Path: fmt.Sprintf("-/pad/%05d", i), Status: runnerwire.FileAdded}
	}
	return files
}

// secfixTruncComplete is stepUpFixture.complete with the changes report given
// as it is (nil: none), returning the pipeline's next run.
func (f *stepUpFixture) secfixTruncComplete(t *testing.T, r Record, ch *runnerwire.RunChanges, head string, result runnerwire.RunResult) Record {
	t.Helper()
	return f.secfixTruncEnd(t, r, ch, head, result, false)
}

// secfixTruncEnd is secfixTruncComplete; with refusable, a report the hub
// refuses is dropped, as the runner API drops it, and the run ends anyway.
func (f *stepUpFixture) secfixTruncEnd(t *testing.T, r Record, ch *runnerwire.RunChanges, head string, result runnerwire.RunResult, refusable bool) Record {
	t.Helper()
	ctx := context.Background()
	if err := f.d.Accept(ctx, f.runner.ID, runnerwire.Accept{RunID: r.ID, Base: "main", Branch: "agent/n1"}); err != nil {
		t.Fatalf("accept %s (%s): %v", r.ID, r.Kind, err)
	}
	if ch != nil {
		if err := f.d.Changes(ctx, f.runner.ID, r.ID, *ch); err != nil && !refusable {
			t.Fatal(err)
		}
	}
	if head != "" {
		if err := f.d.PR(ctx, f.runner.ID, r.ID, runnerwire.PRInfo{URL: "https://github.com/o/r/pull/7", Number: 7, State: "open", CI: runnerwire.CIPending, HeadSHA: head}); err != nil {
			t.Fatal(err)
		}
	}
	if result.Status == "" {
		result.Status = runnerwire.RunSucceeded
	}
	if err := f.d.Finish(ctx, f.runner.ID, r.ID, result); err != nil {
		t.Fatalf("finish %s: %v", r.ID, err)
	}
	return f.latest(t, r)
}

// secfixTruncIncomplete are Executor reports whose lists leave files out: a
// list the runner halved to fit (it says how many files there were), one an
// older runner cut at the cap (it says nothing), and a commit whose files
// the runner could not list at all.
func secfixTruncIncomplete(t *testing.T, r Record) map[string]runnerwire.RunChanges {
	commit := r.ID + "0000000000000000"
	listed := []runnerwire.FileChange{codeFile("pkg/x.go", 3)}
	return map[string]runnerwire.RunChanges{
		"halved":                  secfixTruncReport(t, commit, 1702, append(secfixTruncPadding(850), listed...)),
		"older runner at the cap": secfixTruncReport(t, commit, 0, append(secfixTruncPadding(runnerwire.MaxChangedFiles-1), listed...)),
		"commit, nothing listed":  secfixTruncReport(t, commit, 0, []runnerwire.FileChange{}),
	}
}

func TestSecfixChangeTruncValidateTotal(t *testing.T) {
	files := []runnerwire.FileChange{codeFile("a.go", 1), codeFile("b.go", 1)}
	commit := strings.Repeat("a", 40)
	bad := map[string]int{"below the list": 1, "negative": -1}
	if strconv.IntSize == 64 {
		past := int64(math.MaxInt32) + 1
		bad["past the column"] = int(past)
	}
	for name, total := range bad {
		if err := ValidateChanges(secfixTruncReport(t, commit, total, files)); !errors.Is(err, ErrInvalid) {
			t.Errorf("filesTotal %s (%d): err = %v, want ErrInvalid", name, total, err)
		}
	}
	for name, total := range map[string]int{"none (an older runner)": 0, "the list": 2, "more than listed": 5000} {
		if err := ValidateChanges(secfixTruncReport(t, commit, total, files)); err != nil {
			t.Errorf("filesTotal %s (%d): %v", name, total, err)
		}
	}
}

// The hub keeps the total: the run counts every file, and its changes read
// back as incomplete.
func TestSecfixChangeTruncStoreKeepsTheTotal(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	r := startRun(t, s)
	ch := secfixTruncReport(t, strings.Repeat("b", 40), 1702, secfixTruncPadding(851))
	updated, stored, err := s.SetChanges(ctx, r.ID, "r1", ch)
	if err != nil || !stored {
		t.Fatalf("SetChanges = %v, stored %v", err, stored)
	}
	if updated.FilesChanged != 1702 {
		t.Fatalf("the run counts %d files changed, want 1702", updated.FilesChanged)
	}
	got, err := s.Changes(ctx, r.ID)
	if err != nil || got == nil {
		t.Fatalf("Changes = %+v, %v", got, err)
	}
	raw, _ := json.Marshal(got)
	var back struct {
		FilesTotal int `json:"filesTotal"`
	}
	_ = json.Unmarshal(raw, &back)
	if back.FilesTotal != 1702 || len(got.Files) != 851 {
		t.Fatalf("read back filesTotal %d with %d files listed", back.FilesTotal, len(got.Files))
	}
}

// With no Reviewer stage, an Executor list that is not whole goes to a
// person, as a protected change would.
func TestSecfixChangeTruncGuardWithoutReviewerWaitsHuman(t *testing.T) {
	for name := range secfixTruncIncomplete(t, Record{}) {
		t.Run(name, func(t *testing.T) {
			f := newRoleFixture(t, true)
			wf := &engine.Workflow{Preset: engine.PresetCustom, Stages: engine.Stages{Tester: true}, MaxGreenTries: 3, MaxTesterRounds: 2}
			exec := f.throughRed(t, f.stagedStart(t, wf, nil))
			ch := secfixTruncIncomplete(t, exec)[name]
			verify := f.secfixTruncComplete(t, exec, &ch, head2, runnerwire.RunResult{})
			f.complete(t, verify, stepOutcome{result: green(true)})
			p := f.pipelineOf(t, exec)
			if p.Status != runnerwire.PipelineWaitingHuman || p.Guard == nil || !p.Guard.Violation() ||
				!strings.Contains(p.Reason, "list incomplete") {
				t.Fatalf("pipeline = %s (%s) guard %+v", p.Status, p.Reason, p.Guard)
			}
		})
	}
}

// A small change whose list is not whole is reviewed, and the reviewer is
// told to read the whole diff.
func TestSecfixChangeTruncReviewIsNotSkipped(t *testing.T) {
	f := newRoleFixture(t, true)
	wf := standardStages()
	wf.ReviewerSkipBelowLines = 50
	exec := f.throughRed(t, f.stagedStart(t, wf, nil))
	ch := secfixTruncIncomplete(t, exec)["halved"]
	verify := f.secfixTruncComplete(t, exec, &ch, head2, runnerwire.RunResult{})
	review := f.complete(t, verify, stepOutcome{result: green(true)})
	if review.Kind != runnerwire.JobReview {
		p := f.pipelineOf(t, exec)
		t.Fatalf("a 3-line change with %d files unlisted skipped review: %s (%s)", 1702-len(ch.Files), p.Status, p.Reason)
	}
	job := f.conn.last(t, review.ID)
	if text := job.Prompt + job.Review; !strings.Contains(text, "could not list") || !strings.Contains(text, "TESTS: approve-changes") {
		t.Fatalf("the reviewer is not told the list is incomplete:\n%s", job.Review)
	}
}

// A reviewer's sign-off on an incomplete list is not carried into the next
// round: what it could not see may have changed.
func TestSecfixChangeTruncApprovalIsNotReused(t *testing.T) {
	ctx := context.Background()
	f := newRoleFixture(t, true)
	exec := f.throughRed(t, f.stagedStart(t, standardStages(), func(req *StartRequest) {
		req.Body.Pipeline.Reviewers = []runnerwire.AgentModel{am("codex", "gpt-5"), am("claude", "sonnet")}
	}))
	reviews := func(round int) []Record {
		t.Helper()
		p := f.pipelineOf(t, exec)
		all, err := f.s.PipelineRuns(ctx, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		var out []Record
		for _, r := range all {
			if r.Kind == runnerwire.JobReview && r.Status != runnerwire.RunSucceeded {
				out = append(out, r)
			}
		}
		if len(out) != 2 {
			t.Fatalf("round %d: %d open reviews, want 2", round, len(out))
		}
		return out
	}
	ch := secfixTruncIncomplete(t, exec)["halved"]
	verify := f.secfixTruncComplete(t, exec, &ch, head2, runnerwire.RunResult{})
	f.complete(t, verify, stepOutcome{result: green(true)})
	round1 := reviews(1)
	f.complete(t, round1[0], stepOutcome{result: runnerwire.RunResult{Verdict: runnerwire.VerdictApprove, GuardAck: true}})
	next := f.complete(t, round1[1], stepOutcome{result: runnerwire.RunResult{Verdict: runnerwire.VerdictChanges, Summary: "rename x"}})
	if next.Kind != runnerwire.JobRevise {
		t.Fatalf("after a request for changes: %+v", next.Run)
	}
	again := secfixTruncIncomplete(t, next)["halved"]
	verify = f.secfixTruncComplete(t, next, &again, head3, runnerwire.RunResult{})
	f.complete(t, verify, stepOutcome{result: green(true)})
	if p := f.pipelineOf(t, exec); p.Guard == nil || !p.Guard.Violation() || p.Guard.Approved {
		t.Fatalf("round 2 reused round 1's sign-off on an incomplete list: guard %+v", p.Guard)
	}
}

// A Tester whose list is not whole may have changed more than tests: its
// round fails.
func TestSecfixChangeTruncTesterRoundFails(t *testing.T) {
	f := newRoleFixture(t, true)
	first := f.stagedStart(t, standardStages(), nil)
	ch := secfixTruncReport(t, first.ID+"0000000000000000", 5, []runnerwire.FileChange{testFile("pkg/x_test.go")})
	next := f.secfixTruncComplete(t, first, &ch, head1, runnerwire.RunResult{})
	if next.Kind != runnerwire.JobTest {
		t.Fatalf("a Tester round with 4 files unlisted moved on to %q", next.Kind)
	}
	if review := f.conn.last(t, next.ID).Review; !strings.Contains(review, "could not list") {
		t.Fatalf("retry review = %q", review)
	}
}

// secfixTruncHugeLines is a change git counts at over two billion added
// lines: a few paths that all name one blob of newlines, which costs the
// repository next to nothing. runs.additions is an INTEGER.
func secfixTruncHugeLines(t *testing.T, commit string) runnerwire.RunChanges {
	t.Helper()
	files := []runnerwire.FileChange{{Path: "package.json", Status: runnerwire.FileModified, Additions: 2, Deletions: 1}}
	for i := range 23 {
		files = append(files, runnerwire.FileChange{Path: fmt.Sprintf("data/blank%02d.txt", i), Status: runnerwire.FileAdded, Additions: 97_000_000})
	}
	ch := secfixTruncReport(t, commit, len(files), files)
	return ch
}

// A report with line counts past what the run's columns hold is stored with
// them capped, its file list whole, rather than refused and lost.
func TestSecfixChangeTruncStoreCapsHugeLineCounts(t *testing.T) {
	if strconv.IntSize != 64 {
		t.Skip("line counts past an INTEGER need a 64-bit int")
	}
	ctx := context.Background()
	s := newStore(t)
	r := startRun(t, s)
	ch := secfixTruncHugeLines(t, strings.Repeat("c", 40))
	ch.Deletions = ch.Additions
	updated, stored, err := s.SetChanges(ctx, r.ID, "r1", ch)
	if err != nil || !stored {
		t.Fatalf("a report of %d added lines: SetChanges = %v, stored %v", ch.Additions, err, stored)
	}
	if updated.Additions != math.MaxInt32 || updated.Deletions != math.MaxInt32 || updated.FilesChanged != 24 {
		t.Fatalf("the run counts %d files, +%d -%d", updated.FilesChanged, updated.Additions, updated.Deletions)
	}
	got, err := s.Changes(ctx, r.ID)
	if err != nil || got == nil || len(got.Files) != 24 || got.Files[0].Path != "package.json" || got.Additions != math.MaxInt32 {
		t.Fatalf("Changes = %+v, %v", got, err)
	}
}

// An Executor run that succeeded but whose report the hub does not have
// (refused, or lost on the way) may have changed anything: the guard must
// not read it as a run that changed nothing.
func TestSecfixChangeTruncMissingReportWaitsHuman(t *testing.T) {
	for name, report := range map[string]func(t *testing.T, r Record) *runnerwire.RunChanges{
		"none arrived": func(*testing.T, Record) *runnerwire.RunChanges { return nil },
		"refused, lines past an INTEGER": func(t *testing.T, r Record) *runnerwire.RunChanges {
			if strconv.IntSize != 64 {
				t.Skip("line counts past an INTEGER need a 64-bit int")
			}
			ch := secfixTruncHugeLines(t, r.ID+"0000000000000000")
			return &ch
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRoleFixture(t, true)
			wf := &engine.Workflow{Preset: engine.PresetCustom, Stages: engine.Stages{Tester: true}, MaxGreenTries: 3, MaxTesterRounds: 2}
			exec := f.throughRed(t, f.stagedStart(t, wf, nil))
			verify := f.secfixTruncEnd(t, exec, report(t, exec), head2, runnerwire.RunResult{}, true)
			f.complete(t, verify, stepOutcome{result: green(true)})
			p := f.pipelineOf(t, exec)
			if p.Status != runnerwire.PipelineWaitingHuman || p.Guard == nil || !p.Guard.Violation() {
				t.Fatalf("pipeline = %s (%s) guard %+v", p.Status, p.Reason, p.Guard)
			}
		})
	}
}

// Nor may the small-change review skip let it through.
func TestSecfixChangeTruncMissingReportIsReviewed(t *testing.T) {
	f := newRoleFixture(t, true)
	wf := standardStages()
	wf.ReviewerSkipBelowLines = 50
	exec := f.throughRed(t, f.stagedStart(t, wf, nil))
	verify := f.secfixTruncEnd(t, exec, nil, head2, runnerwire.RunResult{}, true)
	review := f.complete(t, verify, stepOutcome{result: green(true)})
	if review.Kind != runnerwire.JobReview {
		p := f.pipelineOf(t, exec)
		t.Fatalf("an Executor run with no report skipped review: %s (%s)", p.Status, p.Reason)
	}
}
