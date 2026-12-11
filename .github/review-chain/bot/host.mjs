// How the bot reaches the world: GitHub through the `gh` CLI (so it never
// handles a token itself), the repository through git, and the agent CLIs
// through bot/agents.mjs. bot/core.mjs decides what to do with them.

import { spawn } from "node:child_process";
import { closeSync, openSync } from "node:fs";
import { appendFile, mkdir, mkdtemp, readFile, readdir, rename, rm, stat, truncate, unlink } from "node:fs/promises";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

import { githubApi } from "../ci.mjs";
import { detectAgents, runAgent, start } from "./agents.mjs";

const here = dirname(fileURLToPath(import.meta.url));
const BASE = "https://api.github.com";
const GIT_TIMEOUT = 5 * 60_000;
const PASSING = new Set(["success", "neutral", "skipped"]);

const lastLines = (text, lines = 3) => String(text).trim().split(/\r?\n/).slice(-lines).join(" | ").slice(0, 400);

/** Runs a program and returns its stdout; throws with the end of its stderr when it fails. */
async function must(file, args, options = {}) {
  const result = await start({ file, args, env: process.env, timeoutMs: GIT_TIMEOUT, ...options });
  if (result.timedOut) throw new Error(`${file} ${args[0]}: timed out`);
  if (result.code !== 0) throw new Error(`${file} ${args[0]}: ${lastLines(result.stderr) || `exit ${result.code}`}`);
  return result.stdout;
}

/** Runs a program with its stdout written straight to a file. */
function toFile(file, args, path, cwd) {
  return new Promise((resolve, reject) => {
    const fd = openSync(path, "w");
    const child = spawn(file, args, { cwd, stdio: ["ignore", fd, "pipe"] });
    let stderr = "";
    child.stderr.on("data", (chunk) => (stderr += chunk));
    child.on("error", (err) => (closeSync(fd), reject(err)));
    child.on("close", (code) => {
      closeSync(fd);
      if (code === 0) resolve();
      else reject(new Error(`${file} ${args[0]}: ${lastLines(stderr) || `exit ${code}`}`));
    });
  });
}

/** git archive of a commit, unpacked into dir: plain files, no .git, no hooks run. */
function exportTree(cwd, commit, dir) {
  return new Promise((resolve, reject) => {
    const archive = spawn("git", ["archive", "--format=tar", commit], { cwd, stdio: ["ignore", "pipe", "pipe"] });
    const unpack = spawn("tar", ["-x", "-C", dir], { stdio: ["pipe", "ignore", "pipe"] });
    let stderr = "";
    let left = 2;
    let failed = false;
    const done = (who) => (code) => {
      if (code !== 0 && !failed) {
        failed = true;
        reject(new Error(`${who}: ${lastLines(stderr) || `exit ${code}`}`));
      }
      left -= 1;
      if (left === 0 && !failed) resolve();
    };
    archive.stderr.on("data", (chunk) => (stderr += chunk));
    unpack.stderr.on("data", (chunk) => (stderr += chunk));
    archive.on("error", reject);
    unpack.on("error", reject);
    unpack.stdin.on("error", () => {});
    archive.stdout.pipe(unpack.stdin);
    archive.on("close", done("git archive"));
    unpack.on("close", done("tar"));
  });
}

/** Deletes every symlink under dir: one could point at a file outside the folder the agent may read. */
async function dropSymlinks(dir) {
  let dropped = 0;
  for (const entry of await readdir(dir, { recursive: true, withFileTypes: true })) {
    if (!entry.isSymbolicLink()) continue;
    await unlink(join(entry.parentPath ?? entry.path, entry.name));
    dropped += 1;
  }
  return dropped;
}

// What an agent CLI loads as its own instructions, tools or settings when it
// meets them in a folder it reads (Claude Code picks up a CLAUDE.md beside
// any file it opens). Names are compared in lower case: macOS's file system
// does not tell CLAUDE.md from claude.md.
const AGENT_FILES = new Set([
  "claude.md", "claude.local.md", "agents.md", "agents.override.md", "gemini.md", ".mcp.json",
  "opencode.json", "opencode.jsonc", ".cursorrules",
  ".claude", ".codex", ".opencode", ".agents", "_agents", ".agent", ".gemini", ".cursor",
]);
export const PR_COPY = ".pr-copy";

/**
 * Renames every agent instruction or settings file under dir to <name>.pr-copy,
 * so the reviewer can still read what the pull request brings and no agent
 * CLI takes it for its own configuration.
 */
