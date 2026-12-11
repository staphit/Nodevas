// Workspace-wide workflow definitions.
//
// Custom lifecycle states are a vocabulary, not project data: retyping "審稿"
// in every project is busywork and leaves each project with a slightly
// different palette. They live once per workspace, in
// <workspace>/.vised/workflow.json, and every project in that workspace reads
// them.
//
// A project's graph.yaml keeps only its own definitions. The shared ones are
// merged into the graph as it is loaded and stripped again as it is written,
// so sharing never rewrites a project file and removing a shared definition
// does not leave copies behind.

package store

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"

	"nodevas/internal/engine"
	"nodevas/internal/locale"
)

// WorkflowFileName is the shared definition file inside the workspace's
// .vised directory.
const WorkflowFileName = "workflow.json"

// MaxWorkspaceStatuses bounds the shared vocabulary; it is a palette, not a
// database.
const MaxWorkspaceStatuses = 200

// maxGraphCustomStatuses bounds the states one graph may hold: its own plus
// the whole shared vocabulary, which is merged in as the graph is loaded and
// so comes back in every save the editor sends.
const maxGraphCustomStatuses = 2 * MaxWorkspaceStatuses

type workflowFile struct {
	CustomStatuses []engine.StatusDefinition `json:"customStatuses"`
}

// statusShapes are the marks a lifecycle state can be drawn with: the ones
// the editor offers (web/src/domain/graph/workflow.ts).
var statusShapes = map[string]bool{
	"circle": true, "square": true, "diamond": true, "triangle": true, "dash": true,
}

// CheckStatusDefinition reports why one lifecycle-state definition cannot be
// stored, or nil.
//
// The rule is the same in the workspace vocabulary and in a project's own
// graph, because HoistProjectStatuses lifts a project's states into the
// vocabulary every project reads. Above all the id: a definition named after
// a built-in status such as "ready" would change what that status means for
// every node that reads it.
func CheckStatusDefinition(definition engine.StatusDefinition) error {
	if !engine.IsCustomStatusID(definition.ID) || !engine.ValidNodeID(definition.ID) {
		return locale.Errorf("invalid status id: %q", "狀態代號無效：%q", definition.ID)
	}
	label := strings.TrimSpace(definition.Label)
	if label == "" || len(label) > 128 {
		return locale.Errorf("status “%s” has an empty or too long name", "狀態「%s」的名稱空白或過長", definition.ID)
	}
	if !statusShapes[definition.Shape] {
		return locale.Errorf("unsupported shape: %q", "不支援的圖形：%q", definition.Shape)
	}
	return nil
}

// ValidateWorkspaceStatuses checks a whole replacement of the workspace
// vocabulary: every definition, and no id or name used twice.
func ValidateWorkspaceStatuses(statuses []engine.StatusDefinition) error {
	if len(statuses) > MaxWorkspaceStatuses {
		return locale.Errorf("too many shared statuses (at most %d)", "共用狀態過多（上限 %d）", MaxWorkspaceStatuses)
	}
	seenID := map[string]bool{}
	seenLabel := map[string]bool{}
	for _, definition := range statuses {
		if err := CheckStatusDefinition(definition); err != nil {
			return err
		}
		if seenID[definition.ID] {
			return locale.Errorf("duplicate status id: %q", "重複的狀態代號：%q", definition.ID)
		}
		label := strings.TrimSpace(definition.Label)
		lowered := strings.ToLower(label)
		if seenLabel[lowered] {
			return locale.Errorf("duplicate status name: %q", "重複的狀態名稱：%q", label)
		}
		seenID[definition.ID] = true
		seenLabel[lowered] = true
	}
	return nil
}

// usableWorkspaceStatuses keeps what ValidateWorkspaceStatuses would accept,
// dropping the rest one definition at a time rather than the whole list. A
// file edited by hand, or written before every path checked it, must not
// keep a state such as {id: ready, settled: true} in force for every project
// until an administrator happens to rewrite the list.
func usableWorkspaceStatuses(statuses []engine.StatusDefinition) []engine.StatusDefinition {
	kept := make([]engine.StatusDefinition, 0, min(len(statuses), MaxWorkspaceStatuses))
	ids := make(map[string]bool, len(statuses))
	labels := make(map[string]bool, len(statuses))
	for _, definition := range statuses {
		if len(kept) >= MaxWorkspaceStatuses {
			break
		}
		label := strings.ToLower(strings.TrimSpace(definition.Label))
		if CheckStatusDefinition(definition) != nil || ids[definition.ID] || labels[label] {
			continue
		}
		ids[definition.ID] = true
		labels[label] = true
		kept = append(kept, definition)
	}
	return kept
}

