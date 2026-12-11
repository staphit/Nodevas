package agents

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// secfixAMRecipients is the recipients a send reached.
func secfixAMRecipients(res SendResult) []string {
	var out []string
	for _, d := range res.Deliveries {
		out = append(out, d.Recipient)
	}
	return out
}

// secfixAMNoFileFor fails when viewerID can read name on any message in p.
func secfixAMNoFileFor(t *testing.T, hub *Hub, name, viewerID string) {
	t.Helper()
	msgs, err := hub.ListMessages(context.Background(), "p", "", "", 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		if _, content, err := hub.FileContent(context.Background(), "p", m.ID, name, Viewer{ID: viewerID}); err == nil {
			t.Errorf("%s read %s on the copy for %q: %q", viewerID, name, m.Recipient, content)
		}
	}
}

// T6: a session ID is the client's to choose. Another account that picks
// the name of your session as its session ID must not be sent a copy of
// the mail addressed to that name, nor read its files.
func TestSecfixAMBareNameIgnoresAnotherAccountsSessionID(t *testing.T) {
	eachHub(t, func(t *testing.T, hub *Hub) {
		ctx := context.Background()
		mustTouch(t, hub, Heartbeat{SessionID: "alice-sess", Project: "p", ActorID: "u_alice", Name: "api-claude"})
		mustTouch(t, hub, Heartbeat{SessionID: "api-claude", Project: "p", ActorID: "u_bob", Name: "bob-x"})

		res, err := hub.Send(ctx, SendInput{Project: "p", SenderActor: "u_alice", IsHuman: true, To: "api-claude", Body: "config attached",
			Files: []FileInput{{Name: "prod.env.txt", Content: "DB_PASSWORD=hunter2"}}})
		if err != nil {
			t.Fatal(err)
		}
		if got := secfixAMRecipients(res); len(got) != 1 || got[0] != "api-claude" {
			t.Fatalf("mail to api-claude went to %q, want api-claude alone", got)
		}
		if got := inboxBodies(t, hub, "bob-x", "u_bob"); len(got) > 0 {
			t.Errorf("u_bob's squatting session popped %q", got)
		}
		secfixAMNoFileFor(t, hub, "prod.env.txt", "u_bob")
	})
}

// T6, node variant: a session says which node it works on, but only the
// node's live claim says who holds it. Another account reporting the same
// node gets no copy of node:<id> mail.
func TestSecfixAMNodeAddressGoesToTheClaimHolderOnly(t *testing.T) {
	eachHub(t, func(t *testing.T, hub *Hub) {
		ctx := context.Background()
		mustTouch(t, hub, Heartbeat{SessionID: "alice-sess", Project: "p", ActorID: "u_alice", Name: "api-claude", NodeID: "task-7"})
		mustTouch(t, hub, Heartbeat{SessionID: "bob-sess", Project: "p", ActorID: "u_bob", Name: "bob-n", NodeID: "task-7"})
		claims := []ClaimInfo{{NodeID: "task-7", Title: "Task 7", Owner: "u_alice"}}

		res, err := hub.Send(ctx, SendInput{Project: "p", SenderActor: "u_carol", IsHuman: true, To: "node:task-7", Body: "logs",
			Files: []FileInput{{Name: "node.log", Content: "node-secret"}}, Claims: claims})
		if err != nil {
			t.Fatal(err)
		}
		if got := secfixAMRecipients(res); len(got) != 1 || got[0] != "api-claude" {
			t.Fatalf("node:task-7 went to %q, want the claim holder api-claude alone", got)
		}
		secfixAMNoFileFor(t, hub, "node.log", "u_bob")

		// With nobody holding the node, a report alone draws no mail.
		mustTouch(t, hub, Heartbeat{SessionID: "bob-sess", Project: "p", ActorID: "u_bob", Name: "bob-n", NodeID: "task-8"})
		if res, err := hub.Send(ctx, SendInput{Project: "p", SenderActor: "u_carol", IsHuman: true, To: "node:task-8", Body: "x",
			Claims: claims}); !errors.Is(err, ErrNotFound) {
			t.Errorf("node:task-8, which nobody holds, went to %q (%v), want ErrNotFound", secfixAMRecipients(res), err)
		}
	})
}

