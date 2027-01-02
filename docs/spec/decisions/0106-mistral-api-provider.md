# 0106 — Mistral API key: a first-class extraction provider, with versioned Preview consent

- **Date**: 2027-01-01
- **Status**: accepted (the author approved the design on 2027-01-01 and asked for the merge and the release on 2027-01-02)
- **Decided by**: the author chose the native OpenAI-compatible route, Mistral 5 Flash as the final default and remote consent now; the agent settled the implementation interfaces in the three linked plans, open to veto
- **Issue**: https://github.com/Barben360/backsight/issues/520
- **Design and plans**: `docs/superpowers/specs/2027-01-01-mistral-api-provider-design.md`; `docs/superpowers/plans/2027-01-01-mistral-provider-core.md`, `2027-01-01-mistral5-local.md`, `2027-01-01-mistral5-remote-consent.md`
- **Amends**: SPEC §6.2 (provider display), §9.1 (historical and bulk sends), §11.2/§11.3 (answers and setup), §11.6 (tokens and join), §11.7 (rollback), §12 (provider lane, models and prices), §13 (privacy and secrets), §17 (commands), Appendix A.1/A.2/A.3 (config, secrets and state)

## Context

Backsight's extraction LLM is separate from the coding client. Mistral Vibe's subscription or client authentication is not a Mistral API credential and is not added here.

The pinned Hindsight 1.3.1 has no `mistral` provider id. Its OpenAI-compatible provider worked in isolated live spikes against `https://api.mistral.ai/v1` with a temporary key stored only through the terminal's secret pipe:

- `mistral-small-2603` extracted the fixed sample and preserved a two-idea note through consolidation and exact-marker search with default temperatures.
- `mistral-5-nano` and `mistral-5-flash` failed with the default temperatures: Mistral answered `temperature is controlled by reasoning_effort for this model; omit it or use 1.0.`
- The same Mistral 5 models passed when Hindsight omitted temperature. Flash preserved both ideas and their source-document link.

Mistral 5 Flash and Nano are Public Preview, not GA. Mistral's model lifecycle says Preview models have no data-collection opt-out and no Zero Data Retention; Commercial Terms §4.3 allows training on Customer Data and Outputs. Small 4 is GA. Official pages: https://docs.mistral.ai/models/mistral-5-flash.md, https://docs.mistral.ai/models/mistral-5-nano.md, https://docs.mistral.ai/inference/model-lifecycle and https://legal.mistral.ai/terms/commercial-terms-of-service/.

## Approaches

| Approach | Trade-off | Outcome |
|---|---|---|
| Distinct setup id `mistral`, normalized to native `openai` + Mistral URL | Uses the route proven against the pinned server; requires careful identity mapping and Mistral 5 request rendering | **Chosen** |
| Native LiteLLM route | Small 4 worked, but pinned LiteLLM 1.112.0 lacks Mistral 5 metadata and the route adds prefixes/mapping | Rejected |
| Backsight-only `provider=mistral`, translated at render | Older binaries would send the invalid id directly to Hindsight | Rejected |
| Upstream Mistral provider and pin upgrade | Clean long-term alias, but needs an upstream release and full pin regression/release cycle | Deferred, not in this issue |
| Local-only Mistral 5 | Avoids remote consent work but leaves existing and older clients unprotected | Rejected by the author; remote consent is in scope |

## Decision

### D1 — Setup identity and native configuration

`setup.Preset` gains an answer id separate from the native Hindsight provider. Existing presets keep their current ids. The Mistral preset has:

- setup id `mistral`, label `Mistral API key`;
- native `provider = "openai"`;
- final default `model = "mistral-5-flash"`;
- `base_url = "https://api.mistral.ai/v1"`;
- Nano and Small 4 as selectable alternatives.

The first implementation stage uses Small 4 as its intermediate default so it is usable without Preview behavior; the Mistral 5 stage changes the default to Flash only after every consent and rendering gate exists in the same atomic commit. No stage is released as the completed issue before the next.

Setup, direct `server install`, SSH and printed commands share one normalization helper. Direct install applies preset model/base URL when omitted and compares conflicts after normalization. Adoption and reconfigure map back to `mistral` by native provider **and normalized base-URL host**; a custom endpoint remains free-text OpenAI-compatible configuration. `PresetFor` looks up the answer id, never the native provider, so Mistral and OpenAI cannot collide.

No TOML preset or capability key is introduced. The provider's existing hidden `backsight secret set llm_api_key` flow supplies the key; it never appears in arguments, answers, logs, issues or agent context.

