# Mistral 5 local compatibility and host consent Implementation Plan

**REQUIRED SUB-SKILL:** Use superpowers:test-driven-development before implementing this plan.

**Goal:** Change the Mistral preset default to Mistral 5 Flash, add Flash/Nano request compatibility on Docker and native runtimes, require informed Public Preview acknowledgment, protect every bulk send, and add crash-safe host consent rotation plus `bst2` issuance. Local Flash/Nano works at stage end; remote clients fail closed until the next plan adds their decoder and acknowledgment.

**Architecture:** A shared helper recognizes exactly four Mistral 5 ids. `hindsightEnv` emits temperature omissions only for them. Optional `llm.reasoning_effort` is validated and rendered only for Mistral 5. Additive host state records native provider, model, normalized endpoint host, terms, random `ConsentEpoch` and acknowledgment. A write-ahead pending-rotation record in `secrets.toml` holds the previous server key and both configuration/consent scopes, so a crash cannot pair an old key with a new epoch. Consent-bearing tokens use `bst2`; other tokens remain byte-compatible `bst1`.

**Tech Stack:** Go, Docker/native renderers and goldens, Cobra setup/update/token commands, additive JSON state, atomic TOML secret updates, fault-injection tests, Markdown docs, `make check`.

**Spec:** Design §§7.2, 7.3 (host/token half), 7.4, 7.6 (Mistral 5 rows), 7.7 and 8.3/8.4/8.5/8.6/8.7/8.8/8.9.

**Commit boundary:** This is **one atomic stage commit**. Tasks are bite-sized and test-first, but do not make intermediate commits and do not run setup/server/send commands against any home until every task and the stage gate pass. Partial states would expose Preview data or issue the wrong token format. No release is cut between this stage and the remote-client plan.

## Global Constraints

- Follow the core plan's test-first, isolation, secret-handling and no-push rules. Run focused tests after each task and `make check` before the single stage commit.
- Do not regenerate existing Docker/native goldens for old configurations. Their byte-for-byte unchanged pass is the no-regression proof.
- Recognized Mistral 5 ids are exactly `mistral-5-flash`, `mistral-5-0-flash`, `mistral-5-nano` and `mistral-5-0-nano`.
- Reasoning effort is unset by default. Explicit values are only `low`, `high` or `max`; no temperature/reasoning change applies to other models. Empty effort is omitted from TOML/env. Docs state that pre-v1.17 binaries refuse a config with explicit `llm.reasoning_effort` because their TOML decoder is strict.
- Use `ConsentEpoch`, never bare `Epoch`, which already means restore epoch.
- Terms version is `2027-01-01`; kind is `mistral-public-preview`; notice URL is `https://legal.mistral.ai/terms/commercial-terms-of-service/`. Prompts also link `https://docs.mistral.ai/inference/model-lifecycle` and name possible training use, no data-collection opt-out and no ZDR.
- Redaction, CLI token masking and token-argument refusal recognize `bst2` before any code can issue one. No Mistral 5 `bst1` fallback exists at any committed stage boundary.
- Acknowledgment precedes config/secret/send changes. Direct `server install` also requires it **before the config write**. Provider, model, normalized endpoint-host, terms or epoch change invalidates the scope and forces fresh acknowledgment plus rotation. No per-client server database or proxy.
- A pending rotation blocks render/start/expose/token/send until recovery finishes. Recovery restores the previous key, LLM config and consent record; failure leaves the pending record and an explicit recovery error, never a token.
- Ordinary tests and CI use fakes/mock LLM and make no paid call.

## Review Focus

- All four ids and only those ids get the six temperature omissions; the pinned v1.3.1 env example is checked for the complete per-operation set.
- Empty reasoning effort is omitted; invalid values and non-Mistral-5 use are refused.
- Automatic rollback refuses a pre-v1.17.0 or unparseable previous binary before restoring files, stopping/restarting the server or moving the shim.
- Host render/start/expose/token paths cannot bypass a missing/mismatched consent record or a pending rotation.
- Crash injection at every rotation write proves that old-key/new-epoch pairing and token issuance are impossible.
- `bst1` encoding remains unchanged; older decoders reject `bst2`; neither prefix nor metadata leaks a key.
- Every manual, unattended, reconcile and historical bulk path is enumerated; ordinary already-consented operation is not repeatedly prompted.

## Tasks

### Task 1: Add Mistral 5 capabilities and optional reasoning configuration

**Files:**
- `internal/config/mistral.go`, `internal/config/mistral_test.go`, `internal/config/config.go`, `internal/config/config_test.go`
- `internal/cli/server.go`, `internal/cli/setup.go` only for config round-trip call sites and tests

