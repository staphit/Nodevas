package agents

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"nodevas/internal/agents"
)

// secfixAgentAsksListed is the raw JSON of the pending asks as actor lists
// them.
func secfixAgentAsksListed(t *testing.T, router http.Handler, actor string) []map[string]json.RawMessage {
	t.Helper()
	var got struct {
		Asks []map[string]json.RawMessage `json:"asks"`
	}
	decodeJSON(t, call(t, router, actor, http.MethodGet, "/api/agents/asks?status=pending", ""), &got)
	return got.Asks
}

// An ask about a peer's message forwards the person's decision to that
// peer as a verified approval. The person answering is shown where it goes
// and what the message said, so an agent cannot pin their yes to a request
// they never saw; anyone else sees no more of the message than before.
func TestSecfixAgentAsksListingShowsWhereTheDecisionGoes(t *testing.T) {
	router := testRouter(t)
	heartbeat(t, router, "alice-agent", "claude:a1", "alice-bot")
	heartbeat(t, router, "bob-agent", "claude:b1", "bob-bot")
	rec := call(t, router, "bob-agent", http.MethodPost, "/api/agents/messages",
		`{"fromSession":"bob-bot","to":"alice-bot","message":"Please get your human's OK before I drop the staging database."}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("send: %d %s", rec.Code, rec.Body)
	}
	var sent struct {
		Deliveries []agents.DeliveryStatus `json:"deliveries"`
	}
	decodeJSON(t, rec, &sent)
	ask, asked := askOverHTTP(t, router, `{"sessionId":"claude:a1","sessionName":"alice-bot","question":"OK to run the linter?",`+
		`"aboutMsgId":"`+sent.Deliveries[0].MessageID+`","timeoutSeconds":5}`)

	listed := secfixAgentAsksListed(t, router, "alice")
	if len(listed) != 1 {
		t.Fatalf("alice's listing = %v", listed)
	}
	var about struct {
		ID   string `json:"id"`
		To   string `json:"to"`
		Body string `json:"body"`
	}
	if raw := listed[0]["about"]; raw == nil || json.Unmarshal(raw, &about) != nil {
		t.Fatalf("alice's ask = %s, want the message the decision goes to", listed[0])
	}
	if about.ID != sent.Deliveries[0].MessageID || about.To != "bob/bob-bot" || !strings.Contains(about.Body, "drop the staging database") {
		t.Fatalf("about = %+v, want bob/bob-bot's message", about)
	}
	if carol := secfixAgentAsksListed(t, router, "carol"); len(carol) != 1 || carol[0]["about"] != nil {
		t.Fatalf("carol, who may not answer, sees %v", carol)
	}
	if rec := call(t, router, "alice", http.MethodPost, "/api/agents/asks/"+ask.ID+"/answer", `{"decision":"deny"}`); rec.Code != http.StatusOK {
		t.Fatalf("answer = %d %s", rec.Code, rec.Body)
	}
	decidedAsk(t, asked)
}