### D2 — Mistral 5 requests and downgrade protection

A shared helper recognizes exactly `mistral-5-flash`, `mistral-5-0-flash`, `mistral-5-nano` and `mistral-5-0-nano`. For those models only, the shared Docker/native `hindsightEnv` writes global and per-operation temperatures as `none`: `HINDSIGHT_API_LLM_TEMPERATURE`, `_VERIFICATION`, `_RETAIN`, `_REFLECT`, `_CONSOLIDATION` and `_MENTAL_MODEL_REFRESH`. Other models keep their current environment byte-for-byte, proven by the existing goldens.

Reasoning effort is unset by default. Optional `llm.reasoning_effort` accepts only `low`, `high` or `max` and renders `HINDSIGHT_API_LLM_REASONING_EFFORT` only for Mistral 5. Empty is omitted from TOML and env. This is a request setting, not a capability key. Older binaries' strict TOML decoder refuses a config with the explicit key; manual downgrade is documented unsupported for Mistral 5.

The minimum backsight version with Mistral 5 rendering is **v1.17.0**. Before any file restore, server stop/restart or shim move, automatic update rollback refuses a previous binary older than v1.17.0 or one whose version cannot be parsed, using `release.Parse`/`release.Compare`. The error tells the user to keep the newer binary or select another model. Current config, the rollback snapshot and any pending-rotation scopes are checked. Doctor names conflicting generated/override temperature or reasoning settings and their fixes.

### D3 — Display identity and provider-key reconfirmation

One display helper derives `mistral` from the normalized Mistral endpoint host or a known Mistral model-name prefix. Remote clients use the model fallback because tokens carry no base URL. It is used in provider checks and key-rejection errors, install output, setup/connect plans, doctor pricing guidance and the first-session notice.

The setup record stores a non-secret SHA-256 scope hash of length-prefixed setup answer id plus normalized base-URL host, and a confirmation bit. It never stores key material or a key fingerprint. Provider identity or endpoint-host change marks the key unconfirmed; setup, direct install and SSH stop before server start or sends and require another `backsight secret set llm_api_key`, followed by the normal provider check. Model-only change within the same provider and endpoint keeps confirmation. Adoption records scope only after the existing key passes that check. Mistral and OpenAI are different scopes despite sharing native `openai`.

`setup.json` keeps `RecordVersion = 1` and gains unknown-field preservation like `state.State`, so an older binary's rewrite does not silently drop the new fields. A standalone `secret set` creates no setup steps, undo actions or resumable run.

### D4 — Public Preview acknowledgment and bulk sends

Mistral 5 requires required answer `ack_preview=yes`, stored in the setup record rather than TOML. The notice names Public Preview, possible training use, no data-collection opt-out and no ZDR, with the official lifecycle and commercial-terms links. Terms version is `2027-01-01`, kind `mistral-public-preview`, notice URL `https://legal.mistral.ai/terms/commercial-terms-of-service/`; terms and prices are manually re-reviewed at release time.

Consent scope is client + host + native provider + model + normalized endpoint host + terms version + kind/notice + credential epoch. It covers existing memories and ordinary future operation, including consolidation and briefing refresh of covered data. Provider, model, endpoint, terms or epoch change invalidates it. A local bootstrap generates a random HostID before the bank has a server id and later binds it to that server id.

Historical backfill and import default and recommend **no** (backfill is yes today). Their separate explicit yes is required after the Preview notice. Manual bulk reprocessing requires `--allow-preview` every time: reattribute, resend-failed, purge-again, forced flush, retry-quarantine, restore/reconcile resends, backfill/import and **projects fold**, whose moves make the server consolidate again. Unattended tick/maintain/reconcile paths send only the exact historical scope explicitly recorded at setup; other bulk work holds for a manual command. Ordinary already-consented append/flush is not repeatedly prompted.

### D5 — `bst1`/`bst2` wire compatibility

Non-Preview providers keep byte-compatible `bst1` tokens. Consent-bearing tokens use `bst2` and add only random epoch id, terms version, consent kind and notice URL. They carry no base URL and no user's acknowledgment. Redaction, CLI masking, token-argument refusal and shell scrubbing recognize both prefixes **before** any `bst2` issuance.

The current decoder remains a distinct legacy `bst1` path and rejects `bst2` before changing anything. New clients dispatch both prefixes, explicitly rejecting a consent field on `bst1` rather than letting non-strict JSON strip it. Unknown prefixes such as `bst3` remain refused. Safe String/JSON/error forms never print the API key or input token.

