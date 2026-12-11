package main

import (
	"context"
	"errors"
	"io/fs"

	"nodevas/internal/autopilot"
	"nodevas/internal/copilot"
	"nodevas/internal/engine"
	"nodevas/internal/identity"
	"nodevas/internal/project"
	"nodevas/internal/runnerwire"
	"nodevas/internal/runs"
	"nodevas/internal/server"
)

// copilotFollowups gives the copilot what it needs to follow up on the plan
// runs it starts (internal/copilot/followup.go): the run store, the goal's
// tasks from the board, and a push to the person's own browsers; and, for a
// revision's replan (internal/copilot/revise.go), the two board writes that
// apply it. A server without runs has none.
func copilotFollowups(srv *server.Server, pm *project.ProjectManager) func(*copilot.Options) {
	return func(opts *copilot.Options) {
		dispatcher := srv.Runs()
		if dispatcher == nil || pm == nil {
			return
		}
		board := autopilot.ProjectBoard{PM: pm}
		opts.LookupRun = func(ctx context.Context, id string) (copilot.RunInfo, error) {
			r, err := dispatcher.Store().Get(ctx, id)
			if err != nil {
				return copilot.RunInfo{}, err
			}
			return copilotRunInfo(r), nil
		}
		opts.GoalTasks = func(ctx context.Context, name, goalID string) (copilot.Goal, error) {
			g, rs, err := board.Graph(name)
			if err != nil {
				return copilot.Goal{}, err
			}
			// Tasks with a run going (not a plan run): a revision never
			// changes them.
			going, err := dispatcher.Store().List(ctx, runs.Filter{Project: name, Active: true})
			if err != nil {
				return copilot.Goal{}, err
			}
			active := map[string]bool{}
			for _, r := range going {
				if r.Kind != runnerwire.JobPlan {
					active[r.NodeID] = true
				}
			}
			return copilotGoal(g, rs, goalID, active), nil
		}
		// P6: a draft plan run's recorded plan, read as the follow-up's
		// account, which deliver has already checked is the run's creator.
		opts.PlanDraft = func(ctx context.Context, runID, accountID string) (runnerwire.PlanDraft, error) {
			return dispatcher.Store().PlanDraftFor(ctx, runID, accountID, false)
		}
		// A follow-up works as its owner, who may have lost the project.
		opts.MayWork = srv.AccountMayWrite
		opts.NotifyFollowup = func(accountID, conversationID string) {
			srv.NotifyAccount(accountID, copilot.FollowupEvent, conversationID)
		}
		opts.SkipTask = func(_ context.Context, name, nodeID string, as identity.Actor, note string) error {
			if err := copilotSkipTask(pm, name, nodeID, as, note); err != nil {
				return err
			}
			srv.NotifyProject(name, "state-changed", "")
			return nil
		}
		opts.NoteTask = func(_ context.Context, name, nodeID string, as identity.Actor, note string) error {
			changed, err := copilotNoteTask(pm, name, nodeID, as, note)
			if err != nil || !changed {
				return err
			}
			srv.NotifyProject(name, "node-changed", nodeID)
			return nil
		}
	}
}

// copilotGoal is a goal's title and its tasks as a follow-up reads them:
// each with its status, whether a run (not a plan run) is going on it, and
// its type and write_access.
func copilotGoal(g *engine.Graph, rs *engine.RunState, goalID string, active map[string]bool) copilot.Goal {
	statuses := engine.ComputeStatuses(g, rs)
	var goal copilot.Goal
	if node := g.NodeByID(goalID); node != nil {
		goal.Title = node.Title
	}
	for _, m := range autopilot.GoalMembers(g, goalID) {
		task := copilot.GoalTask{ID: m.ID, Title: m.Title, After: m.After,
			Status: string(statuses[m.ID]), Active: active[m.ID]}
		if node := g.NodeByID(m.ID); node != nil {
			task.Type, task.WriteAccess = g.TypeOf(node), node.WriteAccess
		}
		goal.Tasks = append(goal.Tasks, task)
	}
	return goal
}

// copilotSkipTask sets a goal task skipped for a revision, as as: the
// replan's agent (copilot.revisionActor). It goes through the agents' status
// path, not the hub's own SetStatus, so the node's write_access and its
// type's completion rule apply: a skip the agent could not make itself (a
// Review, a human-only node) is refused, not made by the hub on its word.
func copilotSkipTask(pm *project.ProjectManager, name, nodeID string, as identity.Actor, note string) error {
	st, err := pm.StoreFor(name)
	if err != nil {
		return err
	}
	_, err = st.ReportStatus(as, nodeID, engine.StatusSkipped, as.Name, note, "", "")
	return err
}

// copilotNoteTask appends a revision's change to a goal task's body, as as
// (the replan's agent), so a node whose write_access keeps that agent out
// refuses it. changed is false when the task already ends with it.
func copilotNoteTask(pm *project.ProjectManager, name, nodeID string, as identity.Actor, note string) (bool, error) {
	st, err := pm.StoreFor(name)
	if err != nil {
		return false, err
	}
	content, rev, err := st.LoadNodeContent(nodeID)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	updated, changed := copilot.AppendRevision(content, copilot.RevisionStamp(), note)
	if !changed {
		return false, nil
	}
	if _, _, err := st.SaveNodeContent(as, nodeID, updated, rev); err != nil {
		return false, err
	}
	return true, nil
}

// observeCopilotFollowups tells the copilot about every run change, and
// delivers what came due while the hub was down.
func observeCopilotFollowups(srv *server.Server, service *copilot.Service) {
	dispatcher := srv.Runs()
	if dispatcher == nil {
		return
	}
	dispatcher.Observe(func(u runs.Update) {
		if u.Pipeline == nil {
			service.RunChanged(copilotRunInfo(u.Run))
		}
	})
	service.StartFollowups(context.Background())
}

func copilotRunInfo(r runs.Record) copilot.RunInfo {
	return copilot.RunInfo{
		ID: r.ID, Project: r.Project, NodeID: r.NodeID, Kind: r.Kind, Status: r.Status, Error: r.Error,
		CreatedBy: r.CreatedBy, RetryOf: r.RetryOf, Summary: r.Summary,
		Draft: r.Draft, Agent: r.Agent, Model: r.Model, Role: r.Role,
		MayFallBack: r.Status == runnerwire.RunFailed && runnerwire.FallbackWorthy(r.FailureKind) && len(r.Fallbacks) > 0,
	}
}
