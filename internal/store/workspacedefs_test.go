package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nodevas/internal/engine"
	"nodevas/internal/identity"
)

func TestWorkspaceStatusesMergeAndStrip(t *testing.T) {
	workspace := t.TempDir()
	projectDir := filepath.Join(workspace, "p1")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	shared := []engine.StatusDefinition{
		{ID: "custom-status-1", Label: "審稿", Color: "#888", Shape: "circle"},
	}
	if err := SaveWorkspaceStatuses(workspace, shared); err != nil {
		t.Fatal(err)
	}

	st := NewStore(projectDir)
	st.SetSharedStatuses(func() []engine.StatusDefinition {
		return LoadWorkspaceStatuses(workspace)
	})
	graph := &engine.Graph{Version: 1, Nodes: []*engine.Node{{ID: "a", Title: "A"}}}
	if _, err := st.SaveGraph(identity.Local, graph, ""); err != nil {
		t.Fatal(err)
	}

	loaded, rev, err := st.LoadGraph()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.UI == nil || len(loaded.UI.CustomStatuses) != 1 ||
		loaded.UI.CustomStatuses[0].ID != "custom-status-1" {
		t.Fatalf("shared status not merged: %+v", loaded.UI)
	}

	// Saving the merged graph must not copy the shared state into the file.
	if _, err := st.SaveGraph(identity.Local, loaded, rev); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(st.GraphPath())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "custom-status-1") {
		t.Fatalf("shared status leaked into graph.yaml:\n%s", data)
	}
}

func TestSetStatusAcceptsWorkspaceStatus(t *testing.T) {
	workspace := t.TempDir()
	projectDir := filepath.Join(workspace, "p1")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := SaveWorkspaceStatuses(workspace, []engine.StatusDefinition{
		{ID: "custom-status-7", Label: "審稿", Color: "#888", Shape: "circle"},
	}); err != nil {
		t.Fatal(err)
	}
	st := NewStore(projectDir)
	st.SetSharedStatuses(func() []engine.StatusDefinition {
		return LoadWorkspaceStatuses(workspace)
	})
	if _, err := st.SaveGraph(identity.Local, &engine.Graph{
		Version: 1, Nodes: []*engine.Node{{ID: "a", Title: "A"}},
	}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetStatus("a", engine.Status("custom-status-7"), "tester", ""); err != nil {
		t.Fatalf("workspace status rejected: %v", err)
	}
}

func TestHoistProjectStatusesLiftsExistingDefinitions(t *testing.T) {
	workspace := t.TempDir()
	write := func(name string, statuses []engine.StatusDefinition) string {
		dir := filepath.Join(workspace, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		data, err := engine.MarshalGraph(&engine.Graph{
			Version: 1,
			Nodes:   []*engine.Node{{ID: "a", Title: "A"}},
			UI:      &engine.UIState{CustomStatuses: statuses},
		})
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "graph.yaml")
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	story := write("story", []engine.StatusDefinition{
		{ID: "custom-status-1", Label: "概念節點", Color: "#8b7cf6", Shape: "circle"},
	})
	// Same id, different meanings: neither is lifted, so each project keeps
	// its own (a shared id would replace the other's at its next save).
	other := write("other", []engine.StatusDefinition{
		{ID: "custom-status-1", Label: "待審", Color: "#111", Shape: "square"},
		{ID: "custom-status-2", Label: "封存", Color: "#222", Shape: "dash"},
	})

	if err := HoistProjectStatuses(workspace, []string{story, other}); err != nil {
		t.Fatal(err)
	}
	shared := LoadWorkspaceStatuses(workspace)
	if len(shared) != 1 || shared[0].Label != "封存" {
		t.Fatalf("shared = %+v, want only 封存", shared)
	}

	// Running it again adds nothing.
	if err := HoistProjectStatuses(workspace, []string{story, other}); err != nil {
		t.Fatal(err)
	}
	if again := LoadWorkspaceStatuses(workspace); len(again) != 1 {
		t.Errorf("second run changed the list: %+v", again)
	}
}

func TestHoistProjectStatusesRejectsNestedProjectSymlink(t *testing.T) {
	workspace := t.TempDir()
	outside := t.TempDir()
	data, err := engine.MarshalGraph(&engine.Graph{
		Version: 1,
		UI: &engine.UIState{CustomStatuses: []engine.StatusDefinition{
			// A complete definition, so the symlink is the only reason left
			// for not lifting it.
			{ID: "custom-status-outside", Label: "outside", Shape: "circle"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "graph.yaml"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	group := filepath.Join(workspace, "group")
	if err := os.MkdirAll(group, 0o755); err != nil {
		t.Fatal(err)
	}
	linkedProject := filepath.Join(group, "linked-project")
	if err := os.Symlink(outside, linkedProject); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	if err := HoistProjectStatuses(workspace, []string{filepath.Join(linkedProject, "graph.yaml")}); err != nil {
		t.Fatal(err)
	}
	if statuses := LoadWorkspaceStatuses(workspace); len(statuses) != 0 {
		t.Fatalf("outside graph was read through nested project symlink: %+v", statuses)
	}
}
