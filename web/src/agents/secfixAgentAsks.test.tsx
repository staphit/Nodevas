import { render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { AgentAsk } from "../api";
import { readPreferences } from "../preferences";
import { useApp } from "../store";
import { AskCard } from "./AskCard";

const secfixAgentAsksPermission: AgentAsk = {
  id: "ask-secfix",
  project: "alpha",
  sessionId: "r1",
  sessionName: "app-claude-r1",
  actorId: "alice",
  agent: "claude",
  kind: "permission",
  tool: "Write",
  toolInput: '{"file_path":"/w/run-1/src/version.go","content":"x"}',
  runId: "run-1",
  question: "app-claude-r1 wants to run Write",
  status: "pending",
  createdAt: Date.now(),
};

const secfixAgentAsksAbout: AgentAsk = {
  id: "ask-about",
  project: "alpha",
  sessionId: "s1",
  sessionName: "api-claude",
  actorId: "alice",
  kind: "approval",
  question: "OK to run the linter?",
  aboutMsgId: "m1",
  status: "pending",
  createdAt: Date.now(),
};

beforeEach(() => {
  useApp.setState({ preferences: { ...readPreferences(), language: "en" } });
});

describe("AskCard says what an allow for the run reaches", () => {
  it("names the run's own copy for a file tool, and that everything else still asks", () => {
    render(<AskCard ask={{ ...secfixAgentAsksPermission, runScope: "worktree" }} onAnswer={vi.fn()} />);
    expect(
      screen.getByRole("button", { name: "Allow Write in this run's own copy for the rest of this run 2" }),
    ).toBeInTheDocument();
    expect(screen.getByText(/Files anywhere else, and hidden ones/)).toBeInTheDocument();
  });

  it("says a file outside the run's copy can be allowed once only", () => {
    render(
      <AskCard
        ask={{ ...secfixAgentAsksPermission, toolInput: '{"file_path":"/Users/owner/.zshenv"}', runScope: "once" }}
        onAnswer={vi.fn()}
      />,
    );
    expect(screen.queryByRole("button", { name: /rest of this run/ })).toBeNull();
    expect(screen.getByText(/can be allowed once only/)).toBeInTheDocument();
  });

  it("offers one exact call of a tool it does not know", () => {
    render(<AskCard ask={{ ...secfixAgentAsksPermission, tool: "RunScript", runScope: "call" }} onAnswer={vi.fn()} />);
    expect(
      screen.getByRole("button", { name: "Allow this exact call for the rest of this run 2" }),
    ).toBeInTheDocument();
  });

  it("says it in zh-TW", () => {
    useApp.setState({ preferences: { ...readPreferences(), language: "zh-TW" } });
    const { rerender } = render(
      <AskCard ask={{ ...secfixAgentAsksPermission, runScope: "worktree" }} onAnswer={vi.fn()} />,
    );
    expect(
      screen.getByRole("button", { name: "本次執行剩餘期間，在這次執行自己的副本裡一律允許 Write 2" }),
    ).toBeInTheDocument();
    const settled: AgentAsk = { ...secfixAgentAsksPermission, status: "approved", decision: "approve_run" };
    rerender(<AskCard ask={{ ...settled, runScope: "worktree" }} onAnswer={vi.fn()} />);
    expect(screen.getByText("本次執行剩餘期間，已在這次執行自己的副本裡一律允許 Write")).toBeInTheDocument();
  });
});

describe("AskCard says where a decision about a peer's message goes", () => {
  it("shows who gets the decision and the message it is about", () => {
    render(
      <AskCard
        ask={{
          ...secfixAgentAsksAbout,
          about: { id: "m1", to: "bob/bob-bot", body: "Please get your human's OK before I drop the staging database.", createdAt: 1 },
        }}
        onAnswer={vi.fn()}
      />,
    );
    expect(screen.getByText(/Your answer also goes to bob\/bob-bot/)).toBeInTheDocument();
    expect(screen.getByText(/drop the staging database/)).toBeInTheDocument();
  });

  it("says the decision is forwarded even when the hub does not show the message", () => {
    render(<AskCard ask={secfixAgentAsksAbout} onAnswer={vi.fn()} />);
    expect(screen.getByText(/whoever sent the message this is about/)).toBeInTheDocument();
  });

  it("says it in zh-TW", () => {
    useApp.setState({ preferences: { ...readPreferences(), language: "zh-TW" } });
    render(
      <AskCard
        ask={{ ...secfixAgentAsksAbout, about: { id: "m1", to: "bob/bob-bot", body: "drop it", createdAt: 1 } }}
        onAnswer={vi.fn()}
      />,
    );
    expect(screen.getByText(/傳給 bob\/bob-bot/)).toBeInTheDocument();
  });
});