### D6 — Host consent state and crash-safe credential rotation

Additive host state records native provider, model, normalized endpoint host, terms version, kind/notice, random `ConsentEpoch` and acknowledgment, plus bootstrap HostID and the bank server id once known. `ConsentEpoch` is at least 128 random bits, not a key fingerprint and not the existing restore epoch. Render, start, expose, token issuance and sends refuse a missing/mismatched record or a pending rotation.

Entering Mistral 5, or changing native provider, model, normalized endpoint host or terms version, requires fresh `ack_preview=yes` and rotation to a fresh server API key and epoch. Switching away rotates to a fresh ordinary credential and `bst1`. Rotation revokes earlier client credentials; the existing outage gate holds their unsent sessions.

The existing transactional `server token --rotate` flow is extended with a **write-ahead `pending_consent_rotation` record in mode-0600 `secrets.toml`**. It holds a rotation id/phase, previous and next LLM scopes, previous and next consent records and `previous_api_key`. The new current key and complete pending record are written atomically before config/render/start/state changes. Normal operation refuses while pending exists. Success clears pending only after health and bank read on the new key; token output comes later. Error or crash recovery restores previous LLM config, key and consent record, redeploys and health-checks them, then clears pending. Failed recovery leaves pending and refuses normal operation with an explicit recovery action. Crash injection proves no old-key/new-epoch pairing or token issuance.

`PreviousAPIKey` is included in every exact-value redaction path: `Secrets.RedactValues`, `server.Redact`, `redacted`/`redactedTree`/`jsonEscaped`, SSH `redactingWriter`, and generic `secretValues`/`localSecretValues`. Format and JSON output remain boolean-only. The provider `llm_api_key` and rotated server API key are different credentials.

### D7 — Client acknowledgment before writes

A new client decoding `bst2` sees the exact Preview notice and answers `ack_preview=yes` after read-only probing but **before** config, secrets, cursor/reset, binding or sends change. Refusal writes and sends nothing. The setup record keys consent by server id and compares native provider, model, terms, kind/notice and epoch; endpoint change arrives as a fresh epoch because no base URL is shared. Same exact scope resumes without reprompting; any mismatch asks again. Connect forwards the answer into setup or skips only on a matching recorded scope.

SSH handback, printed commands and exposure use the same gate; host and client acknowledgments are recorded separately on their own machines. Native private exposure remains refused. No proxy or per-client server database is added. Deliberate key extraction by the machine owner remains outside the accidental-consent threat model.

### D8 — Prices and drift

Standard on-demand USD prices per million input/cached/output tokens, with no cache-write surcharge:

| Model | Input | Cached | Output |
|---|---:|---:|---:|
| `mistral-5-flash` | 0.21 | 0.025 | 0.60 |
| `mistral-5-0-flash` | 0.21 | 0.025 | 0.60 |
| `mistral-5-nano` | 0.105 | 0.0125 | 0.30 |
| `mistral-5-0-nano` | 0.105 | 0.0125 | 0.30 |
| `mistral-small-2603` | 0.15 | 0.015 | 0.60 |

Checked against official pages on 2027-01-01. Batch discounts are not modeled, so estimates may overstate rather than understate spend. Thinking tokens remain charged as output. `scripts/pricedrift` gains the `mistral/` prefix in the same change as the first row. Stats, doctor and backfill spending caps use these prices; older remote clients show tokens rather than Mistral cost until updated.

### D9 — Delivery and verification

1. **Core**: decision/SPEC, preset identity and normalization, adoption/SSH/print, key scope, display, Small 4 price/drift/cap and docs. Existing `bst1` behavior is unchanged.
2. **Local/host, one atomic commit**: acknowledgment and historical defaults, every bulk gate, Mistral 5 rendering, doctor/rollback guard, redaction/wire, crash-safe host rotation and only then `bst2` issuance; Flash default and preset caveat come last.
3. **Remote, one atomic commit**: client acknowledgment before enabled `bst2` decoding, strict dispatch, SSH/print/exposure, rotation/crash/older-client proofs, mock two-client chain, docs and full gate.

Every behavior has a test written first and watched fail. `make check` passes before every commit. Ordinary CI uses fakes/mock LLM and makes no paid call. Final manual proofs use fresh isolated homes on Linux Docker and Linux native: Flash provider check, two-idea note, exact-marker consolidated search, second idea linked to the same source document, known Flash price, and a second Docker client whose refusal changes/sends nothing before acknowledgment and whose acknowledged join stores/searches. Windows native has automated rendering/tests and needs a real-key proof before support is claimed. Throwaway cleanup needs the author's approval; the author revokes the temporary key.

