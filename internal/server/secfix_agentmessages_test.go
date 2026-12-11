package server

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"nodevas/internal/engine"
)

// secfixAMSend posts a message as b with one attached file and returns the
// recipients it reached and each copy's id.
func secfixAMSend(t *testing.T, f *membersFixture, b *browser, to, file, content string) map[string]string {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"to": to, "message": "see attached",
		"files": []map[string]string{{"name": file, "content": content}},
	})
	response := f.do(t, b, http.MethodPost, "/api/agents/messages", string(body), nil)
	if response.Code != http.StatusOK {
		t.Fatalf("send to %s: %d %s", to, response.Code, response.Body)
	}
	var sent struct {
		Deliveries []struct {
			Recipient string `json:"recipient"`
			MessageID string `json:"messageId"`
		} `json:"deliveries"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &sent); err != nil {
		t.Fatal(err)
	}
	out := make(map[string]string, len(sent.Deliveries))
	for _, d := range sent.Deliveries {
		out[d.Recipient] = d.MessageID
	}
	return out
}

// secfixAMNoFile fails when b reads file on any of the copies.
func secfixAMNoFile(t *testing.T, f *membersFixture, b *browser, who string, copies map[string]string, file string) {
	t.Helper()
	for recipient, id := range copies {
		path := "/api/agents/messages/" + url.PathEscape(id) + "/files/" + url.PathEscape(file)
		if response := f.do(t, b, http.MethodGet, path, "", nil); response.Code == http.StatusOK {
			t.Errorf("%s read %s from the copy for %q: %q", who, file, recipient, response.Body)
		}
	}
}

// T6 end to end: cal, another member, registers a session whose ID is the
// name of bea's session, and a second one that reports the node bea
// claimed. Mail to bea's session or to her node, and its attachments, stay
// with bea.
func TestSecfixAMAnotherMemberCannotSquatOnSessionMail(t *testing.T) {
	f := newMembersFixture(t)
	graph := &engine.Graph{Version: 1, Nodes: []*engine.Node{{ID: "design", Title: "Design"}}}
	data, err := engine.MarshalGraph(graph)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.server.pm.Store().Root(), "graph.yaml"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	heartbeat := func(b *browser, body string) {
		t.Helper()
		if response := f.do(t, b, http.MethodPost, "/api/agents/heartbeat", body, nil); response.Code != http.StatusOK {
			t.Fatalf("heartbeat %s: %d %s", body, response.Code, response.Body)
		}
	}
	heartbeat(&f.bea, `{"sessionId":"bea-sess","name":"api-claude","agent":"claude"}`)
	heartbeat(&f.cal, `{"sessionId":"api-claude","name":"cal-x","agent":"claude"}`)

	copies := secfixAMSend(t, f, &f.bea, "api-claude", "creds.txt", "TOPSECRET-T6")
	if _, ok := copies["cal-x"]; ok || len(copies) != 1 {
		t.Errorf("mail to api-claude reached %v, want bea's api-claude alone", copies)
	}
	secfixAMNoFile(t, f, &f.cal, "cal", copies, "creds.txt")

	// bea's agent claims the node as every Claude Code does, under
	// "mcp:claude", and reports it; cal's session reports the same node.
	if response := f.do(t, &f.bea, http.MethodPost, "/api/nodes/design/claim", `{"owner":"mcp:claude"}`, nil); response.Code != http.StatusOK {
		t.Fatalf("claim: %d %s", response.Code, response.Body)
	}
	heartbeat(&f.bea, `{"sessionId":"bea-sess","name":"api-claude","agent":"claude","state":"busy","nodeId":"design"}`)
	heartbeat(&f.cal, `{"sessionId":"cal-2","name":"cal-y","agent":"claude","nodeId":"design"}`)

	copies = secfixAMSend(t, f, &f.ann, "node:design", "design.log", "NODE-SECRET-T6")
	if _, ok := copies["api-claude"]; !ok || len(copies) != 1 {
		t.Errorf("node:design reached %v, want bea's api-claude alone", copies)
	}
	secfixAMNoFile(t, f, &f.cal, "cal", copies, "design.log")
}
