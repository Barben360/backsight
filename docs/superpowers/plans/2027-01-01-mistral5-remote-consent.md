# Mistral 5 remote consent epochs Implementation Plan

**REQUIRED SUB-SKILL:** Use superpowers:test-driven-development before implementing this plan.

**Goal:** Complete remote Mistral 5 support by accepting versioned `bst2` tokens only with explicit Preview acknowledgment, preserving `bst1` for older/non-Preview hosts, and proving that key/epoch rotation locks out older clients while unsent sessions remain held. Finish documentation, automated two-client proofs and the manual real-key acceptance matrix.

**Architecture:** Connect first gains an acknowledgment gate for an injected consent-bearing token. Only then does dispatched decoding enable `bst2` on the wire. The existing `bst1` decoder remains a distinct legacy path; `bst2` requires validated consent metadata. Read-only probe, then acknowledgment, then any config/secret/cursor/binding write. Host state and crash-safe rotation come from the previous plan; no proxy or per-client server database is added.

**Tech Stack:** Go token/wire tests, connect/rotation/outage fixtures, setup records, SSH/print-command tests, M6 mock-LLM chain, isolated manual Docker/native proofs, `make check`.

**Spec:** Design §§7.3 (remote clients), 7.4, 7.7 and 8.5/8.6/8.7/8.9 plus the complete §8 acceptance matrix.

**Depends on:** `2027-01-01-mistral-provider-core.md` and `2027-01-01-mistral5-local.md`, including redaction-safe `bst2` issuance, pending-rotation recovery and the scoped setup record.

**Commit boundary:** Tasks 1–6 land as **one atomic stage commit**. In particular, client acknowledgment (Task 1) precedes enabled `bst2` decoding (Task 2). Do not make intermediate commits or run real connects until the automated stage gate passes. Manual proofs and release notes follow separately.

## Global Constraints

- Follow the earlier plans' test-first, isolation, secret-handling and no-push rules. Run focused tests after each task and `make check` before the single stage commit.
- New clients accept `bst1` for older/non-Preview hosts and `bst2` for consent-bearing hosts. Older decoders reject `bst2` before changing anything.
- Preview acknowledgment happens before config, secrets, cursor/reset, binding or send changes. A read-only health/bank probe is allowed; refusal writes and sends nothing.
- Consent scope is client + server id + native provider + model + terms version + kind/notice + `ConsentEpoch`. Endpoint changes on the host force a new epoch; no credential-bearing base URL is added to tokens.
- The provider `llm_api_key` and rotated server API key are different credentials. Never print, log or put either in arguments/answers/fixtures.
- Automated proofs use fakes or Hindsight's mock LLM and cost nothing. Real-key proofs are manual, isolated and require the approved terminal pipe.
- No push, PR, issue comment, tag or release without explicit authorization.

## Review Focus

- `bst1` behavior remains compatible; generic unknown-prefix refusal moves to `bst3`, while a legacy-path test keeps proving `bst2` rejection.
- `bst2` without complete consent metadata is refused; `decodeV1` explicitly rejects a consent field rather than relying on strict JSON (the current decoder is not strict).
- Same epoch resumes without reprompting; new epoch/model/terms asks again; refusal changes nothing.
- Rotation and crash recovery revoke old access, old clients hold unsent sessions, and reconnect delivers each held item once.
- SSH, printed commands and connect→setup handoff cannot bypass or drop the client acknowledgment.
- Ordinary CI remains free of paid provider calls.

## Tasks

### Task 1: Require client Preview acknowledgment before any connect write or send

**Files:**
- `internal/cli/connect.go`, `internal/cli/connect_test.go`
- `internal/setup/record.go`, `internal/setup/record_test.go`
- `internal/cli/retain.go`, `internal/retain/flush.go`, `internal/retain/epoch.go` only if a test exposes a send-gate gap

