// The AI review: the prompt it is asked with, how its answer is read, and the
// comment it leaves. An agent's answer is text from a model that has just read
// a stranger's diff: every field is checked, everything shown is escaped, and
// the findings decide the outcome, not the verdict the agent wrote down.

import { AGENTS } from "./agents.mjs";
import { plain } from "../lib/render.mjs";

export const REVIEW_MARKER = "<!-- review-chain:ai-review -->";

const SEVERITIES = ["important", "nit", "pre_existing"];
const MAX_FINDINGS = 50;

// What an agent that stopped without its answer is told, once, in the same session.
export const NUDGE =
  "You have not given your answer yet. Reply now with the one JSON object the review asked for (verdict, risk, summary, findings) and nothing else. Do not read any more files.";

// How much an object looks like the answer: a verdict of pass or fail beats a
// verdict of anything else (a model summing up its task repeats the template,
// "pass or fail" and all), which beats no verdict.
const likeness = (value) => (value.verdict === "pass" || value.verdict === "fail" ? 2 : "verdict" in value ? 1 : 0);

/** The JSON object in text that most looks like the answer (the last of them, when several do), or null. */
export function extractJson(text) {
  const s = String(text ?? "");
  let best = null;
  for (let start = s.indexOf("{"); start !== -1; start = s.indexOf("{", start + 1)) {
    let depth = 0;
    let inString = false;
    let escaped = false;
    for (let i = start; i < s.length; i += 1) {
      const c = s[i];
      if (inString) {
        if (escaped) escaped = false;
        else if (c === "\\") escaped = true;
        else if (c === '"') inString = false;
        continue;
      }
      if (c === '"') inString = true;
      else if (c === "{") depth += 1;
      else if (c === "}") {
        depth -= 1;
        if (depth === 0) {
          try {
            const value = JSON.parse(s.slice(start, i + 1));
            if (value && typeof value === "object" && !Array.isArray(value)) {
              if (best === null || likeness(value) >= likeness(best)) best = value;
              start = i; // skip what this object contains
            }
          } catch {
            // Not an object after all.
          }
          break;
        }
      }
    }
  }
  return best;
}

/** value as text of at most max characters; a cut shows as "…". */
const text = (value, max) => {
  const s = String(value ?? "");
  return s.length > max ? `${s.slice(0, max - 1).trimEnd()}…` : s;
};

/** An agent's answer, checked: { ok: true, verdict, risk, summary, findings } or { ok: false, error }. */
export function parseReview(answer) {
  const raw = extractJson(answer);
  const bad = (error) => ({ ok: false, error });
  if (!raw) return bad("the answer was not the JSON that was asked for");
  if (raw.verdict !== "pass" && raw.verdict !== "fail") return bad('the answer has no "verdict" of pass or fail');
  const list = raw.findings ?? [];
  if (!Array.isArray(list)) return bad('"findings" is not a list');
  const findings = list.slice(0, MAX_FINDINGS).map((f) => ({
    // A severity it made up counts as the worst one.
    severity: SEVERITIES.includes(f?.severity) ? f.severity : "important",
    file: text(f?.file, 300),
    line: Number.isInteger(f?.line) && f.line > 0 ? f.line : null,
    title: text(f?.title, 200),
    detail: text(f?.detail, 1500),
  }));
  return {
    ok: true,
    verdict: raw.verdict,
    risk: raw.risk === "higher" ? "higher" : "as_classified",
    summary: text(raw.summary, 600),
    findings,
    more: Math.max(0, list.length - MAX_FINDINGS),
  };
}

const count = (n, one) => `${n} ${one}${n === 1 ? "" : "s"}`;

/**
 * What a review comes to: { state: "pass" | "fail", description }.
 * parsed: parseReview()'s result, or null when the agent never answered
 * (error says why). truncated: the agent was shown only part of the diff.
 */
export function outcomeOf(parsed, { truncated = false, error } = {}) {
  if (!parsed) return { state: "fail", description: `no review: ${error ?? "the agent did not answer"}` };
  if (!parsed.ok) return { state: "fail", description: `no review: ${parsed.error}` };
  if (truncated) return { state: "fail", description: "too large to review in one pass" };
  const important = parsed.findings.filter((f) => f.severity === "important").length;
  const nits = parsed.findings.filter((f) => f.severity === "nit").length;
  const counts = [important && count(important, "important"), nits && count(nits, "nit")].filter(Boolean).join(", ");
  if (important > 0) return { state: "fail", description: counts };
  if (parsed.risk === "higher") return { state: "fail", description: "riskier than its paths suggest: the owner should read it" };
  if (parsed.verdict !== "pass") return { state: "fail", description: counts ? `asks for changes (${counts})` : "asks for changes" };
  return { state: "pass", description: counts || "no findings" };
}