**Test:** Table-drive the four ids, near-miss ids, Small 4 and other providers; reasoning values `""`, `low`, `high`, `max`, invalid values and non-Mistral-5 use; config round-trip with empty and explicit effort. Do not change the preset default in this task.

**Implement:**
- Add `IsMistral5Model(string) bool` and `ValidMistralReasoningEffort(model, effort string) error` to the shared helper from the core plan.
- Add `LLM.ReasoningEffort string` as `toml:"reasoning_effort,omitempty" json:"reasoning_effort,omitempty"`; validate it in `Config.ValidateOn`. This is an optional request setting, not a capability key.
- Preserve explicit effort across config-editor round-trips; clear it on provider/model changes where invalid. No setup question or new reasoning flag is added; `docs/configuration.md` documents the optional key in Task 8.

**Verify:** `go test ./internal/config ./internal/cli -run 'Test(Mistral|Validate|SetLLM|ServerInstall|Setup)'`.

### Task 2: Add scoped Preview acknowledgment and flip historical defaults to no

**Files:**
- `internal/setup/questions.go`, `internal/setup/record.go`, `internal/setup/questions_test.go`, `internal/setup/record_test.go`
- `internal/state/state.go`, new `internal/state/consent_test.go` for the bootstrap `ConsentHostID`
- `internal/cli/setup.go`, `internal/cli/server.go`, `internal/cli/setup_test.go`, `internal/cli/server_test.go`
- `internal/cli/server_print_commands.go`, `internal/cli/server_ssh_install.go` and tests (answer routing only)

**Test:** Required `ack_preview` for every Mistral 5 id; not required for Small 4/other providers; invalidation on provider, model, endpoint host or terms change; same scope resumes; refusal writes nothing. Direct install without acknowledgment exits 10 before `config.toml` exists. Backfill is `yes` today: prove Mistral 5 changes its default **and recommendation** to `no`; import/Codex-import also default and recommend `no`. New record fields survive a legacy-shaped decode/rewrite.

**Implement:**
- Add `ack_preview` to `known` and `PreviewQuestion(remote bool)`, modeled on `SubscriptionQuestion`, with the exact terms above and `Required: true`.
- Add optional `Record.PreviewConsents` tagged `json:"preview_consents,omitempty"`, keyed by a stable host/server id, with host id, server id when available, native provider, model, endpoint host, terms version, kind, notice URL and `ConsentEpoch`. Keep `RecordVersion = 1` and the unknown-field preservation added in the core plan.
- Bootstrap generates a random local `HostID` in additive host state tagged `json:"consent_host_id,omitempty"` before the first acknowledgment, because the bank's server id does not exist yet. Installation later binds that HostID to the bank server id; remote clients key their own records by token `ServerID` in the next plan.
- Ask before config/secrets/sends. Extend direct `server install` to accept `--answer ack_preview=yes` (currently SSH-only) and ask the same question interactively before its config step; noninteractive without it exits 10 before any write. Extend both invalidation lists and SSH/print allowlists/forwarding.
- For Mistral 5, explicitly change backfill from its current default/recommended `yes` to `no`/`no`; keep import and Codex-import at `no` and change Codex-import's recommendation to `no`. Historical questions appear only after Preview acknowledgment and carry separate cost/terms text.

**Verify:** `go test ./internal/setup ./internal/cli -run 'Test(ProviderShapes|Preview|Setup|ServerInstall|PrintCommands|SSHInstall|Record)'`.

### Task 3: Gate every historical, bulk, reconcile and unattended Preview send

**Files:**
- `internal/cli/reattribute.go`, `internal/cli/resend_failed.go`, `internal/cli/purge_again.go`, `internal/cli/retain.go`, `internal/cli/projects_fold.go`, `internal/cli/projects_fold_test.go`
- `internal/cli/backfill.go`, `internal/cli/import.go`, `internal/cli/import_tick.go`, `internal/cli/jobs.go`, `internal/cli/jobs_maintain.go`, `internal/cli/restore.go`
- `internal/retain/epoch.go` (`dropLost`), `internal/retain/flush.go` and their tests
- `internal/cli/setup.go`, `docs/commands.md`, `docs/privacy.md`, `docs/troubleshooting.md`

**Test:** Enumerate and prove each path: manual reattribute, resend-failed, purge-again, forced `retain flush --session` (`IgnoreSince`), retry-quarantine, backfill, file/Codex import, restore/reconcile `dropLost`, jobs-tick backfill/import branches, daily `maintainReattribute`, and `projects fold` (whose moves make the server consolidate again and which already has `--allow-subscription`). Ordinary current-session append/flush remains covered by the existing acknowledgment. `guardTick`/`guardMaintain` are purge/delete guards, not send gates; test them separately.