No push, PR, issue comment, tag or release occurs without the author's explicit go-ahead. Release notes and the compatibility row precede any signed tag under the standing release order.

## Tests that must bite

- Answer-id/native normalization at every writer and reverse mapping at adoption; Mistral versus OpenAI and custom endpoints.
- Key-scope reconfirmation on provider/endpoint change, model-only continuity, adoption and standalone `secret set`; unknown-field preservation on legacy rewrite.
- All four Mistral 5 ids and only they receive six temperature omissions; optional reasoning validation; old render goldens byte-identical; rollback refusal before any change.
- Preview acknowledgment before config writes, historical default-no, and every manual/unattended/reconcile bulk path including projects fold.
- `bst1` byte compatibility, legacy `bst2` rejection, strict new decoding and redaction of both prefixes and pending previous keys.
- Host mismatch on provider/model/endpoint/terms/epoch, crash injection at every rotation write, recovery of key + config + consent record, and no token while pending.
- Client refusal changes/sends nothing; same epoch resumes; new provider/model/endpoint/terms/epoch asks again; old credentials hold unsent sessions and reconnect delivers each once.
- Exact price rows/aliases, thinking-token cost, spending caps and `mistral/` drift lookup; existing provider, docs, public-text and regression suites.

## As built (2027-01-02)

Differences from the text above, and what it left open:

- **First key (D3).** `secret set llm_api_key` before any `config.toml` takes the provider of the stopped setup. With none, its scope stays unrecorded until the provider check passes: recording the default provider's made every first install on another provider ask for the key twice.
- **When setup rotates (D6).** Only on a deployed server whose provider key is confirmed. A first install, or a resume of one, has no credential to revoke and writes its scope directly.
- **Recovery (D6).** The server's files are rendered from the restored `[llm]`, never from the one being left. The change to `config.toml` edits only the keys that differ and refuses an inline or dotted `llm` table.
- **Client scope (D7).** A client compares its record with the terms version its host's token named, not with its own binary's: a host on other terms would otherwise hold its clients for good. New terms on the host always bring a new epoch and key.
- **Where the client's record is written (D7).** With the server binding, as connect's last write. A stop before it leaves no acknowledgment, so every send is held until connect runs again. `setup` on a client never records one: it exits 10 and names connect.
- **Refused before any call (D5, D7).** A `bst1` token that carries consent, a `bst2` one without it, a Mistral 5 model without consent, a consent kind or model this version does not know, and connect on a PC whose own server has an unfinished rotation.
- **SSH (D7).** This PC's acknowledgment is asked before the host changes, even when the host already accepted, unless this PC's record has the host's epoch.
- **The other PCs are announced.** setup and `server install` on an exposed server say that every other PC must join again; `server token` says what a `bst2` token needs.
- **Proven with a real key (2027-01-02, Linux, throwaway installs on `mistral-5-flash`).** Docker, with one remote client, and native: the provider check passes; a two-idea note gives two facts of the same document and two observations; the exact marker finds the first and a query on the second finds it; stats price the tokens ($0.0049 for 17,297 on Docker). Setup without `ack_preview` exits 10 and writes no config; connect refused twice changes no file, then joins with a `bst2` token. The environment holds the six `none` temperatures and no effort line.
- **Checked the same day on Mistral's pages**: the prices, the Public Preview status and the terms (effective 2026-09-25) are the ones above.
- **Not proven with a real key**: Windows native, Nano and Small 4. CI covers them with fakes, and the two-PC chain runs the real server with its mock LLM under the Mistral 5 names.

From the review of the whole branch:

- **What a failed rotation restores (D6).** A rotation that changes no scope (`server token --rotate`) restores the key alone. One that does restores the provider, model, endpoint and effort of the server's own environment file, which follows every render and start; the prices stay as `config.toml` has them. `State.ServerLLM` is only the fallback: nothing refreshed it after a hand edit.
- **What the journal compares (D6).** Provider, model and endpoint host. The effort and prices of a hand-edited `[llm]` go along with the switch.
- **Notes (D7).** They wait with the sessions: the gate of every notes flush looks for an unfinished key change and for the accepted terms.
- **Key scope (D3).** Every writer and reader derives it from the config, never from setup's answers, which name Mistral's endpoint `openai` when it was given as a URL.
- **doctor** has a `consent` check, shown only when something is held: an unfinished key change, or terms not accepted.
