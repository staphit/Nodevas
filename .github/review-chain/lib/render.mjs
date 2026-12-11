// The card the chain keeps on a pull request: one comment, edited in place.
//
// File names and anything else that comes from the pull request are written
// by its author: they are escaped, never trusted as Markdown.

export const MARKER = "<!-- review-chain -->";

/** Text from a pull request, safe inside Markdown: no markup, no mention, one line. */
export function plain(text, max = 200) {
  let s = String(text)
    .replace(/[\u0000-\u001f\u007f]+/g, " ")
    .replace(/[\\`*_{}[\]()#+!|~]/g, "\\$&")
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/@/g, "\\@\u200b")
    .trim();
  if (s.length > max) s = `${s.slice(0, max - 1)}…`;
  return s;
}

const TIER_TITLE = { low: "low risk", standard: "standard risk", human: "needs the owner" };
const WAITING = {
  nobody: "nobody",
  review: "the AI review",
  owner: "the owner",
  author: "the author",
  stack: "the pull request below it",
};
const REVIEW = { none: "not yet", pass: "passed", fail: "asks for changes" };

const n = (value) => value.toLocaleString("en-US");

/**
 * classification: classify()'s result; decision: gate()'s result;
 * review: { state, summary? }; mode: the policy's; sha: the commit judged.
 */
export function renderComment({ classification, decision, review, mode, sha }) {
  const { stats, tier } = classification;
  const would = decision.would;
  const headline =
    would.state === "success" ? "no person needed" : would.state === "failure" ? "the AI review asks for changes" : `waiting on ${WAITING[would.waitingOn]}`;
  const lines = [
    MARKER,
    `### Review chain: ${TIER_TITLE[tier]} · ${headline}`,
    "",
    plain(would.description, 300),
  ];
  if (mode === "observe") {
    lines.push("", "_Observe mode: this is what the chain would do. Nothing merges on its own, and this status holds nothing._");
  }
  lines.push(
    "",
    "| Risk | Size | AI review | Waiting on |",
    "|---|---|---|---|",
    `| ${tier} | ${n(stats.files)} ${stats.files === 1 ? "file" : "files"}, +${n(stats.additions)} −${n(stats.deletions)} | ${REVIEW[review.state] ?? "not yet"}${
      review.summary ? ` (${plain(review.summary, 120)})` : ""
    } | ${WAITING[would.waitingOn]} |`,
  );
  if (classification.reasons.length > 0) {
    lines.push("", "**Why this risk**", "", ...classification.reasons.slice(0, 8).map((reason) => `- ${plain(reason, 300)}`));
  }
  if (classification.groups.length > 0) {
    lines.push(
      "",
      "<details><summary>Files by rule</summary>",
      "",
      "| Rule | Risk | Files | Lines |",
      "|---|---|---|---|",
      ...classification.groups.map((g) => `| ${plain(g.name)} | ${g.tier} | ${n(g.files)} | ${n(g.lines)} |`),
      "",
      "</details>",
    );
  }
  lines.push(
    "",
    `<sub>Rules: <code>.github/review-chain/policy.json</code> on the default branch · commit <code>${String(sha).slice(0, 7).replace(/[^0-9a-f]/gi, "")}</code></sub>`,
  );
  return lines.join("\n");
}

/** The card when the policy itself does not load. */
export function renderPolicyError(message) {
  return [
    MARKER,
    "### Review chain: the policy does not load",
    "",
    plain(message, 400),
    "",
    "Nothing is judged until `.github/review-chain/policy.json` on the default branch is fixed.",
  ].join("\n");
}
