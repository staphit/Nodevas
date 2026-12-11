# Review chain

Decides, for every pull request, whether a person has to read it. Small, low-risk changes (docs, tests, UI text, styles, the demo project) get an AI review and nothing else. Everything else waits for the owner, and what touches sign-in, the database, the runner or releases always does.

It is three parts:

| Part | Where | What it does |
|---|---|---|
| The rules | [`policy.json`](policy.json), [`/REVIEW.md`](../../REVIEW.md) | Which paths are which risk; what a reviewer should look for |
| The gate | [`review-chain.yml`](../workflows/review-chain.yml), [`ci.mjs`](ci.mjs), [`lib/`](lib) | On GitHub: puts a risk label, one comment and the status `review-chain/gate` on each pull request |
| The bot | [`bot/`](bot), the command `prbot` | On the owner's machine: has an agent CLI review the change, records approvals, merges what needs nobody |

It starts in **observe mode**: the comment says what the chain *would* do, the gate status is always green and says `(observe)`, and nothing merges on its own.

## How a pull request moves

```
opened ──► gate (GitHub Actions): risk from the paths, on the default branch's rules
              │
              ├─ low ───────► prbot review ──► pass ──► gate green ──► prbot sweep merges it
              │                             └► findings ──► gate red until a new commit
              ├─ standard ──► prbot review (advice for the owner) ──► prbot approve <n> ──► merge
              └─ human ─────► the same, and no setting lets it skip the owner
```

Three commit statuses carry the state, each bound to one commit, so a push starts over:

- `review-chain/gate`: the decision, written by the workflow.
- `review-chain/ai-review`: the agent's review, written by `prbot review`.
- `review-chain/approval`: the owner's yes, written by `prbot approve`.

## Risk

The first rule that matches a file decides, and the riskiest file decides for the pull request.

1. **human**: a sensitive name anywhere (`.github/`, `.claude/`, scripts, Dockerfiles, lockfiles, test-runner configs: the same list the product's autopilot holds merges for, `internal/runs/sensitive.go`, plus other spellings of an agent's instruction file such as `CLAUDE.local.md`), then the `human` groups of `policy.json`.
2. **low**: the `low` groups of `policy.json`.
3. **standard**: everything else.

A low-risk change still goes to the owner when it removes or renames a file (unless the group it leaves and the group it lands in are both `deletable`), or is over `limits.lowMaxLines` / `limits.lowMaxFiles`. A pull request from a fork, or by someone who is not in `owners`, is always human. `limits.standardAutoMaxLines` (0 = off) would let small ordinary changes through on an AI review alone.

The AI review can raise the risk (`"risk": "higher"` fails the review) and can hold a change back. It can never lower the risk or approve.

## The bot

```bash
node .github/review-chain/bot/prbot.mjs install   # once: copies it to ~/.local/share/prbot, command in ~/.local/bin
prbot status                    # open pull requests: risk, AI review, what each waits on
prbot plan                      # how to cut this branch into a stack (see below)
prbot review 21 --dry-run       # review #21, print the comment, post nothing
prbot review 21                 # review and report on the commit (--timeout <minutes> for a large one)
prbot approve 21                # the owner's yes for the head commit (--revoke takes it back)
prbot sweep                     # review what has no review, merge what needs nobody
prbot agents                    # the agent CLIs on this machine
prbot ask --agent codex "where is the retry limit set?"   # one read-only question, in the current folder
```

Run it inside a checkout; it reaches GitHub through `gh`, as whoever `gh` is signed in as. It reads the rules and `REVIEW.md` from the default branch, never from the pull request.

It wraps the agent CLIs installed on the machine: Claude Code (`claude`), Codex (`codex`), OpenCode (`opencode`) and Antigravity (`agy`). `review.agents` in `policy.json` is the order of preference, and the bot skips the agent that wrote the pull request when another is listed and installed. `review.models` names a model per agent; without one, a CLI uses whatever model the machine is set up for.

**This repository's reviews cost nothing by default**: `policy.json` lists OpenCode alone, pinned to a free model (`opencode/deepseek-v4.1-flash-free`). It is slow, about a quarter of an hour for a 70-line change, hence `timeoutMinutes: 30`. To have a stronger reviewer, which spends that CLI's quota, name it for one run (`prbot review 21 --agent claude`) or put it first in `review.agents`. In a repository with no `policy.json` on its default branch the bot falls back to Claude Code, then Codex, then OpenCode, each with its own default model.