async function shelveAgentFiles(dir) {
  const found = [];
  for (const entry of await readdir(dir, { recursive: true, withFileTypes: true })) {
    if (AGENT_FILES.has(entry.name.toLowerCase())) found.push(join(entry.parentPath ?? entry.path, entry.name));
  }
  // Deepest first, so renaming a folder does not move a path still to be renamed.
  found.sort((a, b) => b.length - a.length);
  for (const path of found) await rename(path, path + PR_COPY);
  return found.length;
}

/** A commit's check runs as one word: success, pending or failure. Only all-finished-well is success. */
export function summarizeChecks(runs) {
  if (runs.length === 0) return { state: "pending", detail: "no checks have run" };
  const names = (list) => list.map((r) => r.name).slice(0, 4).join(", ");
  const failed = runs.filter((r) => r.status === "completed" && !PASSING.has(r.conclusion));
  if (failed.length > 0) return { state: "failure", detail: names(failed) };
  const running = runs.filter((r) => r.status !== "completed");
  if (running.length > 0) return { state: "pending", detail: names(running) };
  return { state: "success", detail: "" };
}

/** A fetch that goes through `gh api`, for ci.mjs's reader. */
function ghFetch(cwd) {
  return async (url) => {
    const result = await start({
      file: "gh",
      args: ["api", url.slice(BASE.length + 1), "-H", "X-GitHub-Api-Version: 2022-11-28"],
      cwd,
      env: process.env,
      timeoutMs: 60_000,
    });
    return {
      ok: result.code === 0,
      status: result.code === 0 ? 200 : /HTTP (\d{3})/.exec(result.stderr)?.[1] ?? "error",
      statusText: lastLines(result.stderr, 1),
      json: async () => JSON.parse(result.stdout),
    };
  };
}

