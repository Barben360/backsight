# Mistral API provider core Implementation Plan

**REQUIRED SUB-SKILL:** Use superpowers:test-driven-development before implementing this plan.

**Goal:** Deliver a distinct Mistral API-key setup identity, normalized to Hindsight's native OpenAI-compatible configuration, with working Mistral Small 4 (`mistral-small-2603`) support on the existing `bst1` remote-token format. This stage also builds the key-scope, display and pricing seams used by the Mistral 5 stages.

**Architecture:** Setup answers keep a public preset id (`mistral`) separate from the native provider (`openai`). One normalization helper feeds setup, direct install, SSH and printed commands; one reverse mapping recovers the preset from provider plus base-URL host during adoption/reconfigure. The TOML remains the native triple, with no preset or capability key. An optional, additive setup-record field records only a non-secret key-scope hash and confirmation bit.

**Tech Stack:** Go, Cobra, TOML (`github.com/pelletier/go-toml/v2`), existing setup/config/server/test fixtures, Markdown docs, `make check`.

**Spec:** `docs/superpowers/specs/2027-01-01-mistral-api-provider-design.md` §§7.1, 7.3 (display only), 7.5, 7.6 (Small 4 row), 7.7 and 8.1/8.2/8.8/8.9.

**Stage boundary:** The intermediate preset default is Small 4 so this stage is independently usable without Preview consent or Mistral 5 rendering. Plan `2027-01-01-mistral5-local.md` changes the default to Flash and adds Nano/Flash. Do not release this stage alone as the completed issue.

## Global Constraints

- Write each test first, run it and watch it fail for the expected reason, then implement the smallest change that passes.
- Never put the Mistral key in command arguments, test fixtures, logs, chat or agent context. Manual key input uses only the approved `pass show … | BACKSIGHT_HOME=<isolated> … secret set llm_api_key` pipe.
- Development commands use isolated `HOME`/`BACKSIGHT_HOME`; no development run touches the real install. Scratch Compose projects and ports follow `scripts/ports.sh`, scheduler and backups are off, and no scratch project is named `backsight`.
- Ordinary tests and CI use fakes or Hindsight's mock LLM; no paid provider call.
- Existing providers and custom OpenAI-compatible endpoints keep their current behavior. In particular, native `provider="openai"` must never become setup id `mistral` unless the normalized endpoint host is `api.mistral.ai`.
- No new TOML preset/capability key. Additive JSON fields in `setup.json` keep `RecordVersion = 1`; missing fields mean “not recorded”, not a schema error. `setup.Record` gains the same unknown-field preservation as `state.State`, so an older binary's rewrite cannot silently drop the new fields.
- User-visible text names no decision, spec or milestone id. Every documented command/flag must exist.
- Run focused tests after each task and `make check` before every commit. Commit only the task's listed files with the repository's gitmoji and any trailer required by the executing harness. No push or PR without the author's explicit go-ahead.

## Review Focus

- Two presets must not share answer id `openai`.
- Normalization and reverse mapping must agree at every writer and reader.
- Key-scope confirmation must distinguish Mistral from OpenAI and endpoint-host changes, but not model-only changes.
- A standalone `secret set` must not invent setup steps, undo actions or a resumable setup run.
- The first Mistral price row and the `mistral/` pricedrift prefix must land together.

## Tasks

### Task 1: Record the approved decision and target SPEC before product code

**Files:**
- Create `docs/spec/decisions/0106-mistral-api-provider.md`.
- Edit `docs/spec/decisions/INDEX.md`, `docs/spec/SPEC.md` (§§11.2/11.3, 12, 13 and Appendix A.1/A.2/A.3 as applicable).
- Edit `docs/superpowers/specs/2027-01-01-mistral-api-provider-design.md` only to link the three plans.

**Test:** Documentation-only change; run `go test ./internal/cli -run 'Test(PublicText|Docs|ReleaseDocs)'` and inspect the SPEC diff against every approved design section.

**Implement:**
- Create decision 0106 with status `proposed`, issue #520, the approved native OpenAI-compatible route, Flash final default, Preview consent, `bst2` credential epochs, key reconfirmation, prices and rollback guard. Include the plans' optional reasoning setting, bootstrap HostID and crash-safe pending-rotation record as implementation details. Record the three-stage implementation order without changing the approved target behavior.
- Amend SPEC and INDEX for the target behavior and additive `setup.json`, `state.json` and pending `secrets.toml` fields. Do not mark anything “as built” yet.
- Link plans `2027-01-01-mistral-provider-core.md`, `2027-01-01-mistral5-local.md` and `2027-01-01-mistral5-remote-consent.md` from the design.