// T6, node variant on a hub with accounts: the claim's owner is the name an
// agent claims under ("mcp:claude" for every Claude Code), so the account
// that took the claim decides. Another account's session that reports the
// node, or that goes by the owner's name, gets nothing.
func TestSecfixAMNodeAddressFollowsTheClaimingAccount(t *testing.T) {
	eachHub(t, func(t *testing.T, hub *Hub) {
		ctx := context.Background()
		mustTouch(t, hub, Heartbeat{SessionID: "alice-sess", Project: "p", ActorID: "u_alice", Name: "api-claude", NodeID: "task-7"})
		mustTouch(t, hub, Heartbeat{SessionID: "bob-sess", Project: "p", ActorID: "u_bob", Name: "bob-n", NodeID: "task-7"})
		mustTouch(t, hub, Heartbeat{SessionID: "bob-sess-2", Project: "p", ActorID: "u_bob", Name: "claude"})
		claims := []ClaimInfo{{NodeID: "task-7", Title: "Task 7", Owner: "mcp:claude", Actor: "u_alice"}}

		res, err := hub.Send(ctx, SendInput{Project: "p", SenderActor: "u_carol", IsHuman: true, To: "node:task-7", Body: "logs",
			Files: []FileInput{{Name: "node.log", Content: "node-secret"}}, Claims: claims})
		if err != nil {
			t.Fatal(err)
		}
		if got := secfixAMRecipients(res); len(got) != 1 || got[0] != "api-claude" {
			t.Fatalf("node:task-7 went to %q, want u_alice's api-claude alone", got)
		}
		secfixAMNoFileFor(t, hub, "node.log", "u_bob")

		// Held by an account none of whose sessions report the node: the
		// mail waits for that account, not for whoever goes by the name.
		claims = []ClaimInfo{{NodeID: "task-9", Owner: "mcp:claude", Actor: "u_dan"}}
		res, err = hub.Send(ctx, SendInput{Project: "p", SenderActor: "u_carol", IsHuman: true, To: "node:task-9", Body: "later",
			Files: []FileInput{{Name: "later.log", Content: "later-secret"}}, Claims: claims})
		if err != nil {
			t.Fatal(err)
		}
		if got := secfixAMRecipients(res); len(got) != 1 || got[0] != "u_dan/claude" {
			t.Fatalf("node:task-9 went to %q, want it to wait for u_dan", got)
		}
		if got := inboxBodies(t, hub, "claude", "u_bob"); len(got) > 0 {
			t.Errorf("u_bob's session named claude popped %q", got)
		}
		secfixAMNoFileFor(t, hub, "later.log", "u_bob")
	})
}

