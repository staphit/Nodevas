// Paths an unattended merge must not change: CI and hooks, manifests and
// lockfiles, container, build and test-runner files, scripts, git
// configuration, agent instructions and agent config.
//
// This is the product's own rule (internal/runs/sensitive.go, which the
// autopilot's merge hold and the staged pipeline's diff guard use), kept
// here name for name: test/sensitive.test.mjs fails when the two drift.
// agentInstructionFile, below, is the one thing this file adds to it.

export const sensitiveDirs = [
  ".github", ".gitlab", ".circleci", ".buildkite", ".husky", ".devcontainer",
  ".claude", ".cursor", ".vscode", "scripts",
  ".codex", ".gemini", ".agents", "_agents", ".agent", ".opencode",
];

export const sensitiveFiles = [
  // CI and hooks.
  ".gitlab-ci.yml", ".travis.yml", "azure-pipelines.yml", "jenkinsfile",
  "bitbucket-pipelines.yml", ".drone.yml", "appveyor.yml",
  ".pre-commit-config.yaml", ".pre-commit-config.yml", "lefthook.yml",
  // Containers.
  ".dockerignore", "compose.yaml", "compose.yml",
  // Build.
  "makefile", "gnumakefile", "justfile", "taskfile.yml",
  // Agent instructions, tools and config.
  "claude.md", "agents.md", "gemini.md", ".mcp.json",
  "opencode.json", "opencode.jsonc", "tui.json", "tui.jsonc",
  // JavaScript.
  "package.json", "package-lock.json", "npm-shrinkwrap.json", "yarn.lock",
  "pnpm-lock.yaml", "pnpm-workspace.yaml", "bun.lock", "bun.lockb",
  ".npmrc", ".yarnrc", ".yarnrc.yml", ".pnpmfile.cjs",
  // Go.
  "go.mod", "go.sum", "go.work", "go.work.sum",
  // Rust.
  "cargo.toml", "cargo.lock", "build.rs",
  // Python.
  "pyproject.toml", "poetry.lock", "uv.lock", "pipfile", "pipfile.lock",
  "setup.py", "setup.cfg", "tox.ini", "noxfile.py", "conftest.py",
  "pytest.ini",
  // Ruby, PHP, JVM, .NET.
  "gemfile", "gemfile.lock", "composer.json", "composer.lock",
  "pom.xml", "build.gradle", "build.gradle.kts", "settings.gradle",
  "settings.gradle.kts", "gradle-wrapper.properties", "nuget.config",
  "directory.build.props", "directory.build.targets", "packages.lock.json",
];

export const testRunnerConfigs = [
  "vitest.config.", "vitest.workspace.", "vite.config.", "jest.config.", "playwright.config.", "cypress.config.",
  "karma.conf.", ".mocharc", "phpunit.xml",
];

// The chain's own addition, on top of the product's list: other spellings of
// an agent's instruction file (CLAUDE.local.md, AGENTS.override.md). They end
// in .md, so a docs rule would let them through as documentation, and an
// agent could then rewrite its own instructions with nobody reading them.
export const agentInstructionFile = /^(claude|agents|gemini)(\.[a-z0-9_-]+)*\.md$/;

const files = new Set(sensitiveFiles);

/** POSIX path.Clean, for a relative path. */
function clean(p) {
  const out = [];
  for (const part of p.split("/")) {
    if (part === "" || part === ".") continue;
    if (part === ".." && out.length > 0 && out.at(-1) !== "..") out.pop();
    else out.push(part);
  }
  return out;
}

/** Whether a change to path p needs a person, whatever else the policy says. */
export function sensitivePath(p) {
  p = String(p).replaceAll("\\", "/").toLowerCase();
  if (p.startsWith("./")) p = p.slice(2);
  if (p === "") return false;
  const parts = clean(p);
  if (parts.length === 0) return false;
  if (parts.some((dir) => sensitiveDirs.includes(dir))) return true;
  const base = parts.at(-1);
  if (files.has(base)) return true;
  if (agentInstructionFile.test(base)) return true;
  if (base === ".env" || base.startsWith(".env.") || base === ".envrc") return true;
  if (base.startsWith(".git")) return true;
  if (
    base.startsWith("dockerfile") ||
    base.endsWith(".dockerfile") ||
    base.startsWith("docker-compose") ||
    base.startsWith("containerfile")
  ) {
    return true;
  }
  if (base.startsWith("requirements") && base.endsWith(".txt")) return true;
  return testRunnerConfigs.some((prefix) => base.startsWith(prefix));
}