Every agent runs read-only, in a scratch folder that holds `diff.patch` and `head/` (the pull request's files, exported as plain files with symlinks removed). It gets no GitHub token. Claude Code and Codex are started without the machine's MCP servers, and OpenCode with an allow-list of reading and searching tools. The pull request's own agent files (`CLAUDE.md`, `AGENTS.md`, `.claude/`, `.mcp.json`…) are renamed to `<name>.pr-copy` in `head/`, and the agent does not run inside `head/`, so none of them is loaded as configuration.

An agent that finishes without a usable answer is asked once more in the same session, where its CLI can return to one (OpenCode): a smaller model that has had to sum up a long session often stops at the summary. A review that still could not be had (the agent timed out, or gave no review) holds the change like a failed one; `prbot review <n> --force` asks again.

`prbot sweep` merges a pull request only when all of these hold: the policy's `mode` is `enforce`; the bot's own judgment says merge; the workflow's `review-chain/gate` on that commit is green and not an observing one; every check has passed; and the pull request targets the default branch. It merges with `gh pr merge --squash --match-head-commit`.

To run the sweep unattended, schedule it (`*/30 * * * * cd <checkout> && prbot sweep` in cron), or give it to an Orca bot: in a bot's chat, ask for a bot from the `pr-review` template whose job is "run `prbot sweep` in this repository and tell me what merged and what waits on me", then schedule it with `orca automations create --bot <name> --trigger <schedule> --prompt …`.

## Splitting a branch so less of it needs a person

One large pull request takes the risk of its riskiest file. Cut into a stack, each layer is judged alone:

```bash
prbot plan                        # this branch against the default branch
prbot plan --pr 17                # or a pull request
prbot plan --policy .github/review-chain/policy.json   # try a rules file before it is merged
```

It prints the layers, bottom first, and how much is left for the owner. With GitHub's stacked pull requests ([`gh stack`](https://github.com/github/gh-stack), `gh extension install github/gh-stack`):

```bash
gh stack init --base master docs-and-text tests feature   # one branch per layer, bottom first
gh stack submit --auto --open                             # push every layer, open its pull request
gh stack sync                                             # after a layer below has merged
```

If `gh stack` reports that the repository does not have stacked pull requests, open each pull request with the branch below as its base (`gh pr create --base <branch-below>`): the gate treats both the same. A layer above another shows "waits for #N below it" and is judged for merging once it targets the default branch.

Each layer has to build and pass on the layers below it, so a test that cannot pass without its code goes in the code's layer.

## Going live

1. Merge this folder and the workflow to the default branch. `pull_request_target` runs the default branch's copy, so nothing happens before that.
2. Leave `mode` at `observe` and read the comments on the next pull requests. Move paths between groups until the comment says what you would have decided.
3. Set `"mode": "enforce"` in `policy.json` (a human-risk change, like every change under `.github/`).
4. In the repository's ruleset for the default branch, require a pull request and the status check `review-chain/gate`, with GitHub Actions as its expected source so that no other account's status can stand in for it. Without that, the gate informs and `prbot sweep` obeys it, but a direct push or the Merge button does not. Add the rule only after step 1: before the workflow is on the default branch nothing reports the status, and the pull request that brings it could never merge.

To stop it: set `mode` back to `observe`, or disable the workflow.

If a `policy.json` that does not load reaches the default branch, the gate is red on every pull request, the one that fixes it included. CI fails on such a file (the chain's tests load it), so do not merge a rules change on a red CI. To recover: take the required check out of the ruleset, merge the fix, and put it back.

## What it trusts, and what it does not

- The workflow never checks out or runs a pull request's code. The job that runs the script has a read-only token; the job that writes runs no script, only `gh api`. Neither has a secret.
- Rules, scripts and `REVIEW.md` come from the default branch, so a pull request cannot loosen the rules that judge it.
- A status counts only from an account in `owners`, and the gate only from `github-actions[bot]`. The bot posts as the owner, so **this is a quality gate for the owner's own work and their agents, not a defence against someone who already holds the owner's GitHub access**: such a holder can post the same statuses.
- An agent's review is advice. Prompt injection in a pull request can at worst make the review say "pass"; it cannot change the risk tier, and only owner-written, same-repository pull requests are handed to an agent without `--force`.
- Checked live so far: the gate's script against this repository's pull requests (read-only), and OpenCode as the reviewer. Claude Code, Codex and Antigravity are started with the flags the product's own adapters use (`internal/runner/adapter`), and have not been run through the bot yet: `prbot review <n> --agent <id> --dry-run` is the first check, and it uses that CLI's quota.

## Changing it

```bash
node --test ".github/review-chain/test/*.test.mjs"   # no dependencies; CI runs it too
```

`policy.json` is strict: an unknown key or an empty group is an error, and an error turns the gate red rather than guessing. `lib/sensitive.mjs` mirrors `internal/runs/sensitive.go`, and a test fails when they drift.
