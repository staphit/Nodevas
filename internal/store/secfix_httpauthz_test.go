package store

import (
	"errors"
	"testing"

	"nodevas/internal/engine"
	"nodevas/internal/identity"
)

// secfixHTTPAuthzAgent is an external agent session of the given class.
func secfixHTTPAuthzAgent(class identity.AgentClass) identity.Actor {
	actor := identity.Local
	actor.Agent = class
	return actor
}

// secfixHTTPAuthzLastBy is who the node's latest timeline entry names.
func secfixHTTPAuthzLastBy(t *testing.T, st *Store, nodeID string) string {
	t.Helper()
	rs, err := st.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	for i := len(rs.History) - 1; i >= 0; i-- {
		if rs.History[i].Node == nodeID {
			return rs.History[i].By
		}
	}
	t.Fatalf("no history for %s", nodeID)
	return ""
}

// Naming the holder is not enough to release its claim: the caller must
// itself be allowed to claim the node (write access, role, node type).
func TestSecfixHTTPAuthzReleaseByAnotherAgentNeedsTheClaimChecks(t *testing.T) {
	st := roleStore(t, nil)
	orchestrator := secfixHTTPAuthzAgent(identity.AgentOrchestrator)
	worker := secfixHTTPAuthzAgent(identity.AgentWorker)
	if _, err := st.ClaimNode(orchestrator, "boss", "run:claude", 0, ""); err != nil {
		t.Fatalf("claim: %v", err)
	}
	var denied *ErrNodeWriteDenied
	if err := st.ReleaseClaim(worker, "boss", "run:claude"); !errors.As(err, &denied) {
		t.Fatalf("worker releasing an orchestrator node = %v, want ErrNodeWriteDenied", err)
	}
	if got := statusOf(t, st, "boss"); got != engine.StatusInProgress {
		t.Fatalf("status after the refused release = %q", got)
	}
	if st.ClaimFor("boss") == nil {
		t.Fatal("the refused release dropped the claim")
	}

	// An Executor run works only the node it was dispatched on.
	st = roleStore(t, standardWorkflow())
	holder := roleActor(engine.RoleExecutor, identity.AgentWorker, "work")
	other := roleActor(engine.RoleExecutor, identity.AgentWorker, "other")
	other.RunID = "run-other"
	if _, err := st.ClaimNode(holder, "work", "run:claude", 0, ""); err != nil {
		t.Fatalf("executor claim: %v", err)
	}
	err := st.ReleaseClaim(other, "work", "run:claude")
	wantRoleCode(t, err, CodeRoleDenied)
	if got := statusOf(t, st, "work"); got != engine.StatusInProgress {
		t.Fatalf("status after the refused executor release = %q", got)
	}
}

// A type agents may not work cannot be given back by an agent either.
func TestSecfixHTTPAuthzAgentCannotReleaseAPeopleOnlyNode(t *testing.T) {
	st := typedStore(t)
	if _, err := st.ClaimNode(identity.Local, "review", "mcp:alice", 0, ""); err != nil {
		t.Fatalf("person claiming the review: %v", err)
	}
	err := st.ReleaseClaim(secfixHTTPAuthzAgent(identity.AgentOrchestrator), "review", "mcp:alice")
	wantTypeCode(t, err, CodeNodeTypeForbidsAgent)
	if st.ClaimFor("review") == nil {
		t.Fatal("the refused release dropped the claim")
	}
}

// The holder can still hand a node back after its access was tightened
// past it, rather than wedge the node until the lease runs out.
func TestSecfixHTTPAuthzHolderReleasesAfterAccessTightens(t *testing.T) {
	st := roleStore(t, nil)
	worker := secfixHTTPAuthzAgent(identity.AgentWorker)
	if _, err := st.ClaimNode(worker, "work", "mcp:alice", 0, ""); err != nil {
		t.Fatalf("claim: %v", err)
	}
	if err := saveWith(t, st, identity.Local, func(g *engine.Graph) {
		g.NodeByID("work").WriteAccess = engine.WriteAccessHumanOnly
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.ReleaseClaim(worker, "work", "mcp:alice"); err != nil {
		t.Fatalf("holder releasing after the node became human-only: %v", err)
	}
	if got := statusOf(t, st, "work"); got != engine.StatusReady {
		t.Fatalf("status = %q, want ready", got)
	}
	if by := secfixHTTPAuthzLastBy(t, st, "work"); by != "mcp:alice" {
		t.Fatalf("release recorded by %q, want the holder's mcp:alice", by)
	}
}

// A claim left standing on a node that was finished another way (a staged
// pipeline's approval) gives the claim back without reopening the node.
func TestSecfixHTTPAuthzReleaseLeavesAFinishedNodeFinished(t *testing.T) {
	st := newClaimTestStore(t)
	if _, err := st.ClaimNode(identity.Local, "design", "run:claude", 0, ""); err != nil {
		t.Fatalf("claim: %v", err)
	}
	if _, err := st.SetStatus("design", engine.StatusDone, "pipeline", "approved"); err != nil {
		t.Fatal(err)
	}
	if err := st.ReleaseClaim(identity.Local, "design", "run:claude"); err != nil {
		t.Fatalf("release: %v", err)
	}
	if got := statusOf(t, st, "design"); got != engine.StatusDone {
		t.Fatalf("status after releasing a finished node = %q, want done", got)
	}
	if st.ClaimFor("design") != nil {
		t.Fatal("the claim is still live")
	}
}

// Somebody other than the holder who releases its claim is who the
// timeline names, not the holder whose owner string they sent.
func TestSecfixHTTPAuthzReleaseRecordsTheRealActor(t *testing.T) {
	st := newClaimTestStore(t)
	if _, err := st.ClaimNode(secfixHTTPAuthzAgent(identity.AgentWorker), "design", "mcp:alice", 0, ""); err != nil {
		t.Fatalf("claim: %v", err)
	}
	bea := identity.Actor{ID: "u-bea", Name: "bea", Role: identity.RoleMember}
	if err := st.ReleaseClaim(bea, "design", "mcp:alice"); err != nil {
		t.Fatalf("bea releasing: %v", err)
	}
	if by := secfixHTTPAuthzLastBy(t, st, "design"); by != "bea" {
		t.Fatalf("release recorded by %q, want bea", by)
	}
	if got := statusOf(t, st, "design"); got != engine.StatusReady {
		t.Fatalf("status = %q, want ready", got)
	}
}
