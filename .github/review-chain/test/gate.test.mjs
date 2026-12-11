import assert from "node:assert/strict";
import { test } from "node:test";

import { gate } from "../lib/gate.mjs";

const low = { tier: "low", autoEligible: true, reasons: ["2 files of docs"] };
const standard = { tier: "standard", autoEligible: false, reasons: ["3 files of ordinary code"] };
const human = { tier: "human", autoEligible: false, reasons: ["1 file in sign-in"] };
const main = { draft: false, baseIsDefault: true, below: null };
const g = (classification, extra = {}) =>
  gate({ mode: "enforce", classification, pr: main, review: { state: "none" }, approved: false, ...extra });

test("low risk with a passing AI review needs nobody", () => {
  const d = g(low, { review: { state: "pass" } });
  assert.equal(d.state, "success");
  assert.equal(d.merge, true);
  assert.equal(d.waitingOn, "nobody");
  assert.match(d.description, /No person needed/);
});

test("low risk waits for the AI review, and stops on its findings", () => {
  const waiting = g(low);
  assert.deepEqual([waiting.state, waiting.merge, waiting.waitingOn], ["pending", false, "review"]);
  const failed = g(low, { review: { state: "fail", summary: "2 important" } });
  assert.deepEqual([failed.state, failed.merge, failed.waitingOn], ["failure", false, "author"]);
  assert.match(failed.description, /2 important/);
});

test("anything else waits for the owner, whatever the AI review says", () => {
  for (const c of [standard, human]) {
    const d = g(c, { review: { state: "pass" } });
    assert.deepEqual([d.state, d.merge, d.waitingOn], ["pending", false, "owner"]);
    assert.match(d.description, /Needs the owner/);
  }
  assert.match(g(human).description, /1 file in sign-in/);
});

test("the owner's approval passes any change", () => {
  for (const c of [low, standard, human]) {
    const d = g(c, { approved: true, review: { state: "fail" } });
    assert.deepEqual([d.state, d.merge, d.waitingOn], ["success", true, "nobody"]);
    assert.match(d.description, /Approved by the owner/);
  }
});

test("a layer of a stack waits for the layer below it", () => {
  const d = g(low, { review: { state: "pass" }, pr: { draft: false, baseIsDefault: false, below: 12 } });
  assert.deepEqual([d.state, d.merge, d.waitingOn], ["pending", false, "stack"]);
  assert.match(d.description, /#12/);
  const unknown = g(low, { review: { state: "pass" }, pr: { draft: false, baseIsDefault: false, below: null } });
  assert.equal(unknown.state, "pending");
  assert.equal(unknown.merge, false);
});

test("a draft is not judged", () => {
  const d = g(low, { review: { state: "pass" }, pr: { ...main, draft: true } });
  assert.deepEqual([d.state, d.merge, d.waitingOn], ["pending", false, "author"]);
});

test("observe mode reports what would happen and merges nothing", () => {
  const would = gate({ mode: "observe", classification: low, pr: main, review: { state: "pass" }, approved: false });
  assert.equal(would.state, "success");
  assert.equal(would.merge, false);
  assert.match(would.description, /^\(observe\) /);
  assert.equal(would.would.state, "success");
  const held = gate({ mode: "observe", classification: human, pr: main, review: { state: "none" }, approved: false });
  assert.equal(held.state, "success", "an observing gate never holds a pull request");
  assert.equal(held.merge, false);
  assert.equal(held.would.state, "pending");
  assert.match(held.description, /^\(observe\) Would wait: needs the owner/i);
});

test("a description fits a commit status", () => {
  const long = { tier: "human", autoEligible: false, reasons: ["x".repeat(400)] };
  assert.ok(g(long).description.length <= 140);
});
