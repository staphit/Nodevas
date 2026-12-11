import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

import { classify, classifyFile } from "../lib/classify.mjs";
import { parsePolicy } from "../lib/policy.mjs";

const here = dirname(fileURLToPath(import.meta.url));
const repoPolicy = () => parsePolicy(readFileSync(resolve(here, "..", "policy.json"), "utf8"));

const raw = {
  version: 1,
  mode: "enforce",
  owners: ["Owner"],
  human: [{ name: "sign-in", paths: ["internal/auth/**"] }],
  low: [
    { name: "docs", paths: ["docs/**", "**/*.md"], deletable: true },
    { name: "tests", paths: ["**/*_test.go"] },
  ],
  limits: { lowMaxLines: 100, lowMaxFiles: 3, standardAutoMaxLines: 0 },
};
const policy = parsePolicy(JSON.stringify(raw));

const file = (path, extra = {}) => ({ path, status: "modified", additions: 5, deletions: 1, ...extra });
const owner = { author: "owner", isFork: false };
const run = (files, pr = owner, p = policy, truncated = false) => classify({ files, pr, truncated }, p);

test("a file takes the strictest rule that matches it", () => {
  assert.equal(classifyFile("docs/usage.md", policy).tier, "low");
  assert.equal(classifyFile("docs/usage.md", policy).group, "docs");
  assert.equal(classifyFile("internal/engine/node.go", policy).tier, "standard");
  assert.equal(classifyFile("internal/auth/login.go", policy).tier, "human");
  // A test or a doc inside a guarded folder is guarded too.
  assert.equal(classifyFile("internal/auth/login_test.go", policy).tier, "human");
  assert.equal(classifyFile("internal/auth/README.md", policy).tier, "human");
  // The built-in names win over every low rule.
  assert.equal(classifyFile(".github/review-chain/README.md", policy).tier, "human");
  assert.equal(classifyFile("CLAUDE.md", policy).tier, "human");
  // Other spellings of an agent's instructions are not documentation either.
  assert.equal(classifyFile("CLAUDE.local.md", policy).tier, "human");
  assert.equal(classifyFile("sub/AGENTS.override.md", policy).tier, "human");
  assert.equal(classifyFile("go.mod", policy).tier, "human");
});

test("docs and tests alone are low risk and need nobody", () => {
  const c = run([file("docs/usage.md"), file("internal/engine/node_test.go")]);
  assert.equal(c.tier, "low");
  assert.equal(c.autoEligible, true);
  assert.deepEqual(c.stats, { files: 2, lines: 12, additions: 10, deletions: 2 });
  assert.deepEqual(
    c.groups.map((g) => [g.tier, g.name, g.files, g.lines]),
    [
      ["low", "docs", 1, 6],
      ["low", "tests", 1, 6],
    ],
  );
});

test("the riskiest file decides, and the reasons say which rule", () => {
  const c = run([file("docs/usage.md"), file("internal/engine/node.go"), file("internal/auth/login.go")]);
  assert.equal(c.tier, "human");
  assert.equal(c.autoEligible, false);
  assert.match(c.reasons[0], /1 file in sign-in/);
  const standard = run([file("docs/usage.md"), file("internal/engine/node.go")]);
  assert.equal(standard.tier, "standard");
  assert.equal(standard.autoEligible, false);
  assert.match(standard.reasons[0], /1 file of ordinary code/);
});

test("a rename counts by its old path too", () => {
  const c = run([file("docs/login.md", { status: "renamed", previousPath: "internal/auth/login.go" })]);
  assert.equal(c.tier, "human");
});

test("a low-risk change that is too large needs a person", () => {
  const lines = run([file("docs/a.md", { additions: 90, deletions: 20 })]);
  assert.equal(lines.tier, "standard");
  assert.match(lines.reasons[0], /110 changed lines/);
  const many = run([file("docs/a.md"), file("docs/b.md"), file("docs/c.md"), file("docs/d.md")]);
  assert.equal(many.tier, "standard");
  assert.match(many.reasons[0], /4 files/);
});

test("removing or renaming a test needs a person; removing a doc does not", () => {
  const removed = run([file("internal/engine/node_test.go", { status: "removed" })]);
  assert.equal(removed.tier, "standard");
  assert.match(removed.reasons[0], /removes or renames/);
  const renamed = run([file("internal/b_test.go", { status: "renamed", previousPath: "internal/a_test.go" })]);
  assert.equal(renamed.tier, "standard");
  assert.equal(run([file("docs/old.md", { status: "removed" })]).tier, "low");
});