// dropUnusableStatusDefinitions removes from a graph just read from disk the
// lifecycle states ValidateGraphForStorage would refuse, and returns their
// ids. Such a state was planted before that check existed, or typed into the
// file by hand; refusing the whole file instead would lock every member out
// of the project until somebody with access to the disk fixed it. The next
// save writes the file without them.
func dropUnusableStatusDefinitions(g *engine.Graph) []string {
	if g == nil || g.UI == nil || len(g.UI.CustomStatuses) == 0 {
		return nil
	}
	var dropped []string
	kept := make([]engine.StatusDefinition, 0, len(g.UI.CustomStatuses))
	ids := make(map[string]bool, len(g.UI.CustomStatuses))
	for _, definition := range g.UI.CustomStatuses {
		if len(kept) >= maxGraphCustomStatuses ||
			CheckStatusDefinition(definition) != nil || ids[definition.ID] {
			dropped = append(dropped, definition.ID)
			continue
		}
		ids[definition.ID] = true
		kept = append(kept, definition)
	}
	if len(dropped) > 0 {
		g.UI.CustomStatuses = kept
	}
	return dropped
}

func WorkspaceWorkflowPath(workspace string) string {
	return filepath.Join(workspace, DataDir, WorkflowFileName)
}

// LoadWorkspaceStatuses reads the shared lifecycle states. A missing or
// unreadable file is an empty vocabulary, never an error the editor has to
// show: the projects still open, they just have no shared states.
func LoadWorkspaceStatuses(workspace string) []engine.StatusDefinition {
	if workspace == "" {
		return nil
	}
	data, err := ReadProjectFile(workspace, WorkspaceWorkflowPath(workspace))
	if err != nil {
		return nil
	}
	var file workflowFile
	if err := json.Unmarshal(data, &file); err != nil {
		return nil
	}
	return usableWorkspaceStatuses(file.CustomStatuses)
}

var workspaceWorkflowMu sync.Mutex

// SaveWorkspaceStatuses replaces the shared lifecycle states.
func SaveWorkspaceStatuses(workspace string, statuses []engine.StatusDefinition) error {
	workspaceWorkflowMu.Lock()
	defer workspaceWorkflowMu.Unlock()
	path := WorkspaceWorkflowPath(workspace)
	data, err := json.MarshalIndent(workflowFile{CustomStatuses: statuses}, "", "  ")
	if err != nil {
		return err
	}
	return WriteProjectFileAtomic(workspace, path, append(data, '\n'))
}

// mergeSharedStatuses adds the workspace vocabulary to an in-memory graph.
// A project that defines the same id keeps its own definition, so a local
// override is never overwritten by the shared one.
func mergeSharedStatuses(g *engine.Graph, shared []engine.StatusDefinition) {
	if g == nil || len(shared) == 0 {
		return
	}
	if g.UI == nil {
		g.UI = &engine.UIState{}
	}
	own := make(map[string]bool, len(g.UI.CustomStatuses))
	for _, definition := range g.UI.CustomStatuses {
		own[definition.ID] = true
	}
	for _, definition := range shared {
		if !own[definition.ID] {
			g.UI.CustomStatuses = append(g.UI.CustomStatuses, definition)
		}
	}
}

// withoutSharedStatuses returns the graph as it should be written to disk:
// shared definitions removed, everything else untouched. The graph itself is
// not modified, because the caller keeps using the merged copy.
func withoutSharedStatuses(
	g *engine.Graph,
	shared []engine.StatusDefinition,
) *engine.Graph {
	if g == nil || g.UI == nil || len(shared) == 0 || len(g.UI.CustomStatuses) == 0 {
		return g
	}
	sharedIDs := make(map[string]bool, len(shared))
	for _, definition := range shared {
		sharedIDs[definition.ID] = true
	}
	kept := make([]engine.StatusDefinition, 0, len(g.UI.CustomStatuses))
	for _, definition := range g.UI.CustomStatuses {
		if !sharedIDs[definition.ID] {
			kept = append(kept, definition)
		}
	}
	if len(kept) == len(g.UI.CustomStatuses) {
		return g
	}
	// Copy only what changes: the graph and its UI block, never the maps and
	// slices inside, which the caller is still reading.
	graphCopy := *g
	uiCopy := *g.UI
	uiCopy.CustomStatuses = kept
	graphCopy.UI = &uiCopy
	return &graphCopy
}