**Implement:**
- Add `--allow-preview` to every manual bulk reprocessing command: reattribute, resend-failed, purge-again, forced flush, retry-quarantine, restore when it can resend, and `projects fold`. Require it on every invocation; never persist a global allow.
- Manual backfill/import require their explicit yes plus `--allow-preview`. Setup's historical answers default no; a yes records only that exact historical scope for the unattended queue.
- `newJobsTickCmd`'s backfill branch and `filesImportInTick` send only the recorded historical scope. Reconcile `dropLost` and daily `maintainReattribute` hold any resend for manual `--allow-preview`; scheduled jobs never inherit a manual flag. Purge guards hold unapproved purge-again work.
- Document every new flag in the same change so `docs_commands_test.go` passes.

**Verify:** `go test ./internal/retain ./internal/cli -run 'Test(Reattribute|Resend|PurgeAgain|Retry|Flush|Backfill|Import|Jobs|Maintain|Restore|Reconcile|DropLost|ProjectsFold|Setup)'`.

### Task 4: Render Mistral 5 temperatures and reasoning on Docker and native

**Files:**
- `internal/server/render.go`, `internal/server/render_test.go`
- `internal/server/native_units.go`, `internal/server/native_golden_test.go`, `internal/server/docker_golden_test.go`
- `internal/server/testdata/` only for new Mistral 5 fixtures, never regenerated old goldens

**Test:** For each of the four ids, assert all six variables are `none` and explicit reasoning renders `HINDSIGHT_API_LLM_REASONING_EFFORT`; empty effort emits nothing. Small 4 and existing providers have no new lines and no secret values appear.

**Implement:**
- In shared `hindsightEnv`, for Mistral 5 only write global `HINDSIGHT_API_LLM_TEMPERATURE=none` and `_VERIFICATION`, `_RETAIN`, `_REFLECT`, `_CONSOLIDATION`, `_MENTAL_MODEL_REFRESH`, each `none`.
- Write `HINDSIGHT_API_LLM_REASONING_EFFORT=<value>` only when explicitly configured.
- Re-check the pinned v1.3.1 `.env.example` and record that these are the complete global/per-operation temperature variables; do not rely only on the earlier spike.
- Keep every other model's output byte-for-byte unchanged.

**Verify:** `go test ./internal/server -run 'Test(Render|DockerRenderIsUnchanged|NativeRenderIsUnchanged|Redact)'`.

### Task 5: Add doctor conflict detection and the canonical v1.17.0 rollback guard

**Files:**
- New `internal/doctor/mistral.go`, `internal/doctor/mistral_test.go`, `internal/doctor/doctor.go`
- New `internal/server/capabilities.go` with `const Mistral5MinVersion = "1.17.0"`
- `internal/cli/update_apply.go`, `internal/cli/update_apply_test.go`, `internal/cli/pin_guard_test.go` as applicable
- `docs/update.md`, `docs/troubleshooting.md`, `docs/compatibility.md`

**Test:** Fake generated env/native env and Compose overrides with conflicting temperatures/reasoning. Simulate rollback with current and snapshotted Mistral 5 configs and previous `1.16.0`: exact exit 10 before any file restore, server call or shim change. Cover resume-from-marker, supported `1.17.0`, and unparseable `dev`/bare-hash previous versions (fail closed, exit 10).

**Implement:**
- Doctor reads generated Docker/native environment and the Compose override in backsight's server directory without editing it; name each conflict and fix.
- At the top of `updateRollback.run`, before `restoreFile`, `serverBack` or `pointShim`, inspect current config and the snapshotted config. Use canonical `release.Parse` + `release.Compare`, not the numeric client-tool `atLeast` helper. If the previous binary is older than `server.Mistral5MinVersion` or cannot be parsed, refuse exit 10 with “keep the newer binary or first select another model”. Task 7 extends this same guard to pending-rotation previous/next scopes.
- Resume-from-marker passes through the same guard. Document manual downgrade as unsupported for Mistral 5, including strict-TOML refusal of explicit `llm.reasoning_effort` by older binaries.

**Verify:** `go test ./internal/doctor ./internal/cli -run 'Test(Mistral|UpdateApply.*Rollback|UpdateApplyResume|PinGuard)'`.

### Task 6: Make `bst2` redaction and wire encoding safe, without issuing tokens