test("a test cannot leave by being renamed into a rule that lets files go", () => {
  // Both rules are low risk, and only docs may lose a file unasked.
  const moved = run([file("docs/node.md", { status: "renamed", previousPath: "internal/engine/node_test.go" })]);
  assert.equal(moved.tier, "standard");
  assert.equal(moved.autoEligible, false);
  assert.match(moved.reasons[0], /removes or renames 1 file: internal\/engine\/node_test\.go/);
  assert.deepEqual(moved.groups.map((g) => [g.name, g.guarded]), [["docs", 1]]);
  // A doc that only changes its name is still nobody's business.
  assert.equal(run([file("docs/new.md", { status: "renamed", previousPath: "docs/old.md" })]).tier, "low");
});

test("removing a test holds back a small ordinary change too", () => {
  const p = parsePolicy(JSON.stringify({ ...raw, limits: { ...raw.limits, standardAutoMaxLines: 50 } }));
  const mixed = run([file("internal/engine/node.go"), file("internal/engine/node_test.go", { status: "removed" })], owner, p);
  assert.equal(mixed.tier, "standard");
  assert.equal(mixed.autoEligible, false);
  assert.ok(mixed.reasons.some((r) => /removes or renames 1 file/.test(r)));
  // Without the removal the same change needs nobody, and removing ordinary code is an ordinary change.
  assert.equal(run([file("internal/engine/node.go"), file("internal/engine/node_test.go")], owner, p).autoEligible, true);
  assert.equal(run([file("internal/engine/old.go", { status: "removed" })], owner, p).autoEligible, true);
  // A guarded folder's own reasons are not crowded out by it.
  const guardedToo = run([file("internal/auth/login.go"), file("internal/engine/node_test.go", { status: "removed" })], owner, p);
  assert.deepEqual([guardedToo.tier, guardedToo.reasons.length], ["human", 1]);
});

test("only an owner's own branch can skip a person", () => {
  const stranger = run([file("docs/a.md")], { author: "someone", isFork: false });
  assert.equal(stranger.tier, "human");
  assert.match(stranger.reasons[0], /not one of the owners/);
  const fork = run([file("docs/a.md")], { author: "owner", isFork: true });
  assert.equal(fork.tier, "human");
  assert.match(fork.reasons[0], /fork/);
});

test("a file list that is empty or cut short needs a person", () => {
  assert.equal(run([]).tier, "human");
  const cut = run([file("docs/a.md")], owner, policy, true);
  assert.equal(cut.tier, "human");
  assert.match(cut.reasons[0], /could not be read in full/);
});

test("small ordinary changes skip a person only when the policy says so", () => {
  const p = parsePolicy(JSON.stringify({ ...raw, limits: { ...raw.limits, standardAutoMaxLines: 20 } }));
  assert.equal(run([file("internal/engine/node.go")], owner, p).autoEligible, true);
  assert.equal(run([file("internal/engine/node.go", { additions: 30 })], owner, p).autoEligible, false);
  assert.equal(run([file("internal/engine/node.go")]).autoEligible, false);
  // Never for a guarded file, however small.
  assert.equal(run([file("internal/auth/login.go")], owner, p).autoEligible, false);
});

test("this repository's policy guards what it should", () => {
  const p = repoPolicy();
  const tier = (path) => classifyFile(path, p).tier;
  for (const path of [
    "internal/auth/login.go",
    "internal/db/postgres.go",
    "internal/embeddedpg/manifest.go",
    "internal/runner/jobs.go",
    "internal/runner/jobs_test.go",
    "internal/server/routes.go",
    "internal/autopilot/merge.go",
    "internal/runs/sensitive.go",
    "cmd/nodevas/serve.go",
    "desktop/main.cjs",
    "desktop/scripts/release-workflows.test.mjs",
    "packaging/macos/build.sh",
    "VERSION",
    "LICENSE",
    "docs/code-signing-policy.md",
    "web/playwright.mobile.config.ts",
    "web/tsconfig.json",
    ".github/workflows/review-chain.yml",
    ".github/review-chain/policy.json",
    "REVIEW.md",
    "scripts/install.sh",
    "go.sum",
  ]) {
    assert.equal(tier(path), "human", path);
  }
  for (const path of [
    "docs/usage.md",
    "docs/screenshots/station-warroom.png",
    "README.zh-TW.md",
    "COPILOT.md",
    "internal/engine/state_test.go",
    "web/src/runs/RunCard.test.tsx",
    "web/src/i18n.ts",
    "web/src/styles/app.css",
    "demo/daily-work-schedule/graph.yaml",
  ]) {
    assert.equal(tier(path), "low", path);
  }
  for (const path of [
    "internal/engine/state.go",
    "internal/httpapi/copilot/drafts.go",
    "web/src/runs/RunCard.tsx",
    "web/e2e/runs.spec.ts",
    "testdata/role_routes.json",
  ]) {
    assert.equal(tier(path), "standard", path);
  }
  assert.equal(p.mode, "observe", "the chain starts by observing");
});
