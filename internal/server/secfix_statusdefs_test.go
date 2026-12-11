package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nodevas/internal/engine"
)

// The workspace vocabulary is the administrator's to write, and a status id
// outside "custom-status-…" is refused there. A member who can write one
// project must not get the same definition in through that project's own
// graph, where the hoist would lift it into every project of the workspace.
func TestSecfixStatusDefsMemberCannotPlantBuiltinStatusDefinition(t *testing.T) {
	f := newMembersFixture(t)

	planted := engine.StatusDefinition{ID: "ready", Label: "Queued", Shape: "circle", Settled: true}
	response := secfixStatusDefsAddToMain(t, f, planted)
	if response.Code != http.StatusUnprocessableEntity {
		t.Fatalf("dan planting a built-in status definition: %d %s, want 422", response.Code, response.Body)
	}

	// A definition already sitting in a project file (planted before this
	// check, or by hand) is not lifted into the shared vocabulary either.
	mainRoot := f.server.pm.Store().Root()
	data, err := os.ReadFile(filepath.Join(mainRoot, "graph.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	g, err := engine.ParseGraph(data)
	if err != nil {
		t.Fatal(err)
	}
	g.UI = &engine.UIState{CustomStatuses: []engine.StatusDefinition{planted}}
	if data, err = engine.MarshalGraph(g); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mainRoot, "graph.yaml"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	response = f.do(t, &f.dan, http.MethodGet, "/api/workspaces/statuses", "", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("reading the vocabulary: %d %s", response.Code, response.Body)
	}
	if strings.Contains(response.Body.String(), `"ready"`) {
		t.Fatalf("the planted definition reached the workspace vocabulary: %s", response.Body)
	}
}

// secfixStatusDefsAddToMain has dan, a member with no admin role, add one
// lifecycle state to the open project main through PUT /api/graph.
func secfixStatusDefsAddToMain(t *testing.T, f *membersFixture, definition engine.StatusDefinition) *httptest.ResponseRecorder {
	t.Helper()
	response := f.do(t, &f.dan, http.MethodGet, "/api/graph?project=main", "", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("dan reading main: %d %s", response.Code, response.Body)
	}
	var current struct {
		Graph *engine.Graph `json:"graph"`
		Rev   string        `json:"rev"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &current); err != nil {
		t.Fatal(err)
	}
	if current.Graph.UI == nil {
		current.Graph.UI = &engine.UIState{}
	}
	current.Graph.UI.CustomStatuses = append(current.Graph.UI.CustomStatuses, definition)
	body, err := json.Marshal(map[string]any{"graph": current.Graph, "baseRev": current.Rev})
	if err != nil {
		t.Fatal(err)
	}
	return f.do(t, &f.dan, http.MethodPut, "/api/graph?project=main", string(body), nil)
}

// A valid settled state is dan's to define in a project he can write, but not
// to share: the hoist would hand it to every project, restricted ones
// included, and any of their nodes left in that id without a definition of
// its own would count as finished.
func TestSecfixStatusDefsMemberCannotShareASettledState(t *testing.T) {
	f := newMembersFixture(t)
	settled := engine.StatusDefinition{ID: "custom-status-9", Label: "Approved", Shape: "circle", Settled: true}
	if response := secfixStatusDefsAddToMain(t, f, settled); response.Code != http.StatusOK {
		t.Fatalf("dan adding a state to main: %d %s, want 200", response.Code, response.Body)
	}
	response := f.do(t, &f.dan, http.MethodGet, "/api/workspaces/statuses", "", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("reading the vocabulary: %d %s", response.Code, response.Body)
	}
	if strings.Contains(response.Body.String(), settled.ID) {
		t.Fatalf("dan's settled state reached the workspace vocabulary: %s", response.Body)
	}
}
