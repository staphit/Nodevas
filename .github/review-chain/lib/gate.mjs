// The decision: may this change merge without a person?
//
// Only fixed rules decide. The AI review is one input, and all it can do is
// hold a low-risk change back; it cannot let a risky one through.

const MAX = 140; // GitHub's limit for a commit status description

const fit = (text) => (text.length <= MAX ? text : `${text.slice(0, MAX - 1).trimEnd()}…`);
const lower = (text) => text.charAt(0).toLowerCase() + text.slice(1);

function decide({ classification, pr, review, approved }) {
  if (pr.draft) {
    return { state: "pending", merge: false, waitingOn: "author", description: "Draft: judged once it is ready for review" };
  }
  if (approved) {
    return { state: "success", merge: true, waitingOn: "nobody", description: "Approved by the owner" };
  }
  if (!classification.autoEligible) {
    const why = classification.reasons[0] ?? `${classification.tier} risk`;
    return { state: "pending", merge: false, waitingOn: "owner", description: `Needs the owner: ${why}` };
  }
  if (review.state === "fail") {
    const what = review.summary ? `: ${review.summary}` : "";
    return { state: "failure", merge: false, waitingOn: "author", description: `The AI review asks for changes${what}` };
  }
  if (review.state !== "pass") {
    return { state: "pending", merge: false, waitingOn: "review", description: "Waiting for the AI review of this commit" };
  }
  if (!pr.baseIsDefault) {
    const below = pr.below ? `#${pr.below}` : "the pull request";
    return { state: "pending", merge: false, waitingOn: "stack", description: `Ready, and waits for ${below} below it in the stack` };
  }
  return {
    state: "success",
    merge: true,
    waitingOn: "nobody",
    description: `No person needed: ${classification.tier} risk and the AI review passed`,
  };
}

/**
 * mode: the policy's, "observe" or "enforce".
 * classification: classify()'s result.
 * pr: { draft, baseIsDefault, below } (below: the open pull request this one is stacked on, if known).
 * review: { state: "none" | "pass" | "fail", summary? }, for the head commit only.
 * approved: the owner approved this commit.
 *
 * Returns { state, description, merge, waitingOn, would }: state and
 * description are the commit status to post; merge says whether the bot may
 * merge; would is the decision itself, which observe mode only reports.
 */
export function gate({ mode, classification, pr, review, approved }) {
  const would = decide({ classification, pr, review, approved });
  would.description = fit(would.description);
  if (mode === "enforce") return { ...would, would };
  const verb = would.state === "success" ? "Would pass" : would.state === "failure" ? "Would stop" : "Would wait";
  return {
    state: "success",
    merge: false,
    waitingOn: would.waitingOn,
    description: fit(`(observe) ${verb}: ${lower(would.description)}`),
    would,
  };
}
