# Review instructions

Read by the review chain's bot (`.github/review-chain/`) and by Claude Code's `/code-review`. The bot always takes this file from the default branch, never from the pull request it is reviewing.

## What Important means here

Reserve Important for a finding that would break behavior, lose or leak data, or let something through that a check was there to stop:

- incorrect logic, or a change in behavior that no test covers;
- a secret, a token or a one-time passcode written to a log, an error message, an audit entry or a run's output;
- a permission decided from what the browser or an agent sent (a header, a field of the request) instead of from the server's own record of the account, the role or the run;
- a database change that edits an existing migration instead of adding one, or that does not work on PostgreSQL;
- a test that stops testing what its name says: assertions removed, a test skipped, an expectation bent to fit the code.

Style, naming and refactoring suggestions are Nit at most.

## Cap the nits

Report at most five Nits per review.

## Do not report

- Anything CI already enforces: `gofmt`, `go vet`, type errors, `check:api-imports`, what the i18n tests check (both languages present, punctuation, plain words in Simple mode, no hard-coded Chinese), `npm audit`, `govulncheck`.
- Built or recorded files: `web/dist/`, `docs/screenshots/`, `docs/videos/`.

## Always check

- Every string a person sees is in `web/src/i18n.ts`, in English and in Traditional Chinese (zh-TW).
- A feature is clear about which edition it is for. In the single-user edition nothing needs a terminal; on a team hub, approving what an agent may do stays on the member's own computer.
- New behavior comes with a test that fails without it.
- Theme packs carry no third-party logos, and Nodevas itself ships no character art.
