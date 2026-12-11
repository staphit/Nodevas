# Install a runner

A runner is the machine your coding agents run on. The hub (`nodevas serve`) shows the board, the runs and their changes, but never starts an agent; your runner connects out to it, runs Claude Code, Codex, Gemini CLI, OpenCode or Antigravity CLI with your own logins, and sends the results back. Your agent logins and your `gh` login stay on the runner.

`scripts/install.sh` does the whole setup in one command:

1. Fetches the `nodevas` binary that GitHub Actions built from the commit your hub runs, checks it against GitHub (see [How the binary is checked](#how-the-binary-is-checked)), and installs it to `~/.local/bin`. Go is not needed. (Downloads work once GitHub Actions has published a build to `ghcr.io/staphit/nodevas-cli`; until then, use a checkout with Go.) In a checkout with Go 1.26 or newer it builds that checkout instead (`--download` fetches anyway); `--binary <path>` takes one you have.
2. Logs the runner in to the hub: with a one-time device link (`--link`, the easy way on a new PC; see below), or with a runner token. Either comes from a hidden prompt (or, for an unattended install, `NODEVAS_RUNNER_LINK` / `NODEVAS_RUNNER_TOKEN`), never from a flag.
3. Adds the Cloudflare Access service token when the hub sits behind Access (`--access-client-id`; its secret from a hidden prompt, or `NODEVAS_ACCESS_CLIENT_SECRET`). Once logged in, the script unsets both variables, so the runner it starts (and the agents that runner spawns) never inherit them.
4. Allows runs in each `--repo`.
5. Wires the agents installed here into Agent chat (`nodevas setup-agent`). It shows the changes first and asks, unless you pass `--yes`.
6. Starts the runner at login:
   - Windows: a script in your Startup folder. It needs no administrator rights, runs without a window, and logs to `%LOCALAPPDATA%\nodevas\runner.log`.
   - Linux: a systemd user unit (`journalctl --user -u nodevas-runner -f` shows its log). It stops when you log out unless you run `loginctl enable-linger $USER`.
   - macOS: a LaunchAgent. It logs to `~/Library/Logs/nodevas-runner.log`.

It works in Git Bash on Windows, and on Linux and macOS. It needs `curl`; a clone of the repository is not needed:

```bash
curl -fsSLO https://raw.githubusercontent.com/staphit/Nodevas/master/scripts/install.sh
less install.sh    # read what you are about to run
bash install.sh --hub https://nodevas.example.com --link --repo ~/code/my-app
```

## Hub and runner on one machine

Using Nodevas alone on one PC (the single-user edition: `nodevas serve` on loopback with no accounts, or the desktop app), skip the install script. One command starts both:

```sh
mkdir -p workspace
nodevas serve --project ./workspace
```

The runner is part of the app; you never need a terminal to use it:

- **Runs you start begin right away.** Dispatching a node, starting a global agent or **Retry now** is the go-ahead: the person who clicks is the person at this computer, so nobody is asked to type `y`.
- **One guard stays.** A run that starts on its own (Autopilot, a review or revise round, a fallback, or continuing after a usage limit) for an agent you set to **Run any command on this computer** waits for your OK in the app: **Waiting for your OK** on the run, in Station's **Waiting on you**, and as a notification. It does not start if nobody answers within 30 minutes. Ticking **Don't ask again for this agent's automatic runs** remembers that for the agent. The guard is there because agents write board nodes and Autopilot turns nodes into prompts: a prompt-injected agent could plant a task that an automatically dispatched full-access agent then carries out. With the shipped settings no agent may run any command, so you never see the question.
- **Ask me before every run starts** (**Settings → Agents → This computer**, off by default) asks in the app before every run; started in a terminal, `serve` also asks there, and the first answer wins.
- **Repositories are added in the app**: **+ Add repo** in the dispatch dialog or the global agent form, or **Settings → Agents → This computer**. Pick a folder; one inside a Git project adds the whole project, and a folder that is not a Git project yet can be made one (the current files become the first version; `node_modules/`, `.env`, build output and keys are left out by a new `.gitignore`; above 20,000 files or 1 GiB it is refused). Folders that hold your whole user folder, a drive, keys or app data (`.ssh`, `%APPDATA%`, `~/Library` and the like), system files or Nodevas's own data are refused. Each repo there takes a test command and can be removed; your files are never touched.
- **What each agent may do** (read files only, edit files in its own copy, the default, or run any command), concurrency and the PR options are set in the same panel. New runs use a change at once; runs already going keep their settings.

`serve` registers a runner named "this machine" for itself (as **Settings → Agents → Add runner** would), keeps its token in a settings file of its own under your user config directory (`nodevas/local-runners/<id>.json`, owner-only; it is printed at startup, and your usual `runner.json` is left alone), and starts `nodevas runner` with it as a separate process. A restart reuses the runner instead of adding another. The hub treats only that runner, connected straight from this machine, as built in; any other runner you add keeps asking on its own terminal. `--no-runner` leaves the runner out. `--repo` (repeatable) still allows a repository from the command line, as `nodevas runner repo add --yes` would, and the CLI (`nodevas runner repo add <path> --config <that file>`, `nodevas runner set … --config <that file>`) stays available under **Advanced**. A runner file from before keeps working: an `autoAccept.allowShell: true` there (with auto-accept on) becomes "don't ask again" for each installed agent on its `agents` list, the rest of `autoAccept` is no longer consulted for the built-in runner, and `interactive: false` is still honoured.

This trusts everyone who can use this computer: another user account on the same PC can open the app on loopback, and since runs start directly it could start agents as you. Use the single-user edition on a computer only you use; on a shared PC, run a team hub with accounts. For the same reason the one guard above is not a sandbox: it stops a run that started on its own, but any program on this computer that is not sandboxed (an agent allowed to run any command among them) can answer it, or change these settings, as you.

If the runner cannot start, `serve` warns and serves without it. `--with-runner` (or `--repo`) makes that fatal instead. The runner stops with `serve`, even when `serve` is killed. Both work only on a loopback `--listen` without `--behind-proxy`, TLS, Access or a public `--hostname`. A hub other people can reach never starts a runner: it has accounts, and its runners are linked by their owners as below.

## Set up a new PC with a device link

A device link carries everything a new machine needs: the hub's address, a one-time code that becomes the runner token, and, when an administrator stored one and an administrator made the link, the Cloudflare Access service token runners pass the edge with. A member's links never carry it (the token passes the edge for the whole hostname); a member behind Access gets the pair from an administrator and adds `--access-client-id`. Nothing else has to be copied by hand.

1. On the hub, open **Settings → Agents** (turn on **Let agents work here** if it is off), then **Link a new device** (設定 → Agent 與 Runner → 連結新裝置). Name the device; that becomes the runner's name. Verify it's you when asked (a fresh step-up is required).
2. The hub shows the link (`nvlink1.…`) once. It works once and for 10 minutes. Copy it.
3. On the new machine, either
   ```bash
   nodevas runner login --link          # nodevas already installed
   scripts/install.sh --hub https://nodevas.example.com --link --repo ~/code/my-app
   ```
   and paste the link at the prompt. It is not echoed.
4. Start the runner (`nodevas runner`; the install script does that for you).

The link is a credential: whoever holds it within those 10 minutes can add a runner to your account, and it may contain the Access service token. Paste it only into the new machine's prompt, never into a chat, a ticket or a command line. `nodevas runner login` refuses a link given as an argument, because every process on the machine can read a command line; pipe it on stdin (`nodevas runner login --link < file`) if you must script it. The hub keeps only a hash of the code, in memory (a restart forgets every unused link), allows at most five unused links per person, and refuses, for up to ten minutes, a source (an address; an IPv6 `/64`) that sent five wrong codes. You get an email when a link is used, if the hub can send mail.

The runner is created when the link is redeemed and belongs to whoever made the link. A link made before your account changed (removed, renamed, new password, address or role) no longer works, and a removed account's runners are refused (`401`).

### Store the runner access token (administrators)

Behind Cloudflare Access a runner cannot do the browser sign-in, so it passes the edge with a service token. Create one in Cloudflare Zero Trust (Access, Service Auth), allow it in the hub's Access application policy (a Service Auth rule), then, as an administrator on the hub: **Settings → Agents → Advanced → Runner access token (Cloudflare Access)** (turn on **Let agents work here** if it is off), enter the client ID and the client secret, and Save (a fresh step-up is required). The hub keeps the pair encrypted (`secrets/runner-access-*.enc` beside its other secrets, under the machine key, `NODEVAS_SECRET_KEY` or `NODEVAS_SECRET_KEY_FILE`) and never shows the secret again; from then on every device link carries it. Remove it there to stop putting it into new links. Runners already set up keep their copy, so to cut them off revoke or rotate the service token in Cloudflare.

Access is never bypassed: the redeem request goes through the edge with that service token like every other runner request. Without a stored token, a link still works for a hub that is not behind Access.

### Revoke a device

On the hub, **Settings → Agents**, the runner's **Details**, then **Revoke**. Its token stops working at once and a connected runner is disconnected. Revoke a lost or retired PC there; the Access service token it holds is shared with your other runners, so rotate it in Cloudflare (and store the new one on the hub) if the PC was stolen.

## Install with a runner token

Create a runner token on the hub first (**Settings → Agents → Add runner**; turn on **Let agents work here** if it is off). On a hub with accounts it asks you to verify it's you first (a fresh step-up), and you get a "new device linked" email for the new runner. Then, with the script fetched as above (or from a clone of the repository):

```bash
scripts/install.sh \
  --hub https://nodevas.example.com \
  --repo ~/code/my-app \
  --repo ~/code/other-app
```

The script asks for the token without echoing it. Avoid `NODEVAS_RUNNER_TOKEN=... scripts/install.sh`: a token typed on the command line lands in your shell history. Set the variable only where nobody types (a provisioning script that reads it from a secret store). Preview everything without changing anything:

```bash
scripts/install.sh --dry-run --hub https://nodevas.example.com --repo ~/code/my-app
```

A dry run still fetches (or builds) the binary into a temporary directory, so it can show the agent config changes it would make.

Behind Cloudflare Access:

```bash
scripts/install.sh --hub https://nodevas.example.com --access-client-id <id>.access
```

It asks for the runner token, then the Access client secret, both hidden.

## Options

| Option | What it does |
| --- | --- |
| `--download` | Fetch GitHub's build even in a checkout where Go could build one. |
| `--commit <sha>` | Fetch GitHub's build of this commit (all 40 characters) instead of the hub's. |
| `--binary <path>` / `--from-source <dir>` | Use a built binary, or build from a checkout (Go 1.26+). |
| `--standalone` | Install the binary only, for one machine with no hub (see below). |
| `--prefix <dir>` | Install somewhere other than `~/.local/bin`. |
| `--hub <url>` | The hub's address. Needed the first time, unless `--link` brings it. A plain `http://` address (allowed on this machine only) also turns on `httpLoopbackHub`, with a warning; see below. |
| `--link` | Log in with a device link instead of a token (prompted hidden; `NODEVAS_RUNNER_LINK` unattended). It brings the Access service token; do not combine it with `--access-client-id`. |
| `--name <label>` | This machine's label in the runner's log and its pull requests (with `--link`, also in the hub's audit log and email). The hub keeps the name the runner was created with. |
| `--access-client-id <id>` | The Cloudflare Access service token in front of the hub; its secret is prompted hidden (`NODEVAS_ACCESS_CLIENT_SECRET` unattended). |
| `--relogin` | Replace the saved token (prompts for the new one; `NODEVAS_RUNNER_TOKEN` does the same unattended). |
| `--repo <path>` | Allow runs in this git repository (repeatable). |
| `--data-dir <dir>` | Where run worktrees go, and each run's private temp files (`<dir>/tmp`). |
| `--auto-accept` / `--no-auto-accept` | Start offers that the auto-accept list covers without asking, or stop. `--auto-accept` resets the auto-accept policy to its defaults. |
| `--agents <list>` | Wire only these agents: `claude,codex,gemini,opencode,antigravity`. |
| `--agents-server <url>` | Also join the agent sessions you start by hand to this server. Without it, only a hub on this machine gets them. |
| `--no-agents` | Leave every agent config alone. |
| `--no-service` | Do not start the runner at login; run `nodevas runner` yourself. |
| `--restart` | Restart a runner that is already running, to pick up changes. |
| `--yes` | Do not ask before changing agent configs, restarting the runner or deleting files. |
| `--dry-run` | Show every step and change nothing. |
| `--purge` | With `uninstall`, also delete the runner settings (token, repositories). |
| `--config <file>` | Use a runner settings file other than the default. |

## Things to know

- **Offers are accepted on the runner's own PC (team hubs).** The hub never approves a run: it shows "waiting for approval on <PC>" and why, and the runner decides. A runner started at login has no terminal, so it declines every offer that auto-accept does not cover. Either turn auto-accept on (`--auto-accept`) and review it with `nodevas runner autoaccept show`, or run `nodevas runner` in a terminal and answer each offer there. An offer nobody answers within 10 minutes is declined, and the run says why (declined there, nobody answered, repo not added, agent not installed). The single-user edition's built-in runner asks in the app instead; see [Hub and runner on one machine](#hub-and-runner-on-one-machine).
- **What an agent may do without asking** is set per CLI on the runner, with `nodevas runner set`: `permissionMode` and `allowedTools` for Claude Code (default `acceptEdits`), `codexSandbox` (`workspace-write`), `geminiApprovalMode` (`auto_edit`), `opencodePermission` (`edit`) and `antigravityMode` (`accept-edits`). `nodevas runner help` lists the values; a running runner takes a change when restarted.
- **Permission prompts are refused unless you relay them.** A headless run has nobody to ask, so whatever its CLI would ask permission for is refused. `nodevas runner set permissionRelay true` and a runner restart send those prompts to Nodevas instead, for Claude Code, Antigravity (`accept-edits`) and OpenCode over ACP (`edit`); only the runner's owner can answer them (see [Agent workstation](./workstation.md)). A run auto-accepted without `autoaccept allow-shell` is not relayed, and neither is an OpenCode 2 run (it falls back to `opencode run`); their start line says "permission prompts not relayed". Your answer reaches the runner through the hub, so a compromised hub could allow a prompt you never saw: keep the relay off unless you trust the hub. It never widens a run past its permission mode or the CLI's own deny rules.
- **Auto-accept leaves shell access to a person.** An offer whose agent may run any shell command under your settings (Codex `danger-full-access`, OpenCode or agy `full`, agy `auto`, Gemini `yolo`, Claude `bypassPermissions`/`auto` or `Bash` in `allowedTools`) is asked about at the terminal even when auto-accept covers it, unless you run `nodevas runner autoaccept allow-shell on`. The step-up requirement proves the dispatcher re-entered a passcode on the hub; it does **not** protect you from a compromised hub, which can mark any job as stepped up. Keep auto-accept to repositories and agents you would let anyone who controls the hub run.
- **Interactive runs are on by default** (`nodevas runner set interactive false` to decline them). Each is still accepted at the terminal like any run; auto-accept covers them only after `nodevas runner autoaccept mode add interactive`. Their terminal is view only: the dispatcher's keystrokes reach the agent only when you answer yes to "Allow remote typing?" while accepting, or, for auto-accepted runs, after `nodevas runner autoaccept remote-typing on`. The runner logs the size and time of each typed chunk, never its content.
- **Remote merge is off by default.** An approval on the hub is refused until you run `nodevas runner set remoteMerge true`; otherwise merge on GitHub yourself.
- **Reviews, plans and judges run read only**; reviews and plans stop after 20 and 30 minutes (`reviewTimeoutMinutes`, `planTimeoutMinutes`). Claude Code gets no `WebFetch`, `WebSearch` or `Monitor` there, and an owner's `bypassPermissions` or `auto` mode becomes `acceptEdits` for them. A goal judge first runs the repository's test command, so auto-accept takes it only with `nodevas runner autoaccept verify on`, and its offer at the terminal shows `base:` and `tests:` lines. Their worktree holds someone else's pull request, or a base a collaborator pushed to, so the agent does not load the repository's own agent config, which could run programs as you (hooks, plugins, MCP servers): Claude Code runs with `--setting-sources user` and `--strict-mcp-config`, OpenCode with `OPENCODE_DISABLE_PROJECT_CONFIG=1` and no LSP servers or formatters (OpenCode 2 runs get a private server, `run --standalone`, because its shared background service would ignore that variable), and before the agent starts, and again after it exits, the runner deletes from the worktree's root `.claude/settings.json`, `.claude/settings.local.json`, `.mcp.json`, `opencode.json(c)`, `.opencode/`, `tui.json(c)`, `.gemini/`, `.agents/`, `_agents/`, `.agent/`, `.env` and `.codex/`. Deleting is the only way for Gemini CLI, agy and Codex, which have no switch for it (Codex loads a trusted project's `.codex/config.toml`, and a run's worktree inherits the trust you gave the checkout), and for OpenCode 1.18, whose newer config loader ignores the variable. The worktree is thrown away after, so nothing deleted is committed. Implement, test and revise runs work on your own branches and keep the repository's agent config, as trusted as the repository itself, but a change a run makes to it is left out of the run's commit, so a later run on that branch does not load what an agent wrote. That covers the same paths by any name your Mac's or Windows' file system takes for them (another letter case, or a look-alike letter such as `ſ` for `s`), a symlink in place of a folder on the way to them (a `.claude` that points elsewhere), and whatever a link the repository already has there leads to, even after the run removed or changed that link in its worktree (the commit keeps the repository's link). When such a link leads to a folder, every change in that folder is left out (with `.agents` linking to `docs`, all of `docs/`); a link that leads out of the repository is not followed. The run's events then say "agent config left out of the commit", and its worktree and branch are kept for you to commit the change or throw it away; `nodevas runner status` lists kept worktrees, and `nodevas runner prune-kept` (`--dry-run` to see first) removes those that hold nothing but the left-out config, on a branch or a detached HEAD that has not moved (ignored files go with them; branches stay). Nothing removes them on its own.
- **Gemini CLI runs trust their worktree** (`GEMINI_CLI_TRUST_WORKSPACE=true`): headless Gemini CLI 0.65 refuses to start in a folder it does not trust. It also ignores a system settings file not owned by an administrator, so a review, plan or judge gets the nodevas MCP server from a `.gemini/settings.json` the runner writes into its throwaway worktree; an implement run gets only the `nodevas` server in your own `~/.gemini/settings.json`, if you have one.
- **Git hooks never run from runs.** Every git command the runner runs (commit, push, worktree, diff), and those `nodevas hook` runs, uses a `core.hooksPath` that holds no hook, so neither the repository's hooks nor hooks a run wrote run as you. They, and the git that `gh` runs, also never look inside a submodule's working tree (`diff.ignoreSubmodules=dirty`, and `submodule.<name>.ignore=dirty` for every submodule `.gitmodules` names, whatever it says); a `.gitmodules` that cannot be read fails the `gh` call. A changed submodule pointer is still committed, and files that replace a submodule are committed in its place. That includes Git LFS's `pre-push` hook: LFS objects a run adds are not uploaded when the runner pushes, so a repository that needs LFS uploads has to push them another way (`git lfs push --all origin <branch>` from your own checkout).
- **A remote hub gets results, not your sessions.** With `--hub` on another machine, runs report their events, diff, commit, PR and usage through the runner; the agent sessions you start by hand stay on this PC and are not joined to the hub. The agents step then only runs `nodevas setup-agent --runs-only`, which changes nothing but Antigravity's permission rule. `--agents-server <url>` joins your own sessions to a server they can reach on this machine.
- **The Explorer reads your repositories.** The hub's Explorer (its Files and Git tabs) lists and reads the files, git status, log and diffs of the repositories your runner allows, read-only and only for you. Files that may hold secrets (`.env`, keys, `.ssh`, credential files) stay hidden, also when asked for by a name your file system takes for theirs (another letter case, or a look-alike letter such as `ſ` for `s`). `nodevas runner set repoBrowse off` and a runner restart turn it off.
- **A plain-http hub is refused unless you vouch for it.** `nodevas runner start` and `nodevas runner hub-version` do not send the runner token to an `http://` hub (allowed on this machine only): while the real hub is down, another user's program could take its port. The runner `serve` starts for itself is exempt; for one you started yourself, run `nodevas runner set httpLoopbackHub on` (shown in `nodevas runner status`), but only if nobody else can run programs on this machine. `install.sh --hub http://…` turns it on for you and prints a WARNING.
- **Run output is redacted.** Before they leave your PC, run events, summaries, errors, PR bodies, review comments, commit messages, verify output, judge notes and handoff notes have secret-looking strings replaced with `[redacted]`: API keys and tokens in their vendors' shapes (Anthropic and OpenAI `sk-`, GitHub, AWS, Slack, Google `AIza`, Stripe `sk_live_`/`rk_live_`, GitLab `glpat-`, Hugging Face `hf_`, npm `npm_`, JWTs, Nodevas runner tokens and `nvlink1` links), PEM private keys, `Bearer` values, URL passwords (`scheme://user:…@`, `scheme://:…@`), and the values of capitalised `*KEY`, `*TOKEN`, `*SECRET`, `*PASSWORD` or `*AUTH` names in assignments, JSON and PowerShell `env:` tables. It is pattern based: it catches these shapes, not every secret.
- **Run files stay out of the shared temp folder.** Each run's private files (its MCP config, and the proxy address `nodevas mcp` reads with `--server-file` so that it is never on a command line) go in an owner-only folder under `<data dir>/tmp`, removed when the run ends; OpenCode's empty config folder is in your user cache folder.
- **On Windows, agents and a verify job's test command run with `NoDefaultCurrentDirectoryInExePath=1`**: a program named without a path is not looked for in the current folder, so an agent calls a tool in its worktree as `.\tool`.
- **Antigravity CLI** runs need `mcp(nodevas/*)` in its permissions (`nodevas setup-agent --runs-only --agents antigravity`). The runner itself never edits agy's settings.
- **A fast dispatch advisor for the autopilot (optional).** A fast model set up on this runner (`nodevas runner set advisorProvider …`: an Anthropic or OpenAI model, Laya on this PC, or TypeSafe's hosted Jev) can pick the agent and model for each autopilot task instead of your routing rules; see [COPILOT.md](../COPILOT.md).
- **Upgrading** is running the script again with the options you installed with, except `--link`, which would link this machine again as another runner, and `--auto-accept`, which would reset your auto-accept policy to its defaults. It fetches GitHub's build of the commit the hub runs now (or, in a checkout with Go, builds the updated checkout). Nothing updates a runner by itself, and the hub cannot make it. On Windows, the running `nodevas.exe` is renamed to `nodevas.exe.old` so the new one can take its place. With the login service, the script restarts the runner on Linux and macOS; on Windows it asks first (`--restart` skips the question).

## How the binary is checked

The hub is not trusted to hand out the program that runs on your PC: a compromised hub can offer runs, which you still accept here, but it cannot put a binary of its own on this machine. GitHub is the trust root instead:

1. On every push to `master` (and every `v*` tag), the `cli` job in `.github/workflows/container.yml`, the workflow that also builds the hub's container image, builds `nodevas` for macOS (arm64, amd64), Linux (amd64, arm64) and Windows (amd64) with the image's flags and a read-only token; the `cli-publish` job, which runs no build or dependency code, then records a [GitHub artifact attestation](https://docs.github.com/actions/security-for-github-actions/using-artifact-attestations) of each binary's build provenance, and publishes it to GitHub's container registry as `ghcr.io/staphit/nodevas-cli:<commit>-<os>-<arch>` (and `latest-<os>-<arch>`).
2. The hub's image is built with its commit, and tells it to runners only: `nodevas runner hub-version` asks `GET /api/runner/version`, which takes a runner token (and passes Cloudflare Access with the runner's service token). On a first install the script fetches the latest build, logs in with it, asks, and fetches the hub's commit if it is another one.
3. The commit only selects a build. The script fetches it from ghcr.io over TLS and checks that the file's SHA-256 is the digest the registry lists, that the artifact names the platform and the commit asked for, and, when `gh` is installed and logged in here, `gh attestation verify --repo staphit/Nodevas --signer-workflow staphit/Nodevas/.github/workflows/container.yml --source-digest <commit>`. A build that fails any of these is not installed. Without a logged-in `gh` the provenance check is skipped with a warning; the digest still comes from GitHub, not the hub.

So a hub that lies about its commit can at worst pick another genuine GitHub build. A genuine build can still be an old one, without the runner fixes made since, so the hub's word alone never installs a build from before the last runner security fix (the date `SECURITY_FLOOR` in `scripts/install.sh`; a build whose manifest does not say when it was made counts as old). The script says so and asks; `--yes` does not answer that question, and with no terminal the answer is no. It keeps the latest build instead, and `--commit <sha>` installs the old one on purpose. If your hub runs a commit that old, the fix is to update the hub. When the latest build itself is that old, the script warns and installs it, since it is all GitHub has; `--from-source` builds the current code.

A hub that cannot say (one built before this, or a local build) keeps the latest build, with a warning; `--commit <sha>` picks one by hand.

To check an installed binary yourself:

```bash
nodevas runner status | grep -E '^(version|commit)'     # the commit it was built from
gh attestation verify ~/.local/bin/nodevas --repo staphit/Nodevas \
  --signer-workflow staphit/Nodevas/.github/workflows/container.yml
```

Or with [oras](https://oras.land): `oras pull ghcr.io/staphit/nodevas-cli:<commit>` gets every platform's binary and their `SHA256SUMS`; compare with `sha256sum` (macOS: `shasum -a 256`; Windows: `certutil -hashfile nodevas.exe SHA256`).

## Standalone: one machine, no hub

For Nodevas on your own PC alone (loopback, no accounts, no mail), install just the binary; no hub, link or token:

```bash
curl -fsSLO https://raw.githubusercontent.com/staphit/Nodevas/master/scripts/install.sh
bash install.sh --standalone
mkdir -p ~/nodevas-workspace
nodevas serve --project ~/nodevas-workspace     # then open http://127.0.0.1:5666
```

It fetches GitHub's latest build for this OS and checks it the same way. Run it again to upgrade. The first `serve` also downloads the pinned PostgreSQL it keeps its data in (checked against a SHA-256 compiled into the binary); offline, `nodevas db install-postgres --archive <file>` installs a copy fetched elsewhere ([Operations: Database](./operations.md#database)). `--commit <sha>`, `--prefix` and `--dry-run` apply; the hub, login, agent and service options do not.

## Check and remove

```bash
scripts/install.sh status      # runner settings, agents found, login service
scripts/install.sh uninstall   # stop the runner, remove the login service, unwire the agents, delete the binary
scripts/install.sh uninstall --purge   # also delete the runner settings (token, repositories)
```

Uninstall stops the runner and removes the login service, then asks before each other removal unless you pass `--yes`; it keeps the runner settings unless you pass `--purge`.

`scripts/install.sh server` points to the guides for deploying the hub itself. The script never changes a server.
