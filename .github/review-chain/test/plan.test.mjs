import assert from "node:assert/strict";
import { test } from "node:test";

import { classify } from "../lib/classify.mjs";
import { renderPlan, splitPlan } from "../lib/plan.mjs";
import { parsePolicy } from "../lib/policy.mjs";

const policy = parsePolicy(
  JSON.stringify({
    version: 1,
    mode: "observe",
    owners: ["owner"],
    human: [{ name: "sign-in", paths: ["internal/auth/**"] }],
    low: [
      { name: "docs", paths: ["docs/**"], deletable: true },
      { name: "tests", paths: ["**/*_test.go"] },
    ],
    limits: { lowMaxLines: 100, lowMaxFiles: 40 },
  }),
);
const file = (path, additions, deletions = 0) => ({ path, status: "modified", additions, deletions });
const mixed = () =>
  classify(
    {
      files: [
        file("docs/usage.md", 40),
        file("docs/install.md", 20),
        file("internal/engine/node_test.go", 150),
        file("internal/engine/node.go", 30, 10),
        file("internal/auth/login.go", 5, 5),
      ],
      pr: { author: "owner", isFork: false },
    },
    policy,
  );

test("a mixed change splits into layers, and only some need the owner", () => {
  const plan = splitPlan(mixed(), policy);
  assert.deepEqual(
    plan.layers.map((l) => [l.tier, l.name, l.files, l.lines, l.needsOwner, l.parts]),
    [
      // Low risk by path, but over the size one pull request may skip a person for: cut again.
      ["low", "tests", 1, 150, false, 2],
      ["low", "docs", 2, 60, false, 1],
      ["standard", "ordinary code", 1, 40, true, 1],
      ["human", "sign-in", 1, 10, true, 1],
    ],
  );
  assert.match(plan.layers[0].note, /about 2 layers/);
  assert.equal(plan.totalLines, 260);
  assert.equal(plan.ownerLines, 50);
  assert.equal(plan.autoLines, 210);
});

test("the plan reads as steps a person or an agent can follow", () => {
  const out = renderPlan(splitPlan(mixed(), policy), { base: "main" });
  assert.match(out, /1\. tests/);
  assert.match(out, /4\. sign-in/);
  assert.match(out, /the owner reads 50 of 260 changed lines \(19%\)/);
  assert.match(out, /gh stack init/);
  assert.match(out, /docs\/usage\.md/);
});

test("a change that is all one kind needs no split", () => {
  const c = classify({ files: [file("docs/usage.md", 4)], pr: { author: "owner", isFork: false } }, policy);
  const plan = splitPlan(c, policy);
  assert.equal(plan.layers.length, 1);
  assert.match(renderPlan(plan, { base: "main" }), /nothing to split/i);
});

test("a low-risk layer that removes a file its rule keeps is the owner's", () => {
  const c = classify(
    {
      files: [{ path: "internal/engine/old_test.go", status: "removed", additions: 0, deletions: 30 }, file("docs/usage.md", 10), file("internal/engine/node.go", 5)],
      pr: { author: "owner", isFork: false },
    },
    policy,
  );
  const plan = splitPlan(c, policy);
  assert.deepEqual(
    plan.layers.map((l) => [l.name, l.needsOwner]),
    [
      ["docs", false],
      ["tests", true],
      ["ordinary code", true],
    ],
  );
  assert.match(plan.layers[1].note, /removes or renames 1 file/);
  assert.equal(plan.ownerLines, 35);
  assert.match(renderPlan(plan, { base: "main" }), /2\. tests  \[low risk · 1 file · 30 lines · the owner reads it\]/);
});