**Files:**
- `internal/redact/redact.go`, `internal/redact/redact_test.go`, `internal/redact/find_test.go`
- `internal/cli/cli.go`, `internal/cli/connect.go`, `internal/cli/server_ssh_install.go` and tests
- `scripts/m6-proofs.sh`, `scripts/m6-chain.sh` scrub helpers and shell tests
- `internal/token/token.go`, `internal/token/token_test.go`

**Test:** First add failing redaction/masking/argument-refusal cases for `bst2`; then wire tests proving nil-consent `bst1` bytes are unchanged, consent-bearing encoding uses `bst2`, metadata is complete, legacy `bst1`-only decoding rejects `bst2`, and String/JSON/errors never contain the API key.

**Implement:**
- In this order within the task: extend `backsight_token`, `tokenInText`, `looksLikeToken`/`refuseTokenArgs` and shell scrub/secret-hit patterns to both prefixes and prove them; only then add wire encoding.
- Add `PrefixV2 = "bst2."` and optional consent wire metadata containing only `ConsentEpoch`, terms version, kind and notice URL. `Encode` selects `bst2` only when consent is present; nil-consent encoding stays byte-identical.
- Keep the existing decoder `bst1`-only and do not change `connectionToken` or any issuance path in this task. The next task wires issuance after host state exists; the remote plan adds dispatched decoding and moves the generic wrong-prefix case to `bst3`.

**Verify:**
```bash
go test ./internal/redact ./internal/token ./internal/cli -run 'Test(TruePositives|Find|RoundTrip|Decode|NeverPrints|JSONNever|ConnectRefusesAToken|TokenInText)'
bash -n scripts/m6-proofs.sh scripts/m6-chain.sh
```

### Task 7: Add crash-safe host consent rotation and only then `bst2` issuance

**Files:**
- New `internal/consent/` shared types and tests (no imports from `config` or `state`, avoiding cycles)
- `internal/config/secrets.go`, `internal/config/secrets_test.go`
- `internal/state/state.go`, new `internal/state/consent_test.go`
- New `internal/cli/server_consent.go`, `internal/cli/server_consent_test.go`
- `internal/server/render.go`, `internal/server/render_test.go` for `server.Redact`
- `internal/cli/server_token.go`, `internal/cli/server.go` (`redacted`, `redactedTree`, `jsonEscaped`), `internal/cli/server_ssh_install.go` (`redactingWriter`), `internal/cli/report.go`/`report_test.go` (`secretValues`/`localSecretValues`), `internal/cli/setup.go`, `internal/cli/server_expose.go`, `internal/cli/restore.go`, `internal/cli/retain.go`, `internal/cli/update_apply.go` and tests
- `internal/retain/epoch.go`, `internal/retain/flush.go` and tests for the pending-rotation send gate
- `internal/token/token.go`, `internal/cli/server_token_test.go`

**Test:** Missing/mismatched native provider/model/normalized endpoint host/terms/epoch and every pending-rotation phase refuse render/start/expose/token/send before change. Entering Mistral 5 without ack refuses; provider, model, endpoint-host or terms change requires fresh ack/epoch, including hand-edited `llm.provider` and `llm.base_url`. Inject crashes after each secret/config/state/write/start/health step: no old-key/new-epoch token can be issued and no send occurs. Recovery restores previous key + LLM config + consent record; failed recovery leaves pending and names the recovery command. Switching away rotates to an ordinary credential and clears consent. Plant a pending previous key and prove it never appears in `Secrets.Format`, JSON, `redacted` errors, `server.Redact`, JSON-escaped forms, `redactingWriter`, `redact.Text` or `localSecretValues` output.