**Test:** Using the existing `connectFlags.preread` seam and a `token.Token` with `Consent` (wire decoding is not enabled yet), mirror `TestConnectAsksTheSubscriptionAckBeforeTheSwitch`: exit 10 before `applyConnect`; `ack_preview=no` and `consent=no` leave config, secrets, state, cursors, outbox and setup record unchanged and fake flushers send zero. Same server/epoch does not re-ask; new epoch, model or terms does. A new server id has its own scope.

**Implement:**
- After read-only probe/situation checks and before `applyConnect`/`resetRetain`, require `ack_preview=yes` whenever `tok.Consent != nil`, in addition to ordinary connect consent and any subscription acknowledgment.
- Use `Record.PreviewConsents[tok.ServerID]`; compare native provider (`tok.LLM.Provider`), model, terms version, kind/notice and `ConsentEpoch`. Endpoint changes arrive as a fresh epoch because no base URL is shared. Record only after yes. Same exact scope resumes; any mismatch asks again.
- Show possible training use, no data-collection opt-out, no ZDR, existing memories and this PC's future sessions included. Historical backfill/import still need separate yes.
- Forward a prompt-given `ack_preview=yes` into the subsequent `runSetup` answers, or skip only when the recorded scope matches, exactly as the subscription handoff requires; setup must neither re-ask unnecessarily nor drop the acknowledgment.
- On refusal return the normal declined result with no write/send and no early consent-record write.

**Verify:** `go test ./internal/cli ./internal/setup ./internal/retain -run 'Test(Connect.*Preview|ConnectAsks|ConnectWith|ConnectSameServer|ConnectRollsBack|Record|RetainFlushHolds)'`.

### Task 2: Only then enable strict dispatched `bst1`/`bst2` decoding

**Files:**
- `internal/token/token.go`, `internal/token/token_test.go`
- `internal/cli/connect.go`, `internal/cli/connect_test.go` for token-shaped input and end-to-end acknowledgment

**Test:** Round-trip both prefixes; byte-identical nil-consent `bst1`; legacy `decodeV1` rejects `bst2`; new `Decode` accepts valid `bst2` and rejects missing/empty epoch, terms, kind or notice URL, malformed epoch, non-HTTPS/userinfo notice URL, `bst1` carrying consent, and `bst3`. Errors and safe String/JSON forms never quote the key or input token. End-to-end decoded `bst2` still hits Task 1's gate.

**Implement:**
- Preserve the current decoder as `decodeV1` and keep `Prefix = "bst1."`; add `Decode` dispatch to `decodeV1` or new `decodeV2` using `PrefixV2`.
- `decodeV2` requires and validates the host plan's consent object. `decodeV1` explicitly rejects any consent field; plain `json.Unmarshal` alone would silently strip it.
- Move `TestDecodeRefusals`' generic wrong-prefix case from `bst2` to `bst3`; keep a permanent legacy-path `bst2` rejection test.
- Keep `looksLikeToken` and CLI masking covering both prefixes.

**Verify:** `go test ./internal/token ./internal/cli -run 'Test(RoundTrip|Decode|NeverPrints|JSONNever|ConnectRefusesAToken|Connect.*Preview|TokenInText)'`.

### Task 3: Wire SSH, printed commands and exposure through the same acknowledgment

**Files:**
- `internal/cli/server_ssh_install.go`, `internal/cli/server_ssh_test.go`
- `internal/cli/server_print_commands.go`, `internal/cli/server_print_commands_test.go`
- `internal/cli/server_expose.go`, `internal/cli/server_expose_test.go`
- `internal/cli/server_token.go`, `internal/cli/server_token_test.go`

**Test:** A `bst2` SSH handback decodes and reaches `runConnect`'s acknowledgment before client changes; refusal leaves the client untouched. Printed commands contain host and client acknowledgment steps. Exposure/token issuance refuses missing/mismatched host state or pending rotation and never emits Mistral 5 `bst1`. Native private exposure remains refused.