**Verify:** `git diff --check` and the focused docs/public-text tests.

### Task 2: Split preset identity from native provider and normalize every writer

**Files:**
- `internal/setup/questions.go`, `internal/setup/questions_test.go`
- `internal/cli/server.go`, `internal/cli/setup.go`, `internal/cli/server_test.go`, `internal/cli/setup_test.go`

**Test:** Add table tests for `Preset.AnswerID()`, `PresetFor("mistral")`, native normalization, direct-install defaults and normalized conflicts. Include Mistral versus OpenAI, omitted model/base URL, explicit overrides and a custom URL. Watch them fail before implementation.

**Implement:**
- Add `Preset.ID` and `AnswerID()`; existing presets default to their current provider id. Add `Normalized() (provider, model, baseURL string)` or an equivalent single helper.
- Change `PresetFor` to look up `AnswerID()`, never native `Provider`, and emit provider options with `Option{Value: p.AnswerID(), …}`; this removes the two-native-`openai` ambiguity explicitly.
- Add the intermediate Mistral preset: id `mistral`, native `openai`, model `mistral-small-2603`, base URL `https://api.mistral.ai/v1`, label `Mistral API key`.
- Route provider options, `setupConfig`, `initialConfig`, `configFromFlags` and `conflicts` through the helper. Direct install applies preset model/base URL when omitted; explicit flags win; conflicts compare normalized native values.
- Keep `config.RequiredSecrets` unchanged: native `openai` already requires `llm_api_key`.

**Verify:** `go test ./internal/setup ./internal/cli -run 'Test(Provider|Preset|ServerInstall|Setup)'`.

### Task 3: Reverse-map adoption/reconfigure and normalize SSH/printed commands

**Files:**
- `internal/setup/questions.go` (`configAnswers`, saved-answer invalidation), `internal/setup/questions_test.go`
- `internal/cli/setup.go`, `internal/cli/setup_test.go`
- `internal/cli/server_ssh_install.go`, `internal/cli/server_ssh_test.go`
- `internal/cli/server_print_commands.go`, `internal/cli/server_print_commands_test.go`

**Test:** Add adoption/reconfigure cases for native Mistral triple → `mistral`, native OpenAI triple → `openai`, custom endpoint → free-text OpenAI-compatible identity, and model-only changes retaining Mistral identity. Add SSH/print tests proving the alias is normalized and key requirements use the normalized provider.

**Implement:**
- Add one `IdentityForConfig(config.LLM) (answerID, normalizedBaseHost string)` helper shared by adoption and key scope. Match Mistral by native provider **and** normalized base-URL host; use the model only as a display fallback, not as permission to claim an arbitrary endpoint is Mistral.
- Update both provider-change invalidation lists (`setup.Resolve` and cli `resolve`) without yet adding Preview answers.
- Thread normalized answers through `hostAnswers`, `installFlagAnswers`, `checkAnswers`, `printCommands` and keyless/key-needed decisions.

**Verify:** `go test ./internal/setup ./internal/cli -run 'Test(AnExistingConfig|SavedModel|SetupAdopts|SetupKeeps|SSHInstall|PrintCommands)'`.

### Task 4: Add backward-compatible LLM-key scope confirmation

**Files:**
- `internal/setup/record.go`, new `internal/setup/record_test.go`
- `internal/cli/secret.go`, `internal/cli/secret_test.go`
- `internal/cli/setup.go`, `internal/cli/server.go`, `internal/cli/server_ssh_install.go` and their tests

**Test:** Write cases for scope-hash stability, Mistral↔OpenAI, endpoint-host change, model-only change, missing/legacy record, standalone `secret set`, adoption after a passing provider check, and stop-before-server-start/send on an unconfirmed changed scope. Round-trip a new record through a legacy-shaped decoder and rewrite it; unknown new fields must survive.

**Implement:**
- Mirror `state.State`'s unknown-field `extra` preservation in `setup.Record`'s custom JSON load/save, with tests for unknown-field retention and no duplicate known keys.
- Add optional `Record.LLMKey *LLMKeyConfirmation` tagged `json:"llm_key,omitempty"`, with `scope_sha256` and `confirmed`; keep `RecordVersion = 1`. Hash a length-prefixed setup answer id plus normalized base-URL host with SHA-256; never store key material or a key fingerprint.
- Add helpers such as `LLMKeyScope(answerID, baseURL)` and `Record.LLMKeyConfirmed(answerID, baseURL)`. A missing record/field is unconfirmed.
- After a successful `secret set llm_api_key`, confirm the current normalized scope in `setup.json`. If no record exists, create only a minimal finished record with no answers, steps or undo entries; tests prove it does not become resumable/undoable setup work.
- Setup, direct install and SSH check confirmation before server start or sends and return exit 10 with `backsight secret set llm_api_key` when the scope changed. The subsequent provider check still validates the key.
- Adoption records the current scope only after `checkProvider` passes. Model-only changes retain confirmation.

