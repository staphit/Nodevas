package server

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"nodevas/internal/engine"
	"nodevas/internal/identity"
	"nodevas/internal/members"
	"nodevas/internal/project"
	"nodevas/internal/runnerwire"
	"nodevas/internal/runs"
)

// secfixHTTPAuthzAccount is the account id of a test server's member.
func secfixHTTPAuthzAccount(t *testing.T, s *Server, name string) string {
	t.Helper()
	id, _, ok := s.users.FindAccount(context.Background(), name)
	if !ok {
		t.Fatalf("no account %s", name)
	}
	return id
}

// A pipeline that lets any editor review widens reading its run's changes
// and the pipeline itself to the project's editors, not to a viewer, who
// may not give the review anyway.
func TestSecfixHTTPAuthzViewerCannotReadAnyEditorReview(t *testing.T) {
	f := newRunsFixture(t)
	f.server.UseMembersDB(f.server.database)
	ctx := context.Background()
	ann, _, ok := f.server.users.ActorRevision(ctx, secfixHTTPAuthzAccount(t, f.server, "ann"))
	if !ok || !ann.IsAdmin() {
		t.Fatalf("ann = %+v", ann)
	}
	key := project.Key(f.server.pm.Store().Root())
	setRole := func(name string, role members.Role) {
		t.Helper()
		if err := f.server.members.Set(ctx, ann, key, secfixHTTPAuthzAccount(t, f.server, name), role); err != nil {
			t.Fatal(err)
		}
	}
	setRole("bea", members.RoleOwner)
	setRole("cal", members.RoleEditor)

	conn := f.connect(t, routingHello(2))
	impl := f.dispatch(t, f.bea, f.createBody(func(r *runnerwire.CreateRunRequest) {
		r.Agent, r.Model = "", ""
		r.Pipeline = &runnerwire.Pipeline{
			Implement: runnerwire.AgentModel{Agent: "claude", Model: "opus"},
			Human:     true, HumanAnyEditor: true,
			MaxRounds: 1,
		}
	}))
	expectOffer(t, conn, impl.ID)
	implement(t, conn, impl.ID)
	pingPong(t, conn)
	f.waitPipeline(t, impl.PipelineID, runnerwire.PipelineWaitingHuman)

	paths := []string{"/api/runs/pipelines/" + impl.PipelineID, "/api/runs/" + impl.ID + "/changes"}
	// An editor may review, so may see what the review is of.
	for _, path := range paths {
		if response := f.do(t, &f.cal, http.MethodGet, path, "", nil); response.Code != http.StatusOK {
			t.Fatalf("editor cal reading %s = %d %s", path, response.Code, response.Body)
		}
	}
	// A viewer may not review, so sees neither: the same 404 as any run
	// that is not theirs.
	setRole("cal", members.RoleViewer)
	for _, path := range paths {
		if response := f.do(t, &f.cal, http.MethodGet, path, "", nil); response.Code != http.StatusNotFound {
			t.Errorf("viewer cal reading %s = %d %s", path, response.Code, response.Body)
		}
	}
	if code, _ := f.humanReview(t, f.cal, impl.PipelineID, runnerwire.VerdictApprove, ""); code != http.StatusForbidden {
		t.Errorf("viewer cal reviewing = %d", code)
	}
	// The pipeline's creator still reads both.
	for _, path := range paths {
		if response := f.do(t, &f.bea, http.MethodGet, path, "", nil); response.Code != http.StatusOK {
			t.Errorf("bea reading %s = %d %s", path, response.Code, response.Body)
		}
	}
}

// Releasing a claim is held to what claiming is: an agent whose class may
// not write the node cannot give somebody else's claim on it back, even
// when it names the holder. The holder itself still can.
func TestSecfixHTTPAuthzReleaseAppliesTheClaimChecks(t *testing.T) {
	s := loopbackRoleServer(t)
	if _, err := s.server.pm.Store().CreateNode(identity.Local, &engine.Node{
		ID: "guarded", Title: "Guarded", WriteAccess: engine.WriteAccessOrchestrator,
	}, ""); err != nil {
		t.Fatal(err)
	}
	orchestrator := map[string]string{"X-Nodevas-Agent-Role": "orchestrator"}
	worker := map[string]string{"X-Nodevas-Agent-Role": "worker"}
	if response := s.do(t, nil, http.MethodPost, "/api/nodes/guarded/claim", `{"owner":"mcp:boss"}`, orchestrator); response.Code != http.StatusOK {
		t.Fatalf("orchestrator claiming: %d %s", response.Code, response.Body)
	}
	response := s.do(t, nil, http.MethodPost, "/api/nodes/guarded/release", `{"owner":"mcp:boss"}`, worker)
	if response.Code != http.StatusForbidden {
		t.Fatalf("worker releasing the orchestrator's claim: %d %s", response.Code, response.Body)
	}
	if claim := s.server.pm.Store().ClaimFor("guarded"); claim == nil || claim.Owner != "mcp:boss" {
		t.Fatalf("claim after the refused release = %+v", claim)
	}
	if response := s.do(t, nil, http.MethodPost, "/api/nodes/guarded/release", `{"owner":"mcp:boss"}`, orchestrator); response.Code != http.StatusOK {
		t.Fatalf("holder releasing: %d %s", response.Code, response.Body)
	}
	if claim := s.server.pm.Store().ClaimFor("guarded"); claim != nil {
		t.Fatalf("claim after the holder's release = %+v", claim)
	}
}