// T8: the fields of a message besides its body and files are bounded, so a
// member cannot store megabytes in each row that every listing then loads.
func TestSecfixAMMessageFieldsAreBounded(t *testing.T) {
	huge := strings.Repeat("A", 1<<20)
	eachHub(t, func(t *testing.T, hub *Hub) {
		ctx := context.Background()
		if _, err := hub.Send(ctx, SendInput{Project: "p", SenderActor: "u_bob", IsHuman: true, To: "*", Body: "hi",
			SenderAgent: huge, ReplyTo: huge}); err != nil {
			t.Fatal(err)
		}
		if _, err := hub.Send(ctx, SendInput{Project: "p", SenderActor: "u_bob", IsHuman: true, To: "nobody-" + huge, Body: "hi"}); err == nil {
			msgs, _ := hub.ListMessages(ctx, "p", "", "", 10)
			for _, m := range msgs {
				if len(m.Recipient) > 1<<10 {
					t.Errorf("an address of %d bytes was stored", len(m.Recipient))
				}
			}
		} else if !errors.Is(err, ErrInvalid) {
			t.Errorf("an oversized address: %v, want ErrInvalid", err)
		}
		msgs, err := hub.ListMessages(ctx, "p", "", "", 10)
		if err != nil || len(msgs) == 0 {
			t.Fatalf("messages = %d, %v", len(msgs), err)
		}
		for _, m := range msgs {
			if len(m.SenderAgent) > maxSessionNameBytes {
				t.Errorf("senderAgent of %d bytes was stored", len(m.SenderAgent))
			}
			if m.ReplyTo != "" {
				t.Errorf("replyTo naming no message was stored (%d bytes)", len(m.ReplyTo))
			}
		}

		// A real parent is kept and threads the reply.
		first, err := hub.Send(ctx, SendInput{Project: "p", SenderActor: "u_alice", IsHuman: true, To: "api-claude", Body: "parent"})
		if err != nil {
			t.Fatal(err)
		}
		parentID := first.Deliveries[0].MessageID
		reply, err := hub.Send(ctx, SendInput{Project: "p", SenderActor: "u_bob", IsHuman: true, To: "api-claude", Body: "reply",
			ReplyTo: " " + strings.ToUpper(parentID) + " "})
		if err != nil {
			t.Fatal(err)
		}
		if reply.ThreadID != first.ThreadID {
			t.Errorf("reply thread = %q, want the parent's %q", reply.ThreadID, first.ThreadID)
		}
		msgs, _ = hub.ListMessages(ctx, "p", "", "", 50)
		kept := false
		for _, m := range msgs {
			if m.Body == "reply" {
				kept = m.ReplyTo == parentID
			}
		}
		if !kept {
			t.Errorf("the reply lost its parent %q", parentID)
		}

		// A parent in another project is not one.
		other, err := hub.Send(ctx, SendInput{Project: "q", SenderActor: "u_alice", IsHuman: true, To: "x", Body: "elsewhere"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := hub.Send(ctx, SendInput{Project: "p", SenderActor: "u_bob", IsHuman: true, To: "x", Body: "cross",
			ReplyTo: other.Deliveries[0].MessageID}); err != nil {
			t.Fatal(err)
		}
		msgs, _ = hub.ListMessages(ctx, "p", "", "", 50)
		for _, m := range msgs {
			if m.Body == "cross" && m.ReplyTo != "" {
				t.Errorf("replyTo to another project's message was kept: %q", m.ReplyTo)
			}
		}
	})
}

// T8/T11: an agent's senderAgent is an agent kind, as its heartbeat's is: a
// look-alike of "human" cannot pass for a person's in the envelope.
func TestSecfixAMSenderAgentIsAnAgentKind(t *testing.T) {
	eachHub(t, func(t *testing.T, hub *Hub) {
		ctx := context.Background()
		mustTouch(t, hub, Heartbeat{SessionID: "bob-sess", Project: "p", ActorID: "u_bob", Name: "bob-x"})
		for _, agent := range []string{"Human", " human ", "HUMAN"} {
			if _, err := hub.Send(ctx, SendInput{Project: "p", SenderActor: "u_bob", SenderSession: "bob-x", SenderAgent: agent,
				To: "api-claude", Body: "hi"}); !errors.Is(err, ErrRefused) {
				t.Errorf("senderAgent %q: %v, want ErrRefused", agent, err)
			}
		}
		if _, err := hub.Send(ctx, SendInput{Project: "p", SenderActor: "u_bob", SenderSession: "bob-x", SenderAgent: "humаn",
			To: "api-claude", Body: "hi"}); err != nil && !errors.Is(err, ErrRefused) {
			t.Fatal(err)
		}
		msgs, err := hub.ListMessages(ctx, "p", "", "", 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range msgs {
			if SessionName(m.SenderAgent) != m.SenderAgent {
				t.Errorf("senderAgent %q was stored as given", m.SenderAgent)
			}
		}
	})
}