// SetSharedStatuses installs the workspace vocabulary provider. It is called
// once per Store, by whoever knows which workspace the project belongs to.
func (s *Store) SetSharedStatuses(provider func() []engine.StatusDefinition) {
	s.sharedMu.Lock()
	defer s.sharedMu.Unlock()
	s.sharedStatuses = provider
}

func (s *Store) sharedStatusDefinitions() []engine.StatusDefinition {
	s.sharedMu.Lock()
	provider := s.sharedStatuses
	s.sharedMu.Unlock()
	if provider == nil {
		return nil
	}
	return provider()
}

// marshalGraph encodes a graph for graph.yaml, leaving the workspace's shared
// definitions out of the file.
func (s *Store) marshalGraph(g *engine.Graph) ([]byte, error) {
	return engine.MarshalGraph(withoutSharedStatuses(g, s.sharedStatusDefinitions()))
}

// HoistProjectStatuses lifts each project's own lifecycle states into the
// workspace vocabulary, so a workspace opened for the first time after this
// became shared already has the states people defined project by project.
//
// It only ever adds. A definition whose id or label already exists in the
// shared list is left where it is, and so is an id that two projects define
// differently: neither meaning is the workspace's. That second rule is what
// keeps a project's own state its own. Once an id is shared, the project's
// next save drops its definition under that id as a copy of the shared one
// (withoutSharedStatuses), so lifting another project's definition of it would
// change what that project's nodes in the state mean.
//
// Any member who can write one project writes its graph.yaml, and that is all
// a lift reads. So nothing is lifted that could open a gate somewhere else:
// not a definition the administrator could not have saved
// (CheckStatusDefinition), where one {id: ready, settled: true} would open
// every gate in every project, and not a settled state, which would settle the
// nodes of any project still left in that id without a definition of its own
// (a deleted state keeps its nodes, since history is never rewritten). A
// settled state stays in the project that defined it, where it still counts;
// the administrator can add it to the shared list.
func HoistProjectStatuses(workspace string, graphPaths []string) error {
	if workspace == "" || len(graphPaths) == 0 {
		return nil
	}
	// Every project's own states first, so an id that two of them define
	// differently is known before either is lifted. Definitions that are
	// never lifted count too: a project's settled state is still its meaning.
	var perProject [][]engine.StatusDefinition
	firstSeen := map[string]engine.StatusDefinition{}
	contested := map[string]bool{}
	for _, path := range graphPaths {
		data, err := ReadProjectFile(workspace, path)
		if err != nil {
			continue
		}
		g, err := engine.ParseGraph(data)
		if err != nil || g.UI == nil {
			continue
		}
		perProject = append(perProject, g.UI.CustomStatuses)
		for _, definition := range g.UI.CustomStatuses {
			if seen, ok := firstSeen[definition.ID]; !ok {
				firstSeen[definition.ID] = definition
			} else if seen != definition {
				contested[definition.ID] = true
			}
		}
	}

	shared := LoadWorkspaceStatuses(workspace)
	ids := make(map[string]bool, len(shared))
	labels := make(map[string]bool, len(shared))
	for _, definition := range shared {
		ids[definition.ID] = true
		labels[strings.ToLower(strings.TrimSpace(definition.Label))] = true
	}
	changed := false
	for _, statuses := range perProject {
		for _, definition := range statuses {
			if definition.Settled || contested[definition.ID] ||
				CheckStatusDefinition(definition) != nil {
				continue
			}
			label := strings.ToLower(strings.TrimSpace(definition.Label))
			if ids[definition.ID] || labels[label] {
				continue
			}
			if len(shared) >= MaxWorkspaceStatuses {
				break
			}
			shared = append(shared, definition)
			ids[definition.ID] = true
			labels[label] = true
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return SaveWorkspaceStatuses(workspace, shared)
}