// Runs of the same CLI share one owner string ("run:claude"). An Executor
// run works only its own node, so it cannot release another run's claim on
// a different node by sending that shared owner.
func TestSecfixHTTPAuthzExecutorCannotReleaseAnotherRunsNode(t *testing.T) {
	f := newRunsFixture(t)
	if _, err := f.server.pm.Store().CreateNode(identity.Local, &engine.Node{ID: "side-task", Title: "Side task"}, ""); err != nil {
		t.Fatal(err)
	}
	holder := f.roleRun(t, engine.RoleExecutor)
	other, err := f.server.runs.Store().Create(context.Background(), runs.New{
		Project: f.projectName(), NodeID: "side-task", NodeTitle: "Side task",
		RunnerID: f.runner.Runner.ID, RunnerName: "bea-pc", OwnerID: f.runner.Runner.OwnerID,
		Agent: "claude", Model: "default", RepoID: "repo-1", RepoName: "visual-editor",
		JobPrompt: "# Side", CreatedBy: f.runner.Runner.OwnerID, CreatedByName: "bea", Role: engine.RoleExecutor,
	})
	if err != nil {
		t.Fatal(err)
	}
	if code, body := f.proxied(t, holder.ID, http.MethodPost, "nodes/"+runsTestNode+"/claim", `{"owner":"run:claude"}`, nil); code != http.StatusOK {
		t.Fatalf("executor claiming its node: %d %s", code, body)
	}
	code, body := f.proxied(t, other.ID, http.MethodPost, "nodes/"+runsTestNode+"/release", `{"owner":"run:claude"}`, nil)
	if code != http.StatusForbidden || !strings.Contains(body, "ROLE_DENIED") {
		t.Fatalf("another executor releasing it: %d %s", code, body)
	}
	if claim := f.server.pm.Store().ClaimFor(runsTestNode); claim == nil {
		t.Fatal("the refused release dropped the claim")
	}
	if code, body := f.proxied(t, holder.ID, http.MethodPost, "nodes/"+runsTestNode+"/release", `{"owner":"run:claude"}`, nil); code != http.StatusOK {
		t.Fatalf("holder releasing: %d %s", code, body)
	}
}

// The export answers an administrator's missing name with the reason, as
// the gate does, and a member whose readable project holds a restricted one
// with the export's own refusal: that project's name is theirs to know.
func TestSecfixHTTPAuthzExportAnswers(t *testing.T) {
	f := newMembersFixture(t)
	response := f.do(t, &f.ann, http.MethodGet, "/api/projects/export?project=nosuch", "", nil)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "nosuch") {
		t.Fatalf("ann exporting a missing project: %d %s", response.Code, response.Body)
	}
	if err := f.server.pm.Activate("main/inner", true, "", ""); err != nil {
		t.Fatalf("create main/inner: %v", err)
	}
	if err := f.server.pm.Activate("main", false, "", ""); err != nil {
		t.Fatalf("back to main: %v", err)
	}
	if response := f.do(t, &f.ann, http.MethodPut, "/api/projects/members",
		`{"project":"main/inner","user":"cal","role":"owner"}`, nil); response.Code != http.StatusOK {
		t.Fatalf("restrict main/inner: %d %s", response.Code, response.Body)
	}
	response = f.do(t, &f.dan, http.MethodGet, "/api/projects/export?project=main", "", nil)
	if response.Code != http.StatusForbidden || errorCode(t, response) != "PROJECT_ACCESS_DENIED" ||
		!strings.Contains(response.Body.String(), "would include") {
		t.Fatalf("dan exporting main with a restricted project inside: %d %s", response.Code, response.Body)
	}
	if response := f.do(t, &f.cal, http.MethodGet, "/api/projects/export?project=main", "", nil); response.Code != http.StatusOK {
		t.Fatalf("cal exporting main: %d %s", response.Code, response.Body)
	}
}

// The copilot pins a conversation to a project only for an account that
// may read it; a name that does not resolve is refused the same way, so the
// answer cannot tell a restricted name from a missing one.
func TestSecfixHTTPAuthzAccountMayRead(t *testing.T) {
	f := newMembersFixture(t)
	if response := f.setMember(t, f.bea, "cal", "viewer"); response.Code != http.StatusOK {
		t.Fatalf("restrict other: %d %s", response.Code, response.Body)
	}
	ctx := context.Background()
	for _, tc := range []struct {
		name, project string
		want          bool
	}{
		{"bea", "other", true},
		{"cal", "other", true},
		{"dan", "other", false},
		{"dan", "main", true},
		{"dan", "nosuch", false},
	} {
		may, err := f.server.AccountMayRead(ctx, tc.project, secfixHTTPAuthzAccount(t, f.server, tc.name))
		if err != nil || may != tc.want {
			t.Errorf("%s reading %s = %v, %v; want %v", tc.name, tc.project, may, err, tc.want)
		}
	}
	if may, err := f.server.AccountMayRead(ctx, "main", "no-such-account"); may || err != nil {
		t.Errorf("a deleted account on main = %v, %v; want a refusal", may, err)
	}
}
