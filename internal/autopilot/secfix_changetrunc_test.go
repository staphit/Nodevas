package autopilot

import (
	"encoding/json"
	"fmt"
	"testing"

	"nodevas/internal/runnerwire"
	"nodevas/internal/runs"
)

// Without a person's review, a PR that changes a sensitive path waits for
// one. The check reads the file list the runner reported, which the runner
// cuts at MaxChangedFiles and again to fit its message: an agent can pad its
// change until package.json or a workflow falls off the list. A list that is
// not whole must hold the merge, whatever it shows.

// secfixTruncChanges is a changes report as a runner sends it over the
// wire: total is its filesTotal, left out when 0 (a runner from before it).
func secfixTruncChanges(t *testing.T, total int, files []runnerwire.FileChange) *runnerwire.RunChanges {
	t.Helper()
	wire := map[string]any{"commit": "abcdef1234", "base": "main", "files": files}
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
	return &ch
}

func secfixTruncPadding(n int) []runnerwire.FileChange {
	files := make([]runnerwire.FileChange, n)
	for i := range files {
		files[i] = runnerwire.FileChange{Path: fmt.Sprintf("!/pad/%05d", i), Status: runnerwire.FileAdded}
	}
	return files
}

func TestSecfixChangeTruncIncompleteListHoldsTheMerge(t *testing.T) {
	for name, report := range map[string]func(t *testing.T) *runnerwire.RunChanges{
		// The runner halved a padded list to fit its message: the sensitive
		// paths that sorted after the padding are gone.
		"halved to fit": func(t *testing.T) *runnerwire.RunChanges {
			return secfixTruncChanges(t, 1702, secfixTruncPadding(851))
		},
		// An older runner cut the list at the cap and said nothing.
		"older runner at the cap": func(t *testing.T) *runnerwire.RunChanges {
			return secfixTruncChanges(t, 0, secfixTruncPadding(runnerwire.MaxChangedFiles))
		},
		// A commit whose files the runner could not list at all.
		"commit, nothing listed": func(t *testing.T) *runnerwire.RunChanges {
			return secfixTruncChanges(t, 0, []runnerwire.FileChange{})
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, newBoard([]string{"goal", "a"}, []string{"a>goal"}))
			v := h.create(agentOnlyMerge())
			a := task(v, "a")
			h.finishWithPR(a.RunID)
			h.runs.mu.Lock()
			if h.runs.changes == nil {
				h.runs.changes = map[string]*runnerwire.RunChanges{}
			}
			h.runs.changes[a.RunID] = report(t)
			h.runs.pipelines[a.PipelineID].Status = runnerwire.PipelineApproved
			h.runs.mu.Unlock()
			h.runs.update(a.RunID, func(r *runs.Record) { r.CIStatus = runnerwire.CISuccess })
			a = task(h.view(v.Run.ID), "a")
			if a.Hold != runnerwire.HoldSensitive || len(h.runs.merges) != 0 {
				t.Fatalf("merged a PR whose file list is not whole: %+v merges=%v", a, h.runs.merges)
			}
		})
	}
}

// A run whose report the hub does not have (refused, or lost on the way)
// may have changed anything. A revise run lists only what it added on top
// of the PR, so when the implement run's report is missing and the revise's
// commit is the PR's head, the implement's own files were never checked.
func TestSecfixChangeTruncMissingReportHoldsTheMerge(t *testing.T) {
	h := newHarness(t, newBoard([]string{"goal", "a"}, []string{"a>goal"}))
	v := h.create(agentOnlyMerge())
	a := task(v, "a")
	h.finishWithPR(a.RunID)
	impl, err := h.runs.Get(h.ctx, a.RunID)
	if err != nil {
		t.Fatal(err)
	}
	revise := h.runs.add(runs.Record{Run: runnerwire.Run{
		Project: impl.Project, NodeID: impl.NodeID, RunnerID: impl.RunnerID, PipelineID: impl.PipelineID,
		Kind: runnerwire.JobRevise, Agent: impl.Agent, Status: runnerwire.RunSucceeded,
	}})
	h.runs.update(revise.ID, func(r *runs.Record) {
		r.StartedAt, r.FinishedAt = h.runs.stampLocked(), h.runs.stampLocked()
		r.Commit, r.Branch, r.PRURL, r.PRState = "fedcba9876", impl.Branch, impl.PRURL, runnerwire.PROpen
		r.PRHeadSHA, r.CIStatus = "fedcba9876", runnerwire.CISuccess
	})
	h.runs.commit(revise.ID, "fedcba9876", "internal/a.go")
	h.runs.mu.Lock()
	h.runs.pipelines[a.PipelineID].Status = runnerwire.PipelineApproved
	h.runs.mu.Unlock()
	a = task(h.view(v.Run.ID), "a")
	if a.Hold != runnerwire.HoldSensitive || len(h.runs.merges) != 0 {
		t.Fatalf("merged with the implement run's files unknown: %+v merges=%v", a, h.runs.merges)
	}
}
