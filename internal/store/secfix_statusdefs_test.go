package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nodevas/internal/engine"
	"nodevas/internal/identity"
)

// secfixStatusDefsPlanted is the attack: a project editor names a lifecycle
// state after the built-in "ready" status and marks it settled, so every
// untouched node in the workspace would count as finished.
var secfixStatusDefsPlanted = engine.StatusDefinition{
	ID: "ready", Label: "Queued", Color: "#888888", Shape: "circle", Settled: true,
}

// secfixStatusDefsWriteGraph writes graph.yaml for one project of workspace
// and returns its path.
func secfixStatusDefsWriteGraph(t *testing.T, workspace, name string, g *engine.Graph) string {
	t.Helper()
	dir := filepath.Join(workspace, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := engine.MarshalGraph(g)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "graph.yaml")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func secfixStatusDefsGraph(statuses ...engine.StatusDefinition) *engine.Graph {
	return &engine.Graph{
		Version: 1,
		Nodes:   []*engine.Node{{ID: "a", Title: "A"}},
		UI:      &engine.UIState{CustomStatuses: statuses},
	}
}

func secfixStatusDefsIDs(statuses []engine.StatusDefinition) string {
	ids := make([]string, 0, len(statuses))
	for _, definition := range statuses {
		ids = append(ids, definition.ID)
	}
	return strings.Join(ids, ",")
}

func TestSecfixStatusDefsStorageRejectsUnsafeCustomStatuses(t *testing.T) {
	valid := engine.StatusDefinition{ID: "custom-status-1", Label: "Review", Color: "#888", Shape: "circle"}
	tooMany := make([]engine.StatusDefinition, 0, maxGraphCustomStatuses+1)
	for i := 0; i <= maxGraphCustomStatuses; i++ {
		tooMany = append(tooMany, engine.StatusDefinition{
			ID: fmt.Sprintf("custom-status-%d", i), Label: fmt.Sprintf("State %d", i), Shape: "circle",
		})
	}
	cases := map[string][]engine.StatusDefinition{
		"built-in ready":         {secfixStatusDefsPlanted},
		"built-in in_progress":   {{ID: "in_progress", Label: "Busy", Shape: "circle", Settled: true}},
		"built-in done":          {{ID: "done", Label: "Finished", Shape: "circle"}},
		"no custom prefix":       {{ID: "review", Label: "Review", Shape: "circle"}},
		"bare prefix":            {{ID: "custom-status-", Label: "Review", Shape: "circle"}},
		"not a node id":          {{ID: "custom-status-a/../b", Label: "Review", Shape: "circle"}},
		"empty label":            {{ID: "custom-status-1", Label: "  ", Shape: "circle"}},
		"label over 128 bytes":   {{ID: "custom-status-1", Label: strings.Repeat("審", 43), Shape: "circle"}},
		"unsupported shape":      {{ID: "custom-status-1", Label: "Review", Shape: "hexagon"}},
		"missing shape":          {{ID: "custom-status-1", Label: "Review"}},
		"duplicate id":           {valid, {ID: "custom-status-1", Label: "Other", Shape: "square"}},
		"too many":               tooMany,
		"valid then built-in id": {valid, secfixStatusDefsPlanted},
	}
	for name, statuses := range cases {
		t.Run(name, func(t *testing.T) {
			if err := ValidateGraphForStorage(secfixStatusDefsGraph(statuses...)); err == nil {
				t.Fatalf("ValidateGraphForStorage accepted %d definitions: %.80s",
					len(statuses), secfixStatusDefsIDs(statuses))
			}
		})
	}

	t.Run("valid", func(t *testing.T) {
		if err := ValidateGraphForStorage(secfixStatusDefsGraph(
			valid,
			engine.StatusDefinition{ID: "custom-status-2", Label: "Shipped", Shape: "dash", Settled: true},
		)); err != nil {
			t.Fatalf("a valid vocabulary was refused: %v", err)
		}
	})
}

// The administrator's path (PUT /workspaces/statuses) keeps its rules now
// that it shares the check with the graph.
func TestSecfixStatusDefsWorkspaceVocabularyKeepsItsRules(t *testing.T) {
	valid := engine.StatusDefinition{ID: "custom-status-1", Label: "Review", Color: "#888", Shape: "circle"}
	if err := ValidateWorkspaceStatuses([]engine.StatusDefinition{valid}); err != nil {
		t.Fatalf("a valid vocabulary was refused: %v", err)
	}
	for name, statuses := range map[string][]engine.StatusDefinition{
		"built-in id":    {secfixStatusDefsPlanted},
		"duplicate id":   {valid, {ID: "custom-status-1", Label: "Other", Shape: "square"}},
		"duplicate name": {valid, {ID: "custom-status-2", Label: " review ", Shape: "square"}},
		"too many":       make([]engine.StatusDefinition, MaxWorkspaceStatuses+1),
	} {
		if err := ValidateWorkspaceStatuses(statuses); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The write the attack goes through: SaveGraph (PUT /api/graph's
// SaveGraphSynced) must refuse the planted definition and leave the file alone.
func TestSecfixStatusDefsSaveGraphRefusesBuiltinStatusDefinition(t *testing.T) {
	workspace := t.TempDir()
	path := secfixStatusDefsWriteGraph(t, workspace, "alpha", secfixStatusDefsGraph())
	st := NewStore(filepath.Dir(path))
	g, rev, err := st.LoadGraph()
	if err != nil {
		t.Fatal(err)
	}
	g.UI = &engine.UIState{CustomStatuses: []engine.StatusDefinition{secfixStatusDefsPlanted}}
	if _, err := st.SaveGraph(identity.Local, g, rev); err == nil {
		t.Fatal("SaveGraph stored a definition that redefines the built-in ready status")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "Queued") {
		t.Fatalf("the planted definition reached graph.yaml:\n%s", data)
	}
}

// A definition already in a project file (written before this check existed,
// or by hand) is never lifted into the workspace vocabulary, and so never
// reaches the other projects. Before the fix, an agent could claim a task in
// another project whose prerequisite was not done.
func TestSecfixStatusDefsHoistSkipsUnsafeDefinitions(t *testing.T) {
	workspace := t.TempDir()
	alpha := secfixStatusDefsWriteGraph(t, workspace, "alpha", secfixStatusDefsGraph(
		secfixStatusDefsPlanted,
		engine.StatusDefinition{ID: "in_progress", Label: "Busy", Shape: "circle", Settled: true},
		engine.StatusDefinition{ID: "custom-status-bad-shape", Label: "Odd", Shape: "hexagon"},
		engine.StatusDefinition{ID: "custom-status-long", Label: strings.Repeat("x", 129), Shape: "circle"},
		engine.StatusDefinition{ID: "custom-status-ok", Label: "Reviewed", Color: "#888", Shape: "square"},
	))
	payments := secfixStatusDefsWriteGraph(t, workspace, "payments", &engine.Graph{
		Version: 1,
		Nodes: []*engine.Node{
			{ID: "design", Title: "Design"},
			{ID: "build", Title: "Build", Requires: "design"},
		},
		Edges: []*engine.Edge{{From: "design", To: "build"}},
	})

	if err := HoistProjectStatuses(workspace, []string{alpha, payments}); err != nil {
		t.Fatal(err)
	}
	if got := secfixStatusDefsIDs(LoadWorkspaceStatuses(workspace)); got != "custom-status-ok" {
		t.Fatalf("shared vocabulary = %q, want only custom-status-ok", got)
	}

	st := NewStore(filepath.Dir(payments))
	st.SetSharedStatuses(func() []engine.StatusDefinition { return LoadWorkspaceStatuses(workspace) })
	_, err := st.ClaimNode(identity.Local, "build", "agent", 0, "")
	var refused *ErrNotClaimable
	if !errors.As(err, &refused) {
		t.Fatalf("claiming build before design is done: err = %v, want ErrNotClaimable", err)
	}
}

// A workflow.json that already holds a planted definition is cleaned as it is
// read, so every project stops seeing it at once, without waiting for an
// administrator to rewrite the list.
func TestSecfixStatusDefsLoaderDropsUnsafeSharedDefinitions(t *testing.T) {
	workspace := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspace, DataDir), 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(workflowFile{CustomStatuses: []engine.StatusDefinition{
		secfixStatusDefsPlanted,
		{ID: "custom-status-1", Label: "Review", Color: "#888", Shape: "circle"},
		{ID: "custom-status-1", Label: "Duplicate id", Shape: "circle"},
		{ID: "custom-status-2", Label: " review ", Shape: "circle"},
		{ID: "custom-status-3", Label: "Odd", Shape: "hexagon"},
		{ID: "custom-status-4", Label: "Shipped", Shape: "dash", Settled: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(WorkspaceWorkflowPath(workspace), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := secfixStatusDefsIDs(LoadWorkspaceStatuses(workspace)); got != "custom-status-1,custom-status-4" {
		t.Fatalf("loaded vocabulary = %q, want custom-status-1,custom-status-4", got)
	}

	projectDir := filepath.Join(workspace, "payments")
	secfixStatusDefsWriteGraph(t, workspace, "payments", &engine.Graph{
		Version: 1,
		Nodes: []*engine.Node{
			{ID: "design", Title: "Design"},
			{ID: "build", Title: "Build", Requires: "design"},
		},
		Edges: []*engine.Edge{{From: "design", To: "build"}},
	})
	st := NewStore(projectDir)
	st.SetSharedStatuses(func() []engine.StatusDefinition { return LoadWorkspaceStatuses(workspace) })
	_, err = st.ClaimNode(identity.Local, "build", "agent", 0, "")
	var refused *ErrNotClaimable
	if !errors.As(err, &refused) {
		t.Fatalf("claiming build before design is done: err = %v, want ErrNotClaimable", err)
	}
}

// A project file that already holds a planted definition still opens: the
// definition is dropped as the file is read, rather than locking every member
// out of the project until somebody edits graph.yaml by hand.
func TestSecfixStatusDefsPlantedProjectFileStillOpens(t *testing.T) {
	workspace := t.TempDir()
	path := secfixStatusDefsWriteGraph(t, workspace, "alpha", &engine.Graph{
		Version: 1,
		Nodes: []*engine.Node{
			{ID: "design", Title: "Design"},
			{ID: "build", Title: "Build", Requires: "design"},
		},
		Edges: []*engine.Edge{{From: "design", To: "build"}},
		UI: &engine.UIState{CustomStatuses: []engine.StatusDefinition{
			secfixStatusDefsPlanted,
			{ID: "custom-status-1", Label: "Review", Color: "#888", Shape: "circle"},
		}},
	})
	st := NewStore(filepath.Dir(path))
	g, rev, err := st.LoadGraph()
	if err != nil {
		t.Fatalf("a project holding a planted definition no longer opens: %v", err)
	}
	if got := secfixStatusDefsIDs(g.UI.CustomStatuses); got != "custom-status-1" {
		t.Fatalf("loaded states = %q, want custom-status-1", got)
	}
	// The next write leaves the planted definition out of the file.
	if _, err := st.SaveGraph(identity.Local, g, rev); err != nil {
		t.Fatalf("saving the loaded graph: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "Queued") {
		t.Fatalf("the planted definition survived a save:\n%s", data)
	}
	_, err = st.ClaimNode(identity.Local, "build", "agent", 0, "")
	var refused *ErrNotClaimable
	if !errors.As(err, &refused) {
		t.Fatalf("claiming build before design is done: err = %v, want ErrNotClaimable", err)
	}
}

// Two projects that each named a state "Review" under different ids end up,
// after the hoist, with the second keeping its own copy next to the shared
// one. That merged graph is what the editor saves back, so it has to stay
// saveable: names are not required to be unique inside one graph.
func TestSecfixStatusDefsMergedGraphWithSameNameStaysSaveable(t *testing.T) {
	workspace := t.TempDir()
	first := secfixStatusDefsWriteGraph(t, workspace, "first", secfixStatusDefsGraph(
		engine.StatusDefinition{ID: "custom-status-1", Label: "Review", Color: "#888", Shape: "circle"},
	))
	second := secfixStatusDefsWriteGraph(t, workspace, "second", secfixStatusDefsGraph(
		engine.StatusDefinition{ID: "custom-status-2", Label: "review", Color: "#888", Shape: "square"},
	))
	if err := HoistProjectStatuses(workspace, []string{first, second}); err != nil {
		t.Fatal(err)
	}
	st := NewStore(filepath.Dir(second))
	st.SetSharedStatuses(func() []engine.StatusDefinition { return LoadWorkspaceStatuses(workspace) })
	g, rev, err := st.LoadGraph()
	if err != nil {
		t.Fatal(err)
	}
	if got := secfixStatusDefsIDs(g.UI.CustomStatuses); got != "custom-status-2,custom-status-1" {
		t.Fatalf("merged states = %q", got)
	}
	if _, err := st.SaveGraph(identity.Local, g, rev); err != nil {
		t.Fatalf("the merged graph can no longer be saved: %v", err)
	}
}

// secfixStatusDefsGatedProject writes a project in which deploy requires
// security, opens its store on the workspace vocabulary, and puts security in
// the given lifecycle state. own are the states the project defines itself.
func secfixStatusDefsGatedProject(
	t *testing.T, workspace, name string, state engine.Status, own ...engine.StatusDefinition,
) (*Store, string) {
	t.Helper()
	path := secfixStatusDefsWriteGraph(t, workspace, name, &engine.Graph{
		Version: 1,
		Nodes: []*engine.Node{
			{ID: "security", Title: "Security review"},
			{ID: "deploy", Title: "Deploy", Requires: "security"},
		},
		Edges: []*engine.Edge{{From: "security", To: "deploy"}},
		UI:    &engine.UIState{CustomStatuses: own},
	})
	st := NewStore(filepath.Dir(path))
	st.SetSharedStatuses(func() []engine.StatusDefinition { return LoadWorkspaceStatuses(workspace) })
	if _, err := st.SetStatus("security", state, "tester", ""); err != nil {
		t.Fatalf("putting security in %s: %v", state, err)
	}
	return st, path
}

// secfixStatusDefsSaveAsIs is any later write to a project: the editor
// sending back the graph it was given.
func secfixStatusDefsSaveAsIs(t *testing.T, st *Store) {
	t.Helper()
	g, rev, err := st.LoadGraph()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveGraph(identity.Local, g.Clone(), rev); err != nil {
		t.Fatalf("saving the project again: %v", err)
	}
}

func secfixStatusDefsAssertNotClaimable(t *testing.T, st *Store, nodeID, why string) {
	t.Helper()
	_, err := st.ClaimNode(identity.Local, nodeID, "agent", 0, "")
	var refused *ErrNotClaimable
	if !errors.As(err, &refused) {
		t.Fatalf("%s: claiming %s: err = %v, want ErrNotClaimable", why, nodeID, err)
	}
}

// The attack once built-in ids were refused: a member who can write project
// alpha defines a valid state under the id project beta already uses for its
// own state, and waits for the hoist. beta kept that state to itself because
// its name clashes with a shared one. Before the fix the hoist lifted alpha's
// definition, beta's next save then dropped beta's own as a copy of the
// shared one, and from then on beta's nodes in that state meant whatever
// alpha said: settled, so deploy could be claimed before security was reviewed.
func TestSecfixStatusDefsHoistKeepsAnotherProjectsOwnState(t *testing.T) {
	for _, settled := range []bool{true, false} {
		t.Run(fmt.Sprintf("planted settled=%v", settled), func(t *testing.T) {
			workspace := t.TempDir()
			if err := SaveWorkspaceStatuses(workspace, []engine.StatusDefinition{
				{ID: "custom-status-1", Label: "Review", Color: "#888", Shape: "circle"},
			}); err != nil {
				t.Fatal(err)
			}
			betaOwn := engine.StatusDefinition{ID: "custom-status-2", Label: "review", Color: "#111", Shape: "square"}
			beta, betaPath := secfixStatusDefsGatedProject(t, workspace, "beta", "custom-status-2", betaOwn)
			secfixStatusDefsAssertNotClaimable(t, beta, "deploy", "before the plant")

			alphaPath := secfixStatusDefsWriteGraph(t, workspace, "alpha", secfixStatusDefsGraph())
			alpha := NewStore(filepath.Dir(alphaPath))
			g, rev, err := alpha.LoadGraph()
			if err != nil {
				t.Fatal(err)
			}
			g = g.Clone()
			g.UI = &engine.UIState{CustomStatuses: []engine.StatusDefinition{
				{ID: "custom-status-2", Label: "Anything", Color: "#222", Shape: "circle", Settled: settled},
			}}
			if _, err := alpha.SaveGraph(identity.Local, g, rev); err != nil {
				t.Fatalf("a valid state in alpha's own graph was refused: %v", err)
			}

			if err := HoistProjectStatuses(workspace, []string{alphaPath, betaPath}); err != nil {
				t.Fatal(err)
			}
			secfixStatusDefsSaveAsIs(t, beta)

			secfixStatusDefsAssertNotClaimable(t, beta, "deploy", "after the hoist and beta's next save")
			loaded, _, err := beta.LoadGraph()
			if err != nil {
				t.Fatal(err)
			}
			for _, definition := range loaded.UI.CustomStatuses {
				if definition.ID == betaOwn.ID && definition != betaOwn {
					t.Fatalf("beta's own %s now means %+v, want %+v", betaOwn.ID, definition, betaOwn)
				}
			}
			if got := secfixStatusDefsIDs(LoadWorkspaceStatuses(workspace)); got != "custom-status-1" {
				t.Fatalf("shared vocabulary = %q, want custom-status-1 only: an id two projects use differently stays theirs", got)
			}
		})
	}
}

// The same attack against a state nobody defines any more: a node keeps its
// custom state after the definition is deleted (history is never rewritten),
// and such a state blocks. A settled definition lifted from another project
// would settle it. A settled state therefore stays in its own project.
func TestSecfixStatusDefsHoistLeavesSettledStatesInTheirProject(t *testing.T) {
	workspace := t.TempDir()
	beta, betaPath := secfixStatusDefsGatedProject(t, workspace, "beta", "custom-status-3",
		engine.StatusDefinition{ID: "custom-status-3", Label: "Checked", Color: "#111", Shape: "circle"})
	g, rev, err := beta.LoadGraph()
	if err != nil {
		t.Fatal(err)
	}
	g = g.Clone()
	g.UI.CustomStatuses = nil
	if _, err := beta.SaveGraph(identity.Local, g, rev); err != nil {
		t.Fatalf("deleting beta's state: %v", err)
	}
	secfixStatusDefsAssertNotClaimable(t, beta, "deploy", "before the plant")

	settled := engine.StatusDefinition{ID: "custom-status-3", Label: "Anything", Color: "#222", Shape: "circle", Settled: true}
	alphaPath := secfixStatusDefsWriteGraph(t, workspace, "alpha", secfixStatusDefsGraph(settled))
	if err := HoistProjectStatuses(workspace, []string{alphaPath, betaPath}); err != nil {
		t.Fatal(err)
	}
	secfixStatusDefsAssertNotClaimable(t, beta, "deploy", "after the hoist")
	if got := secfixStatusDefsIDs(LoadWorkspaceStatuses(workspace)); got != "" {
		t.Fatalf("shared vocabulary = %q, want a settled state left in its project", got)
	}

	// alpha still has its state: it is only not shared.
	alpha := NewStore(filepath.Dir(alphaPath))
	alpha.SetSharedStatuses(func() []engine.StatusDefinition { return LoadWorkspaceStatuses(workspace) })
	loaded, _, err := alpha.LoadGraph()
	if err != nil {
		t.Fatal(err)
	}
	if got := secfixStatusDefsIDs(loaded.UI.CustomStatuses); got != "custom-status-3" {
		t.Fatalf("alpha's states = %q, want its own settled state kept", got)
	}
}
