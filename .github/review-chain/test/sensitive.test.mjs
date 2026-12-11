import assert from "node:assert/strict";
import { existsSync, readFileSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

import { sensitiveDirs, sensitiveFiles, sensitivePath, testRunnerConfigs } from "../lib/sensitive.mjs";

const here = dirname(fileURLToPath(import.meta.url));
const goSource = resolve(here, "..", "..", "..", "internal", "runs", "sensitive.go");

test("CI, scripts, manifests, agent config and test-runner files are sensitive", () => {
  for (const p of [
    ".github/workflows/ci.yml",
    ".github/review-chain/policy.json",
    "scripts/install.sh",
    "web/package.json",
    "web/package-lock.json",
    "go.mod",
    "go.sum",
    "Dockerfile",
    "deploy/app.Dockerfile",
    ".gitattributes",
    ".gitignore",
    "web/vite.config.ts",
    "web/playwright.config.ts",
    "CLAUDE.md",
    "sub/AGENTS.md",
    "CLAUDE.local.md",
    "sub/AGENTS.override.md",
    "Gemini.Local.MD",
    ".codex/config.toml",
    "web/.env.local",
    "requirements-dev.txt",
    "Makefile",
    "a/../.github/x",
    ".\\scripts\\dev.ps1",
  ]) {
    assert.ok(sensitivePath(p), `${p} should be sensitive`);
  }
});

test("ordinary source, docs and tests are not sensitive by name", () => {
  for (const p of [
    "",
    "internal/auth/login.go",
    "internal/runs/sensitive.go",
    "docs/usage.md",
    "README.md",
    "web/src/i18n.ts",
    "web/src/runs/Card.test.tsx",
    "internal/store/store_test.go",
    "myscripts/x.sh",
    "docs/github/notes.md",
  ]) {
    assert.ok(!sensitivePath(p), `${p} should not be sensitive`);
  }
});

// The list is the product's: the autopilot holds an unattended merge on the
// same names. Where the Go source is present, the two must say the same.
test("the names are the ones internal/runs/sensitive.go lists", { skip: !existsSync(goSource) }, () => {
  const go = readFileSync(goSource, "utf8");
  const strings = (block) => [...block.matchAll(/"((?:[^"\\]|\\.)*)"/g)].map((m) => m[1]);
  const block = (name, open, close) => {
    const start = go.indexOf(`var ${name} = ${open}`);
    assert.notEqual(start, -1, `${name} not found in sensitive.go`);
    // Comments in the block may quote words; the names are what is outside them.
    return go
      .slice(start, go.indexOf(`\n${close}`, start))
      .split("\n")
      .map((line) => line.replace(/\/\/.*$/, ""))
      .join("\n");
  };
  assert.deepEqual([...sensitiveDirs].sort(), strings(block("sensitiveDirs", "[]string{", "}")).sort());
  assert.deepEqual([...sensitiveFiles].sort(), strings(block("sensitiveFiles", "map[string]bool{", "}")).sort());
  assert.deepEqual([...testRunnerConfigs].sort(), strings(block("testRunnerConfigs", "[]string{", "}")).sort());
});

test("a document that only mentions an agent in its name is a document", () => {
  for (const p of ["docs/claude-usage.md", "docs/agents-guide.md", "claudette.md", "docs/gemini_notes.md", "claude.local.txt"]) {
    assert.ok(!sensitivePath(p), `${p} should not be sensitive`);
  }
});
