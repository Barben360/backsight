# Contributing to backsight

How to build, test and change backsight. User documentation is in [docs/](docs/); this page is for people working on the code.

## Design principles

- Everything that can be deterministic stays deterministic: the binary detects, configures, migrates, checks and backs up. It calls no LLM itself; only the Hindsight server does, for extraction.
- Hooks never block Claude Code: they always exit 0 within their time budget, and never wait on a lock or prompt.
- Nothing is applied outward without the user's opt-in, and memory is deleted only by an explicit user command, with two exceptions:
  - `jobs maintain` purges the stored subagent reports that fail the report gate (`hooks.subagent_report_min_chars`), once per gate (decision 0083 §C3, asked for by the author on 2026-11-08);
  - `jobs tick` retires the `state`-only memories a deterministic GitHub check contradicts ("PR #N is still open" once GitHub says it was merged), under a cap per run (`feedback.states_check` defaults to `retire` since the hand-checked run on issue 368; decision 0096 §4, epic 386); a `plan` the check finds settled is listed, never retired automatically (three hand checks each found plans wrongly listed). That is an invalidation, undone by `backsight forget --restore <id>`, never a purge.

  Both rules are measured (such reports cost an extraction each and almost never gave a memory used; such states stayed live up to 24 days after the item closed) and narrow (one source or one kind, one rule); widening either, or adding another automatic deletion or retirement, needs its own decision.
- Claude Code's files are edited only through the config editor: a copy of each file first, a byte-level patch, a write only if the file did not change meanwhile, and an undo.
- Secrets never travel in arguments or answers, and never reach a Claude session.

## Development

You need:

