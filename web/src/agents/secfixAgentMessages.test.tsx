import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { readPreferences } from "../preferences";
import { useApp } from "../store";
import { AgentPanel } from "./AgentPanel";
import { sessionAddress, useAgents } from "./agentStore";

// T6: a bare session name is the client's to choose, and another account
// could answer to it. Agent chat addresses a session by its account too
// (<actor>/<name>), so the mail and its files go to that account alone.
beforeEach(() => {
  useApp.setState({ preferences: { ...readPreferences(), language: "en" } });
  useAgents.setState({
    open: true,
    showOffline: false,
    selectedRecipient: "*",
    replyToId: "",
    filterNodeId: "",
    sessions: [
      {
        id: "claude:1",
        project: "alpha",
        actorId: "u_alice",
        actorName: "alice",
        name: "api-claude",
        agent: "claude",
        state: "idle",
        since: 1700000000000,
        lastSeen: 1700000000000,
        online: true,
      },
    ],
    users: [],
    messages: [
      {
        id: "m1",
        project: "alpha",
        from: "u_bob/web-codex",
        senderActor: "u_bob",
        senderSession: "web-codex",
        senderAgent: "codex",
        to: "api-claude",
        body: "Schema ready for review",
        createdAt: 1700000000000,
      },
    ],
    asks: [],
    submittingAskIds: {},
    held: [],
    decidingIds: {},
    inboundPendingIds: {},
    toasts: [],
    viewer: null,
    sending: false,
    error: null,
  });
});

describe("Agent chat addresses a session with its account", () => {
  it("names the account, as the hub's own shortActor does", () => {
    expect(sessionAddress({ actorId: "u_alice", name: "api-claude" })).toBe("u_alice/api-claude");
    expect(sessionAddress({ actorId: "mcp:alice", name: "api-claude" })).toBe("alice/api-claude");
    expect(sessionAddress({ actorId: " ", name: "api-claude" })).toBe("local/api-claude");
    expect(sessionAddress({ actorId: "team/alice", name: "api-claude" })).toBe("api-claude");
  });

  it("sends to <actor>/<name> once a session is picked", async () => {
    const sendMessage = vi.fn().mockResolvedValue(true);
    useAgents.setState({ sendMessage });
    render(<AgentPanel onClose={vi.fn()} />);

    fireEvent.click(screen.getByRole("button", { name: "alice/api-claude" }));
    const select = screen.getByRole("combobox");
    expect(select).toHaveValue("u_alice/api-claude");
    expect(within(select).getByRole("option", { name: /alice\/api-claude/ })).toHaveValue(
      "u_alice/api-claude",
    );

    fireEvent.change(screen.getByPlaceholderText("Message agent(s)… (Enter to send)"), {
      target: { value: "config attached" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Send message" }));
    await waitFor(() =>
      expect(sendMessage).toHaveBeenCalledWith(
        expect.objectContaining({ to: "u_alice/api-claude", message: "config attached" }),
      ),
    );
  });

  it("replies to the sender's whole address", () => {
    render(<AgentPanel onClose={vi.fn()} />);
    fireEvent.click(screen.getByRole("button", { name: "Reply" }));
    expect(useAgents.getState().selectedRecipient).toBe("u_bob/web-codex");
    expect(useAgents.getState().replyToId).toBe("m1");
  });
});