/** The host for a checkout at cwd of the repository the bot works on. */
export function realHost({ cwd = process.cwd() } = {}) {
  const gh = (args, options) => must("gh", args, { cwd, timeoutMs: 60_000, ...options });
  const git = (args, options) => must("git", args, { cwd, ...options });
  let repoInfo;
  let viewerLogin;
  let api;

  const host = {
    async repo() {
      if (!repoInfo) {
        const raw = JSON.parse(await gh(["repo", "view", "--json", "nameWithOwner,defaultBranchRef,owner,url"]));
        repoInfo = { nameWithOwner: raw.nameWithOwner, owner: raw.owner.login, defaultBranch: raw.defaultBranchRef.name, url: raw.url };
      }
      return repoInfo;
    },
    async viewer() {
      viewerLogin ??= (await gh(["api", "user", "--jq", ".login"])).trim();
      return viewerLogin;
    },
    get api() {
      if (!api) throw new Error("call host.repo() first");
      return api;
    },
    /** A file of the default branch as text, or null when it is not there. */
    async fileAtDefault(path) {
      const repo = await host.repo();
      const result = await start({
        file: "gh",
        args: ["api", `repos/${repo.nameWithOwner}/contents/${path}?ref=${encodeURIComponent(repo.defaultBranch)}`, "-H", "Accept: application/vnd.github.raw+json"],
        cwd,
        env: process.env,
        timeoutMs: 60_000,
      });
      if (result.code === 0) return result.stdout;
      if (/HTTP 404/.test(result.stderr)) return null;
      throw new Error(`reading ${path} from the default branch: ${lastLines(result.stderr)}`);
    },
    promptTemplate: () => readFile(join(here, "prompt.md"), "utf8"),
    async openPulls() {
      const repo = await host.repo();
      const list = JSON.parse(await gh(["api", `repos/${repo.nameWithOwner}/pulls?state=open&per_page=100`]));
      return list.sort((a, b) => a.number - b.number);
    },
    async commitMessages(number) {
      const repo = await host.repo();
      const list = JSON.parse(await gh(["api", `repos/${repo.nameWithOwner}/pulls/${number}/commits?per_page=100`]));
      return list.map((c) => c.commit?.message ?? "");
    },
    installedAgents: async () => (await detectAgents()).map((agent) => agent.id),
    runAgent,
    async postStatus(sha, status) {
      const repo = await host.repo();
      await gh(["api", "--method", "POST", `repos/${repo.nameWithOwner}/statuses/${sha}`, "--input", "-"], { input: JSON.stringify(status) });
    },
    /** Edits the caller's own comment that starts with marker, or adds one. */
    async upsertComment(number, marker, body) {
      const repo = await host.repo();
      const viewer = await host.viewer();
      const mine = (await host.api.comments(number)).find((c) => c.user?.login === viewer && String(c.body ?? "").startsWith(marker));
      const input = JSON.stringify({ body });
      if (mine) await gh(["api", "--method", "PATCH", `repos/${repo.nameWithOwner}/issues/comments/${mine.id}`, "--input", "-"], { input });
      else await gh(["api", "--method", "POST", `repos/${repo.nameWithOwner}/issues/${number}/comments`, "--input", "-"], { input });
    },
    async checks(sha) {
      const repo = await host.repo();
      return summarizeChecks(JSON.parse(await gh(["api", `repos/${repo.nameWithOwner}/commits/${sha}/check-runs?per_page=100`])).check_runs ?? []);
    },
    async merge(number, sha) {
      const repo = await host.repo();
      await gh(["pr", "merge", String(number), "--repo", repo.nameWithOwner, "--squash", "--match-head-commit", sha]);
    },
    /**
     * A scratch folder for one review: diff.patch and head/ (the pull
     * request's files, as plain files). The agent runs in the folder, not in
     * head/, and agent instruction files under head/ are renamed, so nothing
     * the pull request brings is read as the agent's own configuration.
     * Returns { dir, truncatedAt, cleanup }.
     */
    async workspace(pr, maxDiffBytes) {
      const repo = await host.repo();
      const dir = await mkdtemp(join(tmpdir(), "review-chain-"));
      const headRef = `refs/review-chain/pr-${pr.number}`;
      const baseRef = `refs/review-chain/base-${pr.number}`;
      const cleanup = async () => {
        await rm(dir, { recursive: true, force: true });
        for (const ref of [headRef, baseRef]) await git(["update-ref", "-d", ref]).catch(() => {});
      };
      try {
        await git(["fetch", "--quiet", "--no-tags", repo.url, `+refs/pull/${pr.number}/head:${headRef}`, `+refs/heads/${pr.base.ref}:${baseRef}`]);
        const head = (await git(["rev-parse", headRef])).trim();
        if (head !== pr.head.sha) throw new Error("the pull request moved on before it could be read");
        const mergeBase = (await git(["merge-base", baseRef, headRef])).trim();
        const patch = join(dir, "diff.patch");
        await toFile("git", ["diff", "--no-color", "--no-ext-diff", "--no-textconv", "-M", mergeBase, head], patch, cwd);
        let truncatedAt = 0;
        if ((await stat(patch)).size > maxDiffBytes) {
          await truncate(patch, maxDiffBytes);
          await appendFile(patch, "\n\n[the diff is cut here: it is larger than one review can read]\n");
          truncatedAt = maxDiffBytes;
        }
        await mkdir(join(dir, "head"));
        await exportTree(cwd, head, join(dir, "head"));
        await dropSymlinks(join(dir, "head"));
        await shelveAgentFiles(join(dir, "head"));
        return { dir, truncatedAt, cleanup };
      } catch (err) {
        await cleanup();
        throw err;
      }
    },
    /** The files the current branch changes against base: [{ path, status, additions, deletions }]. */
    async localChanges(base) {
      const mergeBase = (await git(["merge-base", base, "HEAD"])).trim();
      const names = (await git(["diff", "--no-renames", "--name-status", "-z", mergeBase, "HEAD"])).split("\0").filter(Boolean);
      const status = new Map();
      for (let i = 0; i + 1 < names.length; i += 2) status.set(names[i + 1], names[i]);
      const files = [];
      for (const entry of (await git(["diff", "--no-renames", "--numstat", "-z", mergeBase, "HEAD"])).split("\0").filter(Boolean)) {
        const [added, deleted, ...rest] = entry.split("\t");
        const path = rest.join("\t");
        const letter = status.get(path) ?? "M";
        files.push({
          path,
          status: letter === "A" ? "added" : letter === "D" ? "removed" : "modified",
          additions: Number(added) || 0,
          deletions: Number(deleted) || 0,
        });
      }
      return files;
    },
  };

  // The reader needs the repository's name, which gh has to be asked for first.
  const repoThenApi = host.repo;
  host.repo = async () => {
    const repo = await repoThenApi();
    api ??= githubApi({ repo: repo.nameWithOwner, token: null, fetchImpl: ghFetch(cwd), base: BASE });
    return repo;
  };
  return host;
}
