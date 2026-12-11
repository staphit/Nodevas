package copilot

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"

	"nodevas/internal/auth"
	"nodevas/internal/copilot"
	"nodevas/internal/copilot/provider"
	"nodevas/internal/copilot/toolbridge"
	"nodevas/internal/testpg"
)

// secfixHTTPAuthzRouter is testRouter on a server where only alice may read
// demo, and nobody may read anything else.
func secfixHTTPAuthzRouter(t *testing.T) *gin.Engine {
	t.Helper()
	service := copilot.New(copilot.Options{
		Database: testpg.New(t),
		Keys:     &memoryKeys{},
		Defaults: copilot.Defaults{Enabled: true, Provider: "anthropic", Model: "m", APIKey: "sk"},
		NewProvider: func(provider.Config) (provider.Provider, error) {
			return echoProvider{}, nil
		},
		OpenBridge: func(context.Context, toolbridge.Options) (toolbridge.Bridge, error) {
			return readBridge{}, nil
		},
		MayRead: func(_ context.Context, project, accountID string) (bool, error) {
			return project == "demo" && accountID == actors["alice"].ID, nil
		},
	})
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		actor := actors[c.GetHeader("X-Test-Actor")]
		c.Request = c.Request.WithContext(auth.WithActor(c.Request.Context(), actor))
		c.Next()
	})
	New(service).Register(router.Group("/api"))
	return router
}

// A project named in the body is refused as the gate refuses one named in
// the query: 403 PROJECT_ACCESS_DENIED, whether it is restricted or missing.
func TestSecfixHTTPAuthzCreateConversationChecksTheBodyProject(t *testing.T) {
	router := secfixHTTPAuthzRouter(t)
	var answers []string
	for _, project := range []string{"demo", "nosuch"} {
		response := call(t, router, "bob", http.MethodPost, "/api/copilot/conversations",
			`{"project":"`+project+`","mode":"default"}`)
		var body struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(response.Body.Bytes(), &body)
		if response.Code != http.StatusForbidden || body.Code != "PROJECT_ACCESS_DENIED" {
			t.Fatalf("bob pinning a conversation to %s = %d %s", project, response.Code, response.Body)
		}
		answers = append(answers, response.Body.String())
	}
	if answers[0] != answers[1] {
		t.Fatalf("a restricted and a missing project answered differently: %q vs %q", answers[0], answers[1])
	}
	if response := call(t, router, "alice", http.MethodPost, "/api/copilot/conversations",
		`{"project":"demo","mode":"default"}`); response.Code != http.StatusCreated {
		t.Fatalf("alice on demo = %d %s", response.Code, response.Body)
	}
}