/** The prompt, from the template and what is known of the pull request. Placeholders are filled once. */
export function buildPrompt({ template, pr, classification, rules, truncatedAt }) {
  const values = {
    number: String(pr.number),
    title: String(pr.title ?? "").replace(/\s+/g, " ").slice(0, 200),
    tier: classification.tier,
    reasons: classification.reasons.slice(0, 4).join("; ") || "no rule matched",
    rules: rules?.trim()
      ? `Rules of this repository (from REVIEW.md on its default branch):\n\n${rules.trim()}`
      : "This repository has no REVIEW.md: use your judgement.",
    incomplete: truncatedAt
      ? `diff.patch was cut at ${truncatedAt.toLocaleString("en-US")} bytes, so you cannot see the whole change: say so in the summary and answer with verdict "fail".`
      : "",
  };
  return template.replace(/\{\{(\w+)\}\}/g, (whole, key) => (key in values ? values[key] : whole));
}

const SEVERITY_LABEL = { important: "Important", nit: "Nit", pre_existing: "Pre-existing" };

/** The comment the bot leaves (and edits in place) for one review. */
export function renderReview({ agent, model, sha, parsed, outcome, sameAsAuthor = false, truncated = false }) {
  const label = AGENTS[agent]?.label ?? agent;
  const lines = [REVIEW_MARKER, `### AI review: ${outcome.state === "pass" ? "passed" : "asks for changes"} · ${label}`, ""];
  if (parsed?.ok && parsed.summary) lines.push(plain(parsed.summary, 800), "");
  lines.push(`**Result.** ${plain(outcome.description, 300)}`);
  if (parsed?.ok && parsed.findings.length > 0) {
    lines.push("");
    for (const f of parsed.findings) {
      const where = f.file ? ` ${plain(f.file, 200)}${f.line ? `:${f.line}` : ""}` : "";
      // Some models give a detail and no title: lead with what there is.
      lines.push(`- **${SEVERITY_LABEL[f.severity]}**${where}: ${f.title ? plain(f.title, 200) : plain(f.detail, 1500)}`);
      if (f.title && f.detail) lines.push(`  ${plain(f.detail, 1500)}`);
    }
    if (parsed.more > 0) lines.push(`- …and ${parsed.more} more.`);
  }
  const notes = [];
  if (truncated) notes.push("The diff was too large to show the agent in full, so this is not a complete review.");
  if (sameAsAuthor) notes.push("The same agent seems to have written this change. A second agent's review is worth more than its own.");
  if (notes.length > 0) lines.push("", ...notes.map((note) => `_${note}_`));
  lines.push(
    "",
    `<sub>Commit <code>${String(sha).slice(0, 7).replace(/[^0-9a-f]/gi, "")}</code>, read-only, by ${plain(label)}${model ? ` (${plain(model, 80)})` : ""}. ` +
      "Path rules decide whether a person is needed; this review can only hold a change back.</sub>",
  );
  return lines.join("\n");
}

const SIGNATURES = [
  ["claude", /claude code|co-authored-by:\s*claude|noreply@anthropic\.com/i],
  ["codex", /\bcodex\b/i],
  ["opencode", /\bopencode\b/i],
  ["agy", /\bantigravity\b|\bgemini\b/i],
];

/** Which agent seems to have written a pull request, by what it signs with, or null. */
export function authorAgent({ body, commits }) {
  const haystack = [body ?? "", ...(commits ?? [])].join("\n");
  return SIGNATURES.find(([, pattern]) => pattern.test(haystack))?.[0] ?? null;
}

/**
 * The agent to review with: the first of preferred that is installed and did
 * not write the change; the author's own only when there is no other.
 * forced: the caller named one. Returns { id, sameAsAuthor } or null.
 */
export function pickReviewer({ installed, preferred, author, forced }) {
  if (forced) {
    if (!installed.includes(forced)) throw new Error(`${AGENTS[forced]?.label ?? forced} is not installed on this machine`);
    return { id: forced, sameAsAuthor: forced === author };
  }
  const candidates = preferred.filter((id) => installed.includes(id));
  const other = candidates.find((id) => id !== author);
  if (other) return { id: other, sameAsAuthor: false };
  return candidates.length > 0 ? { id: candidates[0], sameAsAuthor: true } : null;
}