**Implement:**
- Route `ack_preview` through `hostAnswers`, `clientAnswers`, `checkAnswers` and `printCommands`; host and client scopes are recorded separately on their own machines.
- `tokenFromHost` uses dispatched `Decode` and passes the preread token into the same `runConnect` gate; no alternate path bypasses it.
- Reuse host `requireConsentState` in expose/token issuance. Issue `bst2` only from active acknowledged host state with no pending rotation; non-Preview issuance remains `bst1`.

**Verify:** `go test ./internal/cli -run 'Test(SSHInstall|PrintCommands|PrintedCommands|Expose|Token|Rotate|Connect.*Preview)'`.

### Task 4: Prove rotation, crash recovery, older-client lockout and epoch changes

**Files:**
- `internal/cli/server_token_test.go`, `internal/cli/connect_test.go`, `internal/cli/server_consent_test.go`
- `internal/cli/epoch_cli_test.go`, `internal/cli/appendgate_test.go`, `internal/cli/outbox_gate_test.go`
- `internal/retain/epoch_test.go`, `internal/retain/flush_test.go`, `internal/retain/guard_test.go`
- `internal/state/consent_test.go`, `internal/config/secrets_test.go`

**Test:**
- Old key after rotation gets 401; old client flush/backfill sends zero and keeps queued items; new token + acknowledgment reconnects same-server without cursor reset and delivers each held item once.
- Older-shaped `decodeV1` rejects the new `bst2` token before config/secret writes.
- Native-provider change, model-only Mistral 5 change, normalized endpoint-host change (including hand-edited `base_url`) and terms-version change each require fresh acknowledgment and generate a fresh epoch/key; same provider/model/endpoint/terms/epoch resumes and clients re-ask on the new epoch.
- Switching away rotates to a fresh ordinary credential, clears host consent and issues `bst1`.
- Crash injection at every pending-rotation boundary leaves normal connect/token/send refused until recovery; recovery restores previous key + LLM config + consent record, and failed recovery leaves pending with no token.

**Implement:**
- Reuse existing outage/started-over gates; no blind 401 retries or second send queue.
- Keep `ConsentEpoch` distinct from `RestoreEpoch` and bank restore epochs at host issuance and client connect.
- Keep health/bank read on the new key before token output; recovery uses `context.WithoutCancel` and clears pending only after the old configuration is healthy.

**Verify:** `go test ./internal/config ./internal/state ./internal/retain ./internal/cli -run 'Test(Consent|Pending|Rotate|Recovery|Connect|Retain.*Hold|Jobs.*Hold|Append|Outbox|Flush|Reconcile|Secret)'`.

### Task 5: Add automated two-client and scrub proofs without paid calls

**Files:**
- `scripts/m6-proofs.sh`, `scripts/m6-chain.sh`, `scripts/vm-bench.sh` only if the shared proof list requires it
- Existing M6 result/scrub tests and fixtures

**Test:** Add `preview-consent` beside `key-rotation`: host acknowledges/rotates; client B refusal changes/sends nothing; B acknowledges the exact epoch and joins; mock store/search completes; old key/token fails; held sessions deliver once; provider/model/endpoint/terms change forces a new epoch. Result scrubbing masks both prefixes and never prints either API key.

**Implement:**
- Add focused `m6_check_preview_consent` using the existing mock-LLM stack and isolated homes. The mock must accept the rendered Mistral 5 environment; if it cannot, add a `testhooks`-only fake LLM endpoint rather than using a real key or weakening assertions.
- Add `preview-consent` to `M6C_CHECKS`. The chain script accepts a numeric API port and runs the full suite; there is no check-name argument. Keep Compose projects/ports isolated and never name one `backsight`.
- Update shell result redaction for `bst2` and run `bash -n` on every changed script.

**Verify:**
```bash
bash -n scripts/m6-proofs.sh scripts/m6-chain.sh
M6_DRY=1 scripts/m6-chain.sh 28600
scripts/m6-chain.sh 28600
```