| Tool | Why |
|---|---|
| Go, the `toolchain` version in `go.mod` | builds and tests; an older Go downloads that toolchain by itself |
| a C compiler (`gcc` or `clang`) | `make test` runs the race detector, which needs cgo |
| `git` | some tests create repositories (project detection, transcript flush) |
| [golangci-lint](https://golangci-lint.run/) v2 | `make lint`; CI's version is in `.github/workflows/ci.yml` |
| `make` and `bash` | the Makefile and the scripts |

Optional:

| Tool | Without it |
|---|---|
| [gitleaks](https://github.com/gitleaks/gitleaks) | `make check` skips the secret scan and says so; CI runs it |
| `minisign` | the tests that check signatures with the real minisign skip; CI installs it |
| `openssl`, `curl` | the `install.sh` tests that use them skip |
| Docker with Compose v2 | needed only by the scripts that start a server (`scripts/sandbox.sh`, `scripts/fresh-install.sh` and the other proofs); `make test` and `make check` never touch Docker |

The first `make check` downloads the modules and builds the race runtime: count a few minutes; later runs take about a minute and a half.

Every `make` target runs Go on 4 CPUs (`GOMAXPROCS`, and `golangci-lint --concurrency`), CI's runner size, so the machine stays usable while the race-detector tests run. `JOBS=<n>` changes it (`make check JOBS=8`); a `GOMAXPROCS` of your own does not.

| Command | Does |
|---|---|
| `make check` | the whole gate below, in one command |
| `make build` | builds `bin/backsight`, versioned by `git describe` without the tag's `v` (`0.1.27-m7`, as a release names it), so the two kinds of build count as one version on the Releases page |
| `make test` | runs every test with the race detector, then without it the tests on a year of generated history, which skip under it (`make test-sweep`: the dashboard's page sweep and page reads, the metrics views) |
| `make test-shard SHARD=<i> SHARDS=<n>` | runs slice `i` (from 0) of `n` of `make test`'s race-detector run, as CI does in parallel jobs; each test is in exactly one slice (`scripts/testshard`), the slices balanced by the tests' recorded times |
| `make test-durations [RUN=<id>]` | records those times (`scripts/testshard/durations.txt`) from the times each `test-race` slice of a CI run uploads (main's latest successful run by default; needs `gh`), refused if a slice is missing or a test failed; a test added since counts 0.05 s, so re-record when CI's slices drift apart |
| `make test-hooks` | runs the packages with test-only code (the `testhooks` build tag) with that tag, and vets them with it for Linux and Windows |
| `make lint` | runs golangci-lint |
| `make cross` | compiles and vets the four release targets (linux/amd64, linux/arm64, darwin/arm64, windows/amd64) |
| `make leaks` | scans the Git history for secrets |
| `make licenses` | regenerates `internal/licenses/THIRD_PARTY_LICENSES` from `go.mod`: run it after adding or updating a dependency and commit the file (CI and the release refuse a stale one, and a module without a license file) |

The code lives under `internal/`, one package per concern; `internal/cli` wires the commands.

## Never touch your own install

A development build must never run against the backsight install you use every day. Give every manual run its own directories:

```sh
HOME=/tmp/bs-dev/home BACKSIGHT_HOME=/tmp/bs-dev/backsight ./bin/backsight doctor
```

Scripts that start a server (`scripts/sandbox.sh`, `scripts/fresh-install.sh` and the other proofs) take their Compose project and ports from `scripts/ports.sh`, below 32768 and away from the default ports 8888 and 9999. They use Hindsight's mock LLM, so they cost nothing, and remove their stack afterwards. Never give a scratch stack the Compose project name `backsight`: that is the real install's.

## The Codex harness

`scripts/codex/run.sh` runs a real Codex CLI (a pinned, checksum-verified release) against this tree inside a container, with a deterministic fake model and a scratch memory server: no model account, no cost, and nothing on your own `~/.codex` or backsight install, since `CODEX_HOME` and `BACKSIGHT_HOME` live in the container. By default it records what Codex produces (hook payloads, backsight's hook answers, MCP traffic, model requests, rollouts) as the fixtures in `internal/testdata/codex/<version>/`; `HARNESS_CMD=bash` gives a shell in the prepared container instead. Its README (`scripts/codex/README.md`) lists the pieces. Record again after a Codex upgrade and compare.

## The Mistral Vibe harness

`scripts/vibe/run.sh` runs a real Mistral Vibe (a pinned, checksum-verified release) against this tree inside a container, with a deterministic fake model and a scratch memory server: no model account, no cost, and nothing on your own `~/.vibe` or backsight install, since `VIBE_HOME` and `BACKSIGHT_HOME` live in the container. Its README (`scripts/vibe/README.md`) lists the pieces, including the fresh-install chain CI runs (job `vibe-chain`, `scripts/vibe/chain.sh`) and the default-home proof. Record again after a Vibe upgrade and compare.

## The M6 VM bench

`scripts/vm-bench.sh` proves on two libvirt VMs what several PCs sharing one memory need (decision 0073, block 4): `server install --ssh` to a fresh host, two clients on one server, Claude Code on one PC and Codex on the other sharing that memory (`codex-claude`: what each stores, the other recalls), a session never stored twice, a laptop offline, key rotation, restore and purge seen by both clients, and the prompt hook's latency at 0, 20 and 80 ms. It runs only by hand, when a change touches what clients share; never on CI, from a timer or a hook (it refuses when `CI` or `GITHUB_ACTIONS` is set). CI re-runs the `two-clients`, `codex-claude`, dedup and rotation checks on every pull request that changes more than documentation with `scripts/m6-chain.sh` instead, client homes on the runner.

Prerequisites: libvirt on `qemu:///system` with your user in the `libvirt` group, its `default` network and pool active, `virt-install` that knows `ubuntu24.04`, `xorriso`, `minisign`, `jq`, Go, and 16 GiB of `MemAvailable` and 80 GiB free in the pool (`up` refuses otherwise). `run` with `codex-claude` downloads client B's Codex, the harness's pinned release, under `cache/codex` (`scripts/codex/fetch.sh`, its sha256 checked) and runs it against the fake model, no paid one. `run` also needs the host's `npm` 11 or newer (Node 24): it installs client B's Claude Code under the bench's `cache/` with `npm install --allow-scripts`, which older npm lacks (`up` does not check it, so an older one fails at `run`, after the reset and the build).

| Command | What it does |
|---|---|
| `scripts/vm-bench.sh up` | downloads the pinned Ubuntu 24.04 cloud image once (checksum verified), boots `bs-m6-server` (4 vCPU, 8 GB, Docker) and `bs-m6-client` (2 vCPU, 4 GB, the `claude` CLI, real systemd timers), and snapshots them as `bs-m6-clean` |
| `scripts/vm-bench.sh run [check…]` | resets both VMs to `bs-m6-clean`, builds this tree and a signed release with a throwaway key, installs the server through `server install --ssh` from the client, then runs the checks named (default: all); the table goes to `results/<UTC stamp>.md` and stops at the first FAIL |
| `scripts/vm-bench.sh reset` | both VMs back to `bs-m6-clean` |
| `scripts/vm-bench.sh ssh <vm> [cmd]` | a shell on `server` or `client` (`server-bs`, `client-bs`: the user `bs`) |
| `scripts/vm-bench.sh status` | the domains, their states, addresses and snapshot |
| `scripts/vm-bench.sh down [--purge]` | removes every `bs-m6-*` domain, snapshot and volume, and the bench directory but its `results/` and `cache/` (`--purge`: `cache/` too) |

The bench lives in `${XDG_STATE_HOME:-~/.local/state}/bs-m6` (`BS_M6_DIR` overrides it; its last component must be `bs-m6`, and it must not be a symlink: the script refuses any other with exit 2). It never reads or writes your `~/.ssh`, `~/.claude` or install: every ssh uses the bench's own config, key and `known_hosts`, whose host keys the bench generated, so nothing is trusted on first use. The second client, B, is an isolated home on this machine (fresh-install's isolation); it joins with `connect` and is refused any `server` command or `--ssh`. The LLM is Hindsight's mock: a run costs nothing.

## The gate

Before every commit, `make check` must pass. It runs, and stops at the first failure:

- `gofmt -l .` (it must list nothing) and `go vet ./...`;
- `make lint`, `make test` and `make test-hooks`;
- `scripts/third-party-licenses.sh --check` (the embedded licenses file is current);
- `make cross`;
- `gitleaks dir . --no-banner --redact`, when gitleaks is installed.

Run `bash -n` on every shell script you change. CI (`.github/workflows/ci.yml`) runs the tests, a signed snapshot release with a throwaway key, the sandbox tests and the fresh-install chain: setup from nothing, verify, store and search, backup and restore, update with rolled-back failures, undo and uninstall; the M6 chain (`scripts/m6-chain.sh`): a server and two client homes, Claude Code and Codex sharing it, the dedup and key-rotation proofs; Codex's fresh-install chain (job `codex-chain`, `scripts/codex/chain.sh` in the harness of `scripts/codex/run.sh`): a real Codex CLI against a fake model, setup, hook trust, a session, the recall, a credit, the flush, update, undo and uninstall; Vibe's fresh-install chain (job `vibe-chain`, `scripts/vibe/chain.sh` in the harness of `scripts/vibe/run.sh`): a real Mistral Vibe against a fake model, setup, a session, the recall, a credit, update, undo and uninstall; and the macOS chain (`scripts/macos-chain.sh`), on a Mac: install, connect to a real Hindsight server with a fake model, Claude Code's hooks, the memory tools, the launchd agents, the dashboard and uninstall. It uses the real home directory, so it refuses to run outside CI unless you set `MACOS_CHAIN_REAL_HOME=1`, and never over an existing install.

CI runs its jobs side by side: the race-detector tests in four slices (`make test-shard`), the Windows tests in three (in PowerShell: Git Bash would let Go read past a deny ACE), the macOS tests in three (the tests of the native runtime and of the Linux-only scripts skip there), and the `testhooks` run, `make test-sweep` and the cross-compilation in jobs of their own; the required check `test` passes once all of the Linux ones have. A pull request that changes only documentation (the Markdown of `docs/` and of the repository's root, `scripts/ci-docs-only.sh`) skips the Windows and macOS tests, the macOS chain, the M6 chain, the Codex chain, the Vibe chain and the native chains; the sandbox tests and the fresh-install chain still run, as they search the embedded docs. A newer push to a pull request cancels its older run.

Every Monday, `.github/workflows/price-drift.yml` compares the binary's price table (`internal/retain/estimate.go`) with LiteLLM's public list (`scripts/pricedrift`) and opens an issue, or updates the open one, when a price differs. Check the price on the provider's own pricing page before changing the table: LiteLLM is a community list, and its numbers never reach the binary on their own.

## Tests

- Each test must fail when the behaviour it guards is missing or wrong: assert the observable outcome (exit code, output, files written), not the implementation.
- Cover the refusals and edge cases, not only the happy path.
- No test may fail because of wall-clock time: no speed budget, no elapsed-time check of a deadline, no deadline of the test's own on a wait (`go test -timeout` is the only hang guard), no ordering by sleeps. Inject the clock or a tiny deadline and assert the outcome; wait on a channel, a file or a hook. Bound the work instead when it matters (the reads a page makes, the lines a catch-up reads, a query plan), and measure speed with benchmarks (`go test -bench`), outside the gate. `make lint` refuses `time.Since`, `time.Until`, `time.After` and timers in a test file (forbidigo); a use that cannot fail a test (a log line, a negative wait, a fake's delay) says why in its `//nolint:forbidigo` comment.
- Write the test first and watch it fail.
- A change to how recall ranks memories, or to the bank's texts, is measured by the temporal set (`internal/temporalset`): CI's sandbox job runs it on a seeded bank and fails when a subject the recorded baseline (`internal/temporalset/baseline.json`) ranked current-first by a clear margin (a score ahead by more than 0.005, or a win by date well inside `recall.date_tiebreak`) now ranks a superseded value first, when current-first@1 falls below the baseline's, or when more cases show a superseded value in their top 3. Run it with `scripts/sandbox.sh`; `TEMPORAL_VARIANTS=1` on that run also logs how the ranking variants compare (the tie-break at three margins, the server's final score, blends with its recency term), to weigh a ranking change again; a change that improves it records the new floor with `TEMPORAL_BASELINE_OUT=<file>` on that run and commits the file as the baseline. Re-record it the same way after a Hindsight pin bump or a renamed case or document id in the fixture: either can move scores or tie order without anything getting worse.
- A Hindsight pin bump also re-checks the bank's observation text with `scripts/replay-bank-texts.sh` (a scratch server and a real model; it reads the API key on stdin): the text names fields of Hindsight 1.3.1's consolidation answer (`new`, `changes`), and a new prompt can bring back one observation per facet.
- A test that needs a metrics index but does not test its building or its migrations calls `indextest.Seed` (`internal/index/indextest`) on its directories before the first open: it gets a copy of an empty index already at the head, where a build from nothing runs every migration (close to a second under the race detector, paid once per test).
- Build tags `testkey` and `testhooks` exist only for tests and CI; a release build refuses both (`make verify-keys`). Code that makes backsight fail on purpose (a failing migration or server smoke, the `BACKSIGHT_HOOK_CHAOS` switch of hook children) lives in `testhooks` files with a no-op twin, so no environment variable can trigger it in a release.

## Documentation

- `docs/*.md` is the user documentation: one file per topic. It is published on GitHub and embedded in the binary, where `backsight guide` browses it and indexes each `##` section for search. So:
  - keep `##` headings stable, and make each section readable on its own;
  - plain Markdown only: no front matter, no HTML.
- A test (`internal/cli/docs_commands_test.go`) checks that every backsight command and flag written in code (inline or in a code block) in `README.md`, `CONTRIBUTING.md`, `SECURITY.md` and `docs/*.md` exists in the command tree. Rename a command or a flag, and the docs must follow.
- `docs/compatibility.md`'s `## Current` section and `SECURITY.md`'s keys are checked against what the binary pins and trusts (`internal/cli/release_docs_test.go`). The README's Hindsight badge is checked against the same pin.
- `docs/agent-guide.md` is for coding agents that install backsight; keep it in line with the other docs.
- `docs/spec/` is the specification and decision record ([docs/spec/README.md](docs/spec/README.md)): the `decision NNNN` the code cites is `docs/spec/decisions/NNNN-*.md`. It is not embedded in the binary. New behaviour starts there: propose a decision by pull request before the code.
- Text a user sees (help, setup questions, errors, doctor checks, generated files, release notes) names no design record, experiment, milestone or spec section: users cannot look them up. Say the reason in plain words instead. `internal/cli/publictext_test.go` enforces it; code comments may cite them.

## The agent contract

Every command accepts `--json` and prints one envelope `{schema_version, command, ok, data | error}`. Exit codes: `0` ok, `2` invalid invocation, `10` needs the user, `20` blocked by the environment, `30` failed and rolled back, `40` partial and resumable. Commands that change configuration, user files or the server's setup take `--plan`; data operations (`secret set`, `backup create`, `store`, `forget <id>`) do not; commands that can prompt take `--non-interactive`. Details for users: [docs/commands.md](docs/commands.md#conventions).

## Dependency updates

A Dependabot `gomod` PR that changes `go.mod` fails `TestThirdPartyLicensesAreCurrent` until the embedded licenses file is regenerated. Fix it on the PR's branch with one line:

```sh
gh pr checkout <n> && make licenses && git commit -am "🔧 Regenerate the third-party licenses" && git push
```

This is deliberately not automated. A workflow that pushes to a Dependabot branch needs `contents: write`, which Dependabot-triggered `pull_request` runs do not get; `pull_request_target` would grant it, but then runs the PR's code with a write token. Commits pushed with `GITHUB_TOKEN` also do not start new CI runs. Read the changelog of the updated modules too: a license change is visible in the regenerated file.

## Commits and pull requests

- Commit subjects start with a [gitmoji](https://gitmoji.dev/) (`✨` feature, `🐛` fix, `📝` docs, `✅` tests, `💚` CI, `🔒` security), then a sentence in the imperative.
- One topic per pull request, with what changed, how it was tested, and the issue it closes.
- Security problems: see [SECURITY.md](SECURITY.md), not a public issue.

## Verifying a release

Every archive and `checksums.txt` carry a minisign signature. With the public key from this repository:

```sh
minisign -Vm checksums.txt -p minisign.pub
sha256sum -c --ignore-missing checksums.txt
```

`checksums.txt` lists the archives and the bare binaries. `install.sh` keeps it with its signature next to the installed binary, which checks itself against it on its first run (`backsight doctor`, check `binary`).

`minisign.next.pub` is the next key. Binaries embed both (`internal/signing`, listed by `backsight version --json`), so a key rotation needs no trust reset; the release stops if its binary trusts any other key. Releases are built only from tags on `main`, by actions pinned to commit SHAs. See [SECURITY.md](SECURITY.md#release-signing) for key rotation.

Maintainers: `make snapshot` builds and signs locally with a throwaway key (never the release key, which only `.github/workflows/release.yml` holds), and tags `v*` publish through that workflow. Before tagging, write the release notes in `docs/releases/<tag>.md` (what changed for users, requirements, known limits) and add the tag's row to `docs/compatibility.md`'s Releases table: the workflow refuses a tag without either, and publishes the notes as the release's description.
