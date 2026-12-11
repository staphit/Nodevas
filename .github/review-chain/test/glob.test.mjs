import assert from "node:assert/strict";
import { test } from "node:test";

import { globToRegExp, matches, matchesAny, normalize } from "../lib/glob.mjs";

test("** crosses folders, * does not", () => {
  assert.ok(matches("docs/**", "docs/a.md"));
  assert.ok(matches("docs/**", "docs/a/b/c.md"));
  assert.ok(!matches("docs/**", "docs"));
  assert.ok(!matches("docs/**", "mydocs/a.md"));
  assert.ok(matches("docs/*", "docs/a.md"));
  assert.ok(!matches("docs/*", "docs/a/b.md"));
});

test("**/ matches no folder at all", () => {
  assert.ok(matches("**/*.md", "README.md"));
  assert.ok(matches("**/*.md", "docs/deep/usage.md"));
  assert.ok(!matches("**/*.md", "README.mdx"));
  assert.ok(matches("**/*_test.go", "internal/auth/login_test.go"));
  assert.ok(matches("web/src/**/*.test.{ts,tsx}", "web/src/a.test.ts"));
  assert.ok(matches("web/src/**/*.test.{ts,tsx}", "web/src/runs/Card.test.tsx"));
  assert.ok(!matches("web/src/**/*.test.{ts,tsx}", "web/src/runs/Card.tsx"));
});

test("a root pattern does not reach into folders", () => {
  assert.ok(matches("*.md", "README.md"));
  assert.ok(!matches("*.md", "docs/README.md"));
  assert.ok(matches("VERSION", "VERSION"));
  assert.ok(!matches("VERSION", "x/VERSION"));
});

test("regular expression characters in a pattern are literal", () => {
  assert.ok(matches("web/src/i18n.ts", "web/src/i18n.ts"));
  assert.ok(!matches("web/src/i18n.ts", "web/src/i18nXts"));
  assert.ok(matches("a+b/(c)/[d].txt", "a+b/(c)/[d].txt"));
  assert.ok(matches("file?.txt", "file1.txt"));
  assert.ok(!matches("file?.txt", "file/.txt"));
});

test("a pattern that does not parse throws", () => {
  assert.throws(() => globToRegExp("docs/{a,b"), /unbalanced/);
  assert.throws(() => globToRegExp(""), /empty/);
});

test("matchesAny and normalize", () => {
  assert.ok(matchesAny(["a/**", "b/**"], "b/x"));
  assert.ok(!matchesAny([], "b/x"));
  assert.equal(normalize(".\\docs\\a.md"), "docs/a.md");
  assert.equal(normalize("./docs/a.md"), "docs/a.md");
  assert.equal(normalize("docs\\a.md"), "docs/a.md");
});