**Verify:** `go test ./internal/setup ./internal/cli -run 'Test(Record|SecretSet|SetupStops|SetupRecovers|ServerInstall|SSHInstall)'`.

### Task 5: Add one display identity helper and apply it to native-id surfaces

**Files:**
- New `internal/config/mistral.go`, new `internal/config/mistral_test.go` (shared pure helpers; avoids package cycles)
- `internal/server/provider.go`, `internal/server/provider_test.go`
- `internal/cli/server.go`, `internal/cli/connect.go`, `internal/cli/setup.go`, `internal/cli/hook_session.go` and tests
- `internal/instructions/client.go`, `internal/instructions/client_test.go` only if the notice helper itself needs a signature change
- `internal/doctor/price.go`, `internal/doctor/price_test.go`

**Test:** Table-drive endpoint-host and known `mistral-` model-prefix fallback, including remote clients that have no base URL, custom endpoints and non-Mistral models.

**Implement:**
- Add `LLM.DisplayProvider()` (or equivalent) returning `mistral` for normalized `api.mistral.ai` or a known Mistral model prefix, otherwise the native provider.
- Use it in provider-check results/errors, install and `server llm check` output, setup plan text, connect plan text, doctor pricing guidance and the first-session/SessionStart notice (`hook_session.go` passes `h.cfg.LLM.DisplayProvider()` to `instructions.FirstSessionNoticeFor`). Do not add a credential-bearing base URL to tokens.

**Verify:** `go test ./internal/config ./internal/server ./internal/doctor ./internal/cli -run 'Test(Mistral|ProviderCheck|ServerLLMCheck|Connect|Price|Setup)'`.

### Task 6: Add Small 4 pricing and atomic price-drift coverage

**Files:**
- `internal/retain/estimate.go`, `internal/retain/estimate_test.go`
- `scripts/pricedrift/main.go`, `scripts/pricedrift/main_test.go`
- `internal/doctor/price_test.go`, `internal/cli/stats_test.go`, `internal/cli/backfill_test.go`

**Test:** Add the exact Small 4 row and a `mistral/mistral-small-2603` drift fixture; prove zero cache-write surcharge, known-price stats/doctor behavior, and a backfill `--max-cost` pause computed with the Small 4 price rather than an unknown-price zero cost.

**Implement:**
- Add `mistral-small-2603`: input `0.15`, cached `0.015`, output `0.60` USD per million, `Write: 0`.
- Add `mistral/` to `scripts/pricedrift` prefixes in the same change. Flash/Nano rows and aliases arrive in the Mistral 5 plan.

**Verify:** `go test ./internal/retain ./internal/doctor ./internal/cli ./scripts/pricedrift -run 'Test(Prices|Price|Stats|MatchingList|EachChanged|TableNames|Run)'`.

### Task 7: Document the core lane and run the stage gate

**Files:**
- `README.md`, `docs/install.md`, `docs/configuration.md`, `docs/privacy.md`, `docs/commands.md`, `docs/troubleshooting.md`, `docs/several-pcs.md`, `docs/agent-guide.md`, `docs/vibe.md`, `docs/compatibility.md` as applicable.

**Test:** Run docs command/public-text/release-docs tests and inspect every changed command example.

**Implement:**
- Document the Mistral API-key lane and Small 4 as this stage's selectable GA model, native configuration, key reconfirmation and the fact that remote tokens remain `bst1`.
- State explicitly in `docs/vibe.md` that Mistral Vibe subscription/client authentication is not a Mistral extraction API key.
- Leave Flash/Nano, Preview terms and `bst2` documentation to their implementing plans; do not document flags or behavior that do not exist yet.

**Verify:**
```bash
go test ./internal/setup ./internal/config ./internal/server ./internal/retain ./internal/doctor ./internal/cli ./scripts/pricedrift
make check
git diff --check
```

## Stage Acceptance

- Fresh setup and direct install can select Mistral Small 4 and write exactly native `openai` + `mistral-small-2603` + `https://api.mistral.ai/v1`.
- Adoption/reconfigure, SSH and printed commands preserve the distinct identity.
- Key-scope tests prove all required reconfirmation cases and no secret leakage.
- Existing provider tests and render goldens remain untouched and passing.
- Small 4 price lookup and weekly drift lookup work; no paid call was made.
