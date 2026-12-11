package main

import (
	"errors"
	"strings"
	"testing"

	"nodevas/internal/copilot"
	"nodevas/internal/engine"
	"nodevas/internal/identity"
	"nodevas/internal/project"
	"nodevas/internal/realtime"
	"nodevas/internal/store"
)

// S7: the board writes that apply a replan's reconciliation go as the
// replan's agent, so the store refuses what that agent could not do itself:
// settling a Review, writing into a human-only node, or a node kept for
// orchestrators from a worker-class run.

// secfixCopilotReviseProject is a person-made project (a staged workflow)
// with goal G: task t1 waits on the Review "review"; the human-only "legal"
// and the orchestrators' "orch" are tasks of the goal too.
func secfixCopilotReviseProject(t *testing.T) (*project.ProjectManager, *store.Store) {
	t.Helper()
	pm, err := project.NewManagerAt(t.TempDir(), realtime.NewHub(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pm.StopWatcher)
	if err := pm.Create("demo", "", "en"); err != nil {
		t.Fatal(err)
	}
	st, err := pm.StoreFor("demo")
	if err != nil {
		t.Fatal(err)
	}
	g, rev, err := st.LoadGraph()
	if err != nil {
		t.Fatal(err)
	}
	if !engine.EffectiveWorkflow(g, "").Staged() {
		t.Fatalf("a new project's workflow is not staged: %+v", g.Workflow)
	}
	g.Nodes = append(g.Nodes,
		&engine.Node{ID: "G", Title: "Ship the login page", Kind: "goal"},
		&engine.Node{ID: "t1", Title: "Write the form", Kind: "task", Tags: []string{"goal:G"}},
		&engine.Node{ID: "review", Title: "Security review by a person", Kind: "gate"},
		&engine.Node{ID: "legal", Title: "Legal sign-off", Kind: "task", WriteAccess: engine.WriteAccessHumanOnly},
		&engine.Node{ID: "orch", Title: "Plan the rollout", Kind: "task", WriteAccess: engine.WriteAccessOrchestrator},
	)
	g.Edges = append(g.Edges,
		&engine.Edge{From: "review", To: "t1"}, &engine.Edge{From: "t1", To: "G"},
		&engine.Edge{From: "legal", To: "G"}, &engine.Edge{From: "orch", To: "G"})
	if _, err := st.SaveGraph(identity.Local, g, rev); err != nil {
		t.Fatal(err)
	}
	return pm, st
}

func secfixCopilotReviseAgent(class identity.AgentClass) identity.Actor {
	return identity.Actor{ID: "u-alice", Name: "copilot revision", Agent: class, RunID: "run-7", RunNodeID: "G"}
}

func secfixCopilotReviseStatus(t *testing.T, st *store.Store, id string) engine.Status {
	t.Helper()
	g, _, err := st.LoadGraph()
	if err != nil {
		t.Fatal(err)
	}
	rs, err := st.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	return engine.ComputeStatuses(g, rs)[id]
}

func TestSecfixCopilotReviseBoardWritesAsTheAgent(t *testing.T) {
	pm, st := secfixCopilotReviseProject(t)
	worker := secfixCopilotReviseAgent(identity.AgentWorker)

	// The goal's tasks carry their type and write_access.
	g, _, err := st.LoadGraph()
	if err != nil {
		t.Fatal(err)
	}
	rs, err := st.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	goal := copilotGoal(g, rs, "G", map[string]bool{})
	types := map[string]copilot.GoalTask{}
	for _, task := range goal.Tasks {
		types[task.ID] = task
	}
	if types["review"].Type.ID != "gate" || types["review"].Type.Completion != engine.CompletionPeople ||
		types["t1"].Type.AgentMode != engine.AgentDispatch || types["legal"].WriteAccess != engine.WriteAccessHumanOnly {
		t.Fatalf("goal tasks = %+v", goal.Tasks)
	}

	// A Review is settled by a person only.
	err = copilotSkipTask(pm, "demo", "review", worker, "skipped in a revision: review no longer needed")
	var denied *store.ErrNodeTypeDenied
	if !errors.As(err, &denied) || denied.Code != store.CodeNodeTypePeopleOnly {
		t.Fatalf("skip of the Review: err = %v, want %s", err, store.CodeNodeTypePeopleOnly)
	}
	if status := secfixCopilotReviseStatus(t, st, "review"); engine.Settled(status, nil) {
		t.Fatalf("the Review is %s after the refused skip", status)
	}

	// A human-only node takes no agent text, and neither does one kept for
	// orchestrators from a worker-class run; an orchestrator's run may.
	var refused *store.ErrNodeWriteDenied
	if _, err := copilotNoteTask(pm, "demo", "legal", worker, "Changed by a revision: INJECTED by repo"); !errors.As(err, &refused) {
		t.Fatalf("note on the human-only node: err = %v", err)
	}
	if content, _, _ := st.LoadNodeContent("legal"); strings.Contains(content, "INJECTED") {
		t.Fatalf("the human-only node took the agent's text:\n%s", content)
	}
	if err := copilotSkipTask(pm, "demo", "legal", worker, "skipped"); !errors.As(err, &refused) {
		t.Fatalf("skip of the human-only node: err = %v", err)
	}
	if err := copilotSkipTask(pm, "demo", "orch", worker, "skipped"); !errors.As(err, &refused) {
		t.Fatalf("worker skip of the orchestrators' node: err = %v", err)
	}
	if err := copilotSkipTask(pm, "demo", "orch", secfixCopilotReviseAgent(identity.AgentOrchestrator), "skipped"); err != nil {
		t.Fatalf("orchestrator skip of the orchestrators' node: %v", err)
	}

	// A plain task is still skipped and changed, on a staged project too.
	if err := copilotSkipTask(pm, "demo", "t1", worker, "skipped in a revision: dropped"); err != nil {
		t.Fatalf("skip of a task: %v", err)
	}
	if status := secfixCopilotReviseStatus(t, st, "t1"); status != engine.StatusSkipped {
		t.Fatalf("t1 is %s", status)
	}
	changed, err := copilotNoteTask(pm, "demo", "t1", worker, "Changed by a revision: also SSO")
	if err != nil || !changed {
		t.Fatalf("note on a task: changed %v, err %v", changed, err)
	}
	if content, _, _ := st.LoadNodeContent("t1"); !strings.Contains(content, "also SSO") {
		t.Fatalf("t1 content:\n%s", content)
	}
}