Run the full chain as a long-lived background process and inspect its output; do not cut it off with a short shell timeout.

### Task 6: Finish user documentation and run the complete automated gate

**Files:**
- `README.md`, `docs/install.md`, `docs/configuration.md`, `docs/privacy.md`, `docs/commands.md`, `docs/troubleshooting.md`, `docs/update.md`, `docs/several-pcs.md`, `docs/agent-guide.md`, `docs/vibe.md`, `docs/compatibility.md`
- `docs/spec/decisions/INDEX.md` and `docs/spec/SPEC.md` only for as-built differences, not to rewrite decision 0105

**Test:** Docs command/public-text/release-docs tests, all packages, full `make check`, and diff review against every design acceptance item.

**Implement:**
- Document remote Preview acknowledgment, epoch/model/terms re-asking, old-client lockout and held sessions, pending-rotation recovery, `bst1`/`bst2` compatibility and no base URL in tokens.
- Restate that Vibe subscription authentication is separate from the extraction API key. Name v1.17.0 as the Mistral 5 minimum and manual downgrade as unsupported.
- Record only verified as-built facts. Do not claim Windows real-key support until its manual proof has run.

**Verify:**
```bash
go test ./...
make check
git diff --check
```

Create the single atomic stage commit only after this gate is green.

## Manual Real-Key Acceptance (not ordinary CI)

Run only after the automated gate is green and the author is present. Build the development binary, use fresh isolated `BACKSIGHT_HOME` directories, unique Compose projects/ports from `scripts/ports.sh`, scheduler off and backups off. Never use the real install. Supply the key only with:

```bash
pass show mistral/backsight-test-api-key | BACKSIGHT_HOME=<isolated-home> /path/to/dev/backsight secret set llm_api_key
```

Do not read the key into chat, arguments, logs or agent context.

### Linux Docker

- `server llm check --json` succeeds with `mistral-5-flash`.
- Store a two-idea note with a unique exact marker; wait for consolidation by queue/observation state, then exact-marker search finds the consolidated observation and the second idea remains linked to the same source document.
- Stats reports the known Flash price.
- A second isolated client refusing `ack_preview` changes and sends nothing; after `ack_preview=yes` it joins with `bst2` and completes store/search.
- Confirm automated older-decoder, rotation-hold, crash-recovery and fresh-epoch proofs are green.

### Linux native

- Repeat Flash provider check, two-idea store/consolidation/exact-search, source-link and known-price proofs in a fresh native isolated home.
- Confirm generated native env contains all six temperature omissions and no reasoning variable when effort is unset.

### Windows native

- Automated rendering/tests are required now. Run a real-key proof on Windows before claiming Windows support in docs or release notes; otherwise state the limitation.

### Cleanup

Stop every throwaway server. Remove throwaway environments only with the author's approval. The author revokes `mistral/backsight-test-api-key` afterward.

## Release Handoff (separate, only with the author's go-ahead)

After the required manual proofs, manually re-review Mistral's current Preview terms, model lifecycle and official prices; update the terms version and price table first if any changed, which also forces fresh consent. Then prepare `docs/releases/v1.17.0.md` with the actual proof matrix and limitations, and add the v1.17.0 row to `docs/compatibility.md`'s Releases table linking those notes. Note that older remote clients show tokens rather than Mistral cost until updated. Run docs tests and `make check`. Following the standing release order, notes and compatibility row merge to main first; only after CI, gitleaks and govulncheck pass may the signed tag be placed on the merge commit, with one publish run watched. This plan does not tag, push, merge or publish anything.

## Final Acceptance

Every design §8 item maps to a passing automated test or recorded manual proof; all existing provider, docs, public-text and regression suites pass; no paid call occurred in CI; no secret appeared in context or logs; and the final remote flow cannot issue, decode or connect a Mistral 5 credential without the required acknowledgment.