**Implement:**
- Add shared `consent.Record` and `consent.PendingRotation` types. `Record` carries the native provider, bootstrap HostID, normalized endpoint host (reusing core Task 3's `IdentityForConfig`) and binds the bank ServerID once `EnsureServerID` has run. `PendingRotation` carries a random rotation id/phase, previous and next LLM scopes, previous and next consent records, and `PreviousAPIKey` tagged `toml:"previous_api_key"`. Generate `ConsentEpoch` with `crypto/rand` (at least 128 bits); it is not a key fingerprint.
- Add optional `config.Secrets.PendingConsentRotation` tagged `toml:"pending_consent_rotation,omitempty"` in the mode-0600 secret store and optional `State.Consent *consent.Record` tagged `json:"consent,omitempty"`. Add `Secrets.RedactValues()` returning the five current values plus the pending previous key; use it in `server.Redact`, and extend `jsonEscaped` to deep-copy/escape the pending previous key for `redactedTree` and `redactingWriter`. Keep all format/JSON output boolean-only. Verify the generic nested-TOML walker in `secretValues`/`localSecretValues` also masks the pending key, extending it if a test exposes a miss. Older binaries' strict secrets decoder fails loud; automatic downgrade is already guarded.
- `requireConsentState` first refuses any pending rotation, then compares desired native provider/model/normalized endpoint host/terms/epoch/ack with active state. Non-Preview desired state is nil; Mistral 5 requires an exact acknowledged record. Call the same pending check from flusher construction/reconcile so no send path bypasses recovery, and extend Task 5's rollback guard to pending previous/next LLM scopes.
- Extend `rotateKey` into the shared rotation used by setup/install/`server token --rotate`:
  1. Under existing locks and after ack, atomically write `secrets.toml` with the new current API key **and** a complete pending record containing the old key and both scopes.
  2. Write the next LLM config, render/start, update active consent state, then wait for health and read the bank on the new key.
  3. Clear pending only after success; issue a token only after pending is clear.
  4. On any error, and on the next start/setup/token after a crash, run `recoverPendingRotation` under the same locks: restore previous config/key/state, redeploy and health-check the old configuration, then clear pending. If recovery fails, keep pending and refuse all normal operation with exit 20/40 and an explicit recovery action.
- Entering Mistral 5 or changing native provider/model/normalized endpoint host/terms requires `ack_preview=yes` and a fresh epoch/key. Switching away rotates to a fresh ordinary key and nil consent. Provider `llm_api_key` is separate and never printed/replaced by this flow.
- Only now make `connectionToken` copy active consent metadata and issue `bst2`; non-Preview hosts still emit byte-identical `bst1`. Never add base URL or the user's acknowledgment to the token.

**Verify:** `go test ./internal/consent ./internal/config ./internal/state ./internal/token ./internal/cli -run 'Test(Consent|Pending|Rotate|Recovery|Token|ServerStart|ServerRender|Expose|Setup|Restore|Secret)'`.

### Task 8: Enable Flash last, then add prices, caps, caveat and docs

**Files:**
- `internal/setup/questions.go`, `internal/setup/questions_test.go`
- `internal/retain/estimate.go`, `internal/retain/estimate_test.go`
- `scripts/pricedrift/main_test.go`, `internal/doctor/price_test.go`, `internal/cli/stats_test.go`, `internal/cli/backfill_test.go`
- `README.md`, `docs/install.md`, `docs/configuration.md`, `docs/privacy.md`, `docs/commands.md`, `docs/troubleshooting.md`, `docs/update.md`, `docs/agent-guide.md`, `docs/compatibility.md`

**Test:** Exact price/alias tables and drift fixtures; `Prices.Cost` charges thinking tokens as output; backfill `--max-cost` pauses using Flash's known price; preset/provider/model questions show the Preview caveat; docs command/public-text/release-docs tests.

**Implement:**
- Only now change the Mistral preset default to `mistral-5-flash`. Add `Preset.ModelOptions []Option` (fallback to the existing single option) offering Flash, Nano and Small 4, and set the **preset-level** `Caveat` as well as Flash/Nano option caveats to the prominent Public Preview terms.
- Add Flash `0.21/0.025/0.60`, Nano `0.105/0.0125/0.30` for both aliases, USD per million input/cached/output, no write surcharge. Small 4 remains `0.15/0.015/0.60`.
- Document Flash default, alternatives, optional reasoning and its strict-TOML downgrade behavior, Preview terms/no-opt-out/no-ZDR, every `--allow-preview` path, v1.17.0 minimum and manual-downgrade limitation. Leave remote join instructions to the next plan.

**Verify:**
```bash
go test ./internal/consent ./internal/config ./internal/server ./internal/state ./internal/token ./internal/redact ./internal/retain ./internal/doctor ./internal/cli ./scripts/pricedrift
make check
git diff --check
```

## Stage Acceptance

- Local Docker and native rendering tests pass for all four ids; all old goldens remain byte-identical.
- Flash becomes the default only after acknowledgment, bulk gates, rendering, rollback protection, redaction and crash-safe rotation are all present in the same atomic commit.
- Direct install, setup and SSH require Preview acknowledgment before config writes; historical defaults are no.
- Host mismatch tests cover provider, model, normalized endpoint host (including hand-edited `base_url`), terms and epoch; each requires fresh acknowledgment and rotation.
- Every audited manual/unattended/reconcile bulk path fails closed without its explicit opt-in.
- Crash-injection tests prove pending rotation cannot pair an old key with a new epoch or issue a token; recovery restores key + config + consent record.
- No Mistral 5 `bst1` token can be issued; redaction covers `bst2`; current clients fail closed until the next plan.
- All five price rows/aliases, thinking-token cost and spending-cap tests pass; `make check` passes without paid calls.
