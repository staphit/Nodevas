import { describe, expect, it } from "vitest";
import { analyzeGraph, isSettledStatus } from "./analysis";
import type { Graph, Status, StatusDefinition } from "./types";

// Mirrors internal/engine Settled: a lifecycle-state definition only ever
// describes a custom state. One named after a built-in status ("ready",
// "in_progress"…) must not turn that status into a finished one, or every
// untouched node would release whatever depends on it.
function namedAfter(status: string): StatusDefinition {
  return {
    id: status,
    label: "Queued",
    color: "#888888",
    shape: "circle",
    settled: true,
  } as unknown as StatusDefinition;
}

describe("a definition named after a built-in status", () => {
  it("does not make that status settled", () => {
    for (const status of ["ready", "started", "in_progress", "failed"] as Status[]) {
      expect(isSettledStatus(status, [namedAfter(status)])).toBe(false);
    }
  });

  it("does not release a node whose prerequisite is untouched", () => {
    const graph: Graph = {
      version: 1,
      nodes: [{ id: "a" }, { id: "b", requires: "a" }],
      edges: [{ from: "a", to: "b" }],
      ui: { customStatuses: [namedAfter("ready")] },
    };
    const analysis = analyzeGraph(graph, {}, new Date("2026-01-01T00:00:00"));
    expect(analysis.blocked.get("b")).toEqual(["a"]);
  });

  it("leaves a settled custom state finished", () => {
    const custom: StatusDefinition = {
      id: "custom-status-reviewed",
      label: "Reviewed",
      color: "#888888",
      shape: "circle",
      settled: true,
    };
    expect(isSettledStatus(custom.id, [custom])).toBe(true);
  });
});
