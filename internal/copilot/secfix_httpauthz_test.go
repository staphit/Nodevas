package copilot

import (
	"context"
	"errors"
	"sync"
	"testing"

	"nodevas/internal/copilot/provider"
)

// secfixHTTPAuthzAccess is a MayRead whose answer a test changes.
type secfixHTTPAuthzAccess struct {
	mu       sync.Mutex
	readable map[string]bool
	asked    int
}

func (a *secfixHTTPAuthzAccess) set(project string, readable bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.readable[project] = readable
}

func (a *secfixHTTPAuthzAccess) mayRead(_ context.Context, project, accountID string) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.asked++
	return accountID == alice.ID && a.readable[project], nil
}

func secfixHTTPAuthzHarness(t *testing.T) (*harness, *secfixHTTPAuthzAccess) {
	t.Helper()
	access := &secfixHTTPAuthzAccess{readable: map[string]bool{"demo": true}}
	return newHarness(t, func(o *Options) { o.MayRead = access.mayRead }), access
}

// A conversation is pinned only to a project its account may read, or its
// turns' tokens would land in that project's usage report.
func TestSecfixHTTPAuthzConversationNeedsAReadableProject(t *testing.T) {
	h, _ := secfixHTTPAuthzHarness(t)
	ctx := context.Background()
	if _, err := h.service.CreateConversation(ctx, alice, "finance", ModeDefault); !errors.Is(err, ErrProjectDenied) {
		t.Fatalf("alice pinning a conversation to finance = %v, want ErrProjectDenied", err)
	}
	if _, err := h.service.CreateConversation(ctx, bob, "demo", ModeDefault); !errors.Is(err, ErrProjectDenied) {
		t.Fatalf("bob pinning a conversation to demo = %v, want ErrProjectDenied", err)
	}
	if _, err := h.service.CreateConversation(ctx, alice, "demo", ModeDefault); err != nil {
		t.Fatalf("alice on demo: %v", err)
	}
	// No project is the account's own current one, which the bridge's
	// requests go through the gate for.
	if _, err := h.service.CreateConversation(ctx, bob, "", ModeDefault); err != nil {
		t.Fatalf("bob with no project: %v", err)
	}
}

// A conversation whose project its account has since lost runs no more
// turns there: the model is never called and no usage is recorded.
func TestSecfixHTTPAuthzTurnRefusedOnceTheProjectIsLost(t *testing.T) {
	h, access := secfixHTTPAuthzHarness(t)
	conversation := h.conversation(alice, ModeDefault)
	access.set("demo", false)
	h.model.steps = []step{answer("Hello")}
	err := h.service.Turn(context.Background(), h.turn(conversation, ModeDefault), func(Event) {})
	if !errors.Is(err, ErrProjectDenied) {
		t.Fatalf("turn on a lost project = %v, want ErrProjectDenied", err)
	}
	if calls := h.model.callCount(); calls != 0 {
		t.Fatalf("the model was called %d times", calls)
	}
	if rows, err := h.service.store.UsageRows(context.Background(), "demo"); err != nil || len(rows) != 0 {
		t.Fatalf("usage rows for demo = %+v, %v; want none", rows, err)
	}
}

// Access lost while a turn runs: its tokens stay the account's, but are not
// added to the project's usage report.
func TestSecfixHTTPAuthzUsageRecheckedBeforeItIsRecorded(t *testing.T) {
	h, access := secfixHTTPAuthzHarness(t)
	conversation := h.conversation(alice, ModeDefault)
	h.model.steps = []step{func(t *testing.T, ctx context.Context, req provider.Request, onDelta func(provider.Delta)) (provider.Response, error) {
		access.set("demo", false)
		return answer("Hello")(t, ctx, req, onDelta)
	}}
	h.start(h.turn(conversation, ModeDefault)).finish()
	ctx := context.Background()
	if rows, err := h.service.store.UsageRows(ctx, "demo"); err != nil || len(rows) != 0 {
		t.Fatalf("usage rows for demo = %+v, %v; want none", rows, err)
	}
	rows, err := h.service.store.UsageRows(ctx, "")
	if err != nil || len(rows) != 1 || rows[0].AccountID != alice.ID || rows[0].InputTokens != 10 {
		t.Fatalf("usage rows without a project = %+v, %v; want alice's one turn", rows, err)
	}
}
