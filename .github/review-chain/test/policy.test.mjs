import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";

import { DEFAULT_POLICY, parsePolicy } from "../lib/policy.mjs";

const minimal = { version: 1, mode: "observe", owners: ["me"] };
const parse = (extra) => parsePolicy(JSON.stringify({ ...minimal, ...extra }));

test("a minimal policy gets the defaults", () => {
  const p = parse({});
  assert.equal(p.mode, "observe");
  assert.deepEqual(p.owners, ["me"]);
  assert.deepEqual(p.human, []);
  assert.deepEqual(p.low, []);
  assert.deepEqual(p.limits, { lowMaxLines: 800, lowMaxFiles: 40, standardAutoMaxLines: 0 });
  assert.deepEqual(p.review.agents, ["claude", "codex", "opencode"]);
  assert.equal(p.review.timeoutMinutes, 20);
});

test("a typo refuses the whole policy", () => {
  assert.throws(() => parsePolicy("{"), /not valid JSON/);
  assert.throws(() => parse({ version: 2 }), /version/);
  assert.throws(() => parse({ mode: "live" }), /mode/);
  assert.throws(() => parse({ owners: [] }), /owners/);
  assert.throws(() => parse({ mod: "enforce" }), /unknown key "mod"/);
  assert.throws(() => parse({ low: [{ name: "docs", path: ["docs/**"] }] }), /unknown key "path"/);
  assert.throws(() => parse({ low: [{ name: "docs", paths: [] }] }), /paths/);
  assert.throws(() => parse({ human: [{ name: "x", paths: ["a/{b"] }] }), /unbalanced/);
  assert.throws(() => parse({ limits: { lowMaxLines: -1 } }), /lowMaxLines/);
  assert.throws(() => parse({ limits: { lowMaxLine: 10 } }), /unknown key "lowMaxLine"/);
  assert.throws(() => parse({ review: { agents: ["gpt"] } }), /agents/);
});

test("the fallback policy for a repository without one only observes", () => {
  assert.equal(DEFAULT_POLICY.mode, "observe");
  assert.deepEqual(DEFAULT_POLICY.owners, []);
  assert.ok(DEFAULT_POLICY.low.some((g) => g.name === "docs"));
});

test("this repository's reviews cost nothing unless the owner says otherwise", () => {
  const own = parsePolicy(readFileSync(new URL("../policy.json", import.meta.url), "utf8"));
  // One agent, with its model pinned: left to itself, a CLI uses whatever model the machine is set up for.
  assert.deepEqual(own.review.agents, ["opencode"]);
  assert.deepEqual(own.review.models, { opencode: "opencode/deepseek-v4.1-flash-free" });
  // Measured: about a quarter of an hour for a 70-line change.
  assert.ok(own.review.timeoutMinutes >= 30);
});
