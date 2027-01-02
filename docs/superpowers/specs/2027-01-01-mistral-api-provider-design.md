# Mistral API provider design — issue #520

- **Date:** 2027-01-01
- **Status:** approved by the author on 2027-01-01; implementation in progress
- **Branch:** `feat/520-mistral-api`
- **Base:** `016d20499224b125384fdd652bc64131edccf772` (latest `origin/main` when the worktree was created)
- **Issue:** https://github.com/Barben360/backsight/issues/520
- **Decision record:** planned as `docs/spec/decisions/0106-mistral-api-provider.md`, with its INDEX and SPEC amendments in the implementation plan
- **Implementation plans:** [provider core](../plans/2027-01-01-mistral-provider-core.md), [Mistral 5 local/host](../plans/2027-01-01-mistral5-local.md), [remote consent](../plans/2027-01-01-mistral5-remote-consent.md)

## 1. Intent

Give backsight users a first-class **Mistral API key** choice for the LLM that extracts and consolidates memories. This is separate from Mistral Vibe, which is a coding client, and from a Mistral Vibe subscription, which is not an API credential.

The selected user experience is:

1. Setup offers **Mistral API key** beside DeepSeek, Anthropic, OpenAI, Ollama and the Claude subscription lane.
2. The default model is **Mistral 5 Flash**, API id `mistral-5-flash`, using `https://api.mistral.ai/v1`.
3. The existing hidden `backsight secret set llm_api_key` flow supplies the key. The key never appears in arguments, answers, logs, issue text or agent context.
4. Setup and connect clearly disclose Mistral 5's Public Preview data terms before session text is sent.
5. Stored configuration remains native Hindsight configuration; backsight never sends the unsupported id `provider=mistral` to the pinned server.

The author selected Flash after the compatibility and quality spikes, explicitly accepting the Public Preview terms for this default. Nano and Small 4 remain selectable models with built-in prices.

## 2. Evidence driving the design

### Hindsight and backsight

- Backsight pins Hindsight v1.3.1. Its `LLMProvider.valid_providers` list has no `mistral`; direct `provider=mistral` is invalid.
- Hindsight's `openai` provider works with Mistral's OpenAI-compatible endpoint. Upstream issues #852 and #6758 cover `max_tokens` and typed thinking/text response blocks; their regression tests are present in v1.3.1.
- Backsight already passes `llm.provider`, `llm.model`, `llm.base_url` and `llm_api_key` to both Docker and native runtimes.
- Hindsight defaults are verification temperature `0.0`, retain `0.1`, reflect `0.9`, consolidation `0.0`. Mistral 5 rejects those values with HTTP 400: `temperature is controlled by reasoning_effort for this model; omit it or use 1.0.`
- Hindsight supports `HINDSIGHT_API_LLM_TEMPERATURE=none`, which omits temperature globally; per-operation variables override it. Leaving reasoning effort unset sends no reasoning parameter.

### Live spikes with a temporary Mistral key

All spikes used isolated `BACKSIGHT_HOME` directories, unique Compose projects and ports, server-only role, scheduler off and backups off. The key was piped directly from `pass` into `backsight secret set`; it never entered agent context.

| Route/model | Result |
|---|---|
| `openai` + `https://api.mistral.ai/v1` + `mistral-small-2603` | Fixed-sample extraction returned two correct facts; store/consolidation/exact-search passed with score 1.0. No temperature override needed. |
| `litellm` + `mistral/mistral-small-2603` | Also passed extraction and store/consolidation/search. An initial empty search was consolidation timing, not failure. |
| `openai` + Mistral URL + `mistral-5-nano`, default temperatures | Failed with the temperature HTTP 400 above. |
| Same Nano route with `HINDSIGHT_API_LLM_TEMPERATURE=none` | Passed. The two-sentence test note produced both the unique-marker observation and the partial-indexes observation. |
| Same Flash route with `HINDSIGHT_API_LLM_TEMPERATURE=none` | Passed. Exact marker consolidated with score 1.0; the second idea was preserved and linked to Flash's source document during consolidation. |

Early connection resets were startup races; health-condition waits separated them from the real HTTP 400. An early poll also accepted a semantic hit for the wrong marker; the final test required the exact marker text.

### Current official model facts

- [Mistral 5 Flash](https://docs.mistral.ai/models/mistral-5-flash.md): Public Preview; ids `mistral-5-flash` and `mistral-5-0-flash`; structured outputs; **$0.21 input / $0.025 cached / $0.60 output** per million tokens.
- [Mistral 5 Nano](https://docs.mistral.ai/models/mistral-5-nano.md): Public Preview; ids `mistral-5-nano` and `mistral-5-0-nano`; structured outputs; **$0.105 / $0.0125 / $0.30**.
- [Mistral Small 4](https://docs.mistral.ai/models/mistral-small-4-0-26-03): GA; `mistral-small-2603`; **$0.15 / $0.015 / $0.60**.
- [Model lifecycle](https://docs.mistral.ai/inference/model-lifecycle): Public Preview models do not support data-collection opt-out or Zero Data Retention (ZDR).
- [Commercial Terms §4.3](https://legal.mistral.ai/terms/commercial-terms-of-service/): Mistral may use Customer Data and Outputs from Labs/Preview models for training; opt-outs for other products do not apply.
- LiteLLM's current public price list contains all these models and prices. The older LiteLLM 1.112.0 locked in backsight's native runtime lacks Mistral 5 metadata, one more reason not to choose the LiteLLM route for this feature.

## 3. Goals

- A distinct, documented **Mistral API key** setup preset with Flash as default and Nano/Small 4 as priced alternatives.
- Native stored configuration that existing Hindsight versions understand: `provider = "openai"`, `model = "mistral-5-flash"`, `base_url = "https://api.mistral.ai/v1"`.
- Correct Mistral 5 requests on Docker and native runtimes, with temperature omitted only for models that require it.
- Correct setup, reconfigure, direct `server install`, SSH/print-command and remote-client estimate behavior.
- Versioned remote consent that revokes old access on provider/model/endpoint/terms changes and makes every client, including an older one, reconnect under the new terms.
- Built-in standard on-demand prices, cost estimates, doctor/stats behavior and weekly price-drift coverage.
- Explicit Public Preview disclosure at every point where a user consents to new or bulk session sends.
- No regression for existing providers, custom OpenAI-compatible endpoints or the Vibe client integration.

## 4. Non-goals

- Mistral Vibe subscription, OAuth, session-token or other non-API authentication.
- Changes to the Vibe client epic #502.
- A direct upstream `mistral` provider or a Hindsight pin upgrade in this issue.
- A silently accepted token-format extension: consent-bearing tokens must be rejected by older clients, never decoded as though no consent were required.
- Global temperature or reasoning-effort changes for existing providers.
- Paid provider calls in ordinary CI; the final real-key proof is a manual, isolated step.

## 5. Anti-goals

- Printing, arguing, logging or otherwise exposing the API key.
- Silent acceptance of Preview training/no-opt-out terms, especially for historical backfill.
- Breaking the existing OpenAI preset by giving two presets the same setup answer id.
- Silently rolling back to a binary that cannot render the selected model's required request settings.
- Sending `provider=mistral` to Hindsight v1.3.1.

## 6. Approaches considered

| Approach | Trade-off | Decision |
|---|---|---|
| **Native OpenAI-compatible config with a distinct setup id** | Passed all Flash/Nano/Small spikes; reuses existing provider/base-URL/secret machinery and records the data destination explicitly. Requires careful preset identity, reconfigure and display mapping, plus Mistral 5 temperature handling. | **Chosen** |
| Native LiteLLM config (`provider=litellm`, `model=mistral/...`) | Small 4 passed, but exposes LiteLLM and the model prefix, needs more mapping, and pinned LiteLLM lacks Mistral 5 metadata. | Rejected for this issue |
| Backsight-only `provider=mistral` translated at render | Cleanest visible config, but older binaries would send the invalid id straight to Hindsight. | Rejected |
| Direct upstream `mistral` provider, then pin upgrade | Clean long-term alias, but depends on an upstream release and a full pin regression/release cycle. | Deferred as a possible follow-up |

## 7. Design

### 7.1 Preset identity and native configuration

Add a setup-answer identity separate from the native Hindsight provider (tentatively `Preset.ID` with an `AnswerID()` helper; existing presets default to their current provider id).

The new preset has:

- setup id: `mistral`;
- native provider: `openai`;
- default model: `mistral-5-flash`;
- default base URL: `https://api.mistral.ai/v1`;
- label: `Mistral API key`;
- a prominent Public Preview caveat with the model-lifecycle and commercial-terms links.

All configuration writers normalize the setup id to the native triple: normal setup, direct `server install`, SSH installation and printed commands. Direct install applies the preset's model and base URL when their flags are omitted, and conflict checks compare normalized native values rather than the alias.

Reconfigure/adoption maps the native triple back to `mistral` by provider **and base URL**, so the real OpenAI preset remains distinct. A custom URL remains free-text OpenAI-compatible configuration. Model changes within the Mistral endpoint keep the Mistral identity; Nano and Small 4 therefore need no new provider ids.

No new TOML capability key is introduced. Ordinary connection tokens keep `bst1`; consent-bearing tokens use the versioned `bst2` design below.

### 7.2 Mistral 5 request compatibility and rollback

A shared model-capability helper recognizes the Mistral 5 ids (`mistral-5-flash`, `mistral-5-0-flash`, `mistral-5-nano`, `mistral-5-0-nano`). For those models only, `hindsightEnv` writes:

```text
HINDSIGHT_API_LLM_TEMPERATURE=none
```

This applies to Docker and native rendering. For Mistral 5, render also writes `HINDSIGHT_API_LLM_TEMPERATURE_VERIFICATION`, `_RETAIN`, `_REFLECT`, `_CONSOLIDATION` and `_MENTAL_MODEL_REFRESH` each as `none`, so a per-operation default cannot reintroduce the rejected temperatures. Reasoning effort remains unset by default; an explicit value is accepted only when it is `low`, `high` or `max`. Manual temperature or reasoning overrides outside those rules are unsupported: doctor checks the generated environment and backsight-owned Compose overrides and names the conflicting setting and its fix. Other models keep the current environment byte-for-byte.

The native provider/model/base URL avoids the invalid-alias problem on older binaries, but **Mistral 5 still requires the new temperature behavior**. The implementation must therefore include an explicit compatibility guard:

- the update/rollback path refuses to roll back into a binary without Mistral 5 render support while the config selects a Mistral 5 model, before stopping or restarting the server;
- the error tells the user to keep the newer binary or first select another model;
- doctor and update documentation name the minimum backsight version for Mistral 5;
- a manual downgrade to an older binary is documented as unsupported for Mistral 5 rather than silently breaking extraction.

The release version that introduces the capability is assigned in the implementation plan. Tests simulate the rollback and prove the guard fires before any server change.

### 7.3 User-facing provider identity and remote clients

A display helper derives `mistral` from the Mistral endpoint or a known Mistral model-name prefix. It is used in provider-check results, key-rejection errors, install output, doctor's pricing guidance and first-session/provider text where the native id would otherwise say `openai`.

Remote clients receive the host's model and prices already. The model-name fallback lets them display Mistral without sharing a base URL that could contain credentials.

#### Remote consent epochs (`bst2`)

A connect-time warning alone cannot protect clients that already connected or older binaries after a host switches model. Remote consent therefore uses a **credential epoch**, not a new proxy or a per-client server database:

- Non-Preview providers keep the current `bst1` token and wire format. Consent-bearing tokens use a new `bst2` prefix and add only `consent` metadata: a random epoch id, terms version, consent kind and notice URL. Redaction recognizes both prefixes. Current `token.Decode` rejects every prefix except `bst1`, so older clients refuse `bst2` before changing anything; new clients accept `bst1` for older or non-Preview hosts.
- Host state records the current native provider, model, normalized endpoint host, terms version, epoch and acknowledgment. Render, start, expose and token issuance refuse a missing or mismatched record. Entering Mistral 5, or changing its provider, model, endpoint host or terms version, requires `ack_preview=yes` and the existing transactional `server token --rotate` flow (or the same rotation inside setup): a fresh API key and epoch are generated, the server restarts and health is checked on the new key, and failure restores the old key, LLM config and consent record. The implementation plan adds a write-ahead pending-rotation record so a crash cannot pair an old key with a new epoch.
- Rotation revokes every earlier client credential. An already-connected older client then fails authentication and its unsent sessions remain held by the existing outage gate; it cannot resume until it reconnects. Older binaries also reject the `bst2` token itself, so they cannot bypass the new consent flow.
- A new client decoding `bst2` sees the exact Preview notice and must answer `ack_preview=yes` **before** config, secrets or sends change. It records server id, epoch, native provider, model and terms version in its setup record. Resuming the same epoch keeps consent; a new epoch, provider, model or terms version asks again. `consent=no` / `ack_preview=no` writes nothing and sends nothing.
- Switching away from Mistral 5 rotates to a fresh ordinary credential and `bst1` token, so clients reconnect under the new provider's normal consent. The host never needs to store per-client consent rows, and no base URL containing credentials is shared.

This protects against accidental sends by existing or older clients. Deliberately extracting a key from a token by the machine's owner is outside that accidental-consent threat model, as it is for the existing token design.

### 7.4 Preview-data consent

Public Preview disclosure is part of the behavior, not only a docs footnote. A required `ack_preview` setup answer records that the user accepted the terms for the current client, host, model, terms version and credential epoch; it lives in the setup record, not in TOML. A `bst2` token carries the epoch and terms metadata, never the user's acknowledgment itself.

- The preset label/caveat, setup plan and final consent name Public Preview, possible training use, and no data-collection opt-out or ZDR. Selecting Mistral 5 requires `ack_preview=yes`.
- That acknowledgment covers existing memories and future ordinary operation for the same client/host/model/terms version/credential epoch, including consolidation and briefing refresh of data already covered by the acknowledgment. It is invalidated by a provider, model, endpoint, terms-version or epoch change; reconfigure or connect then asks again, and the host rotates the credential before issuing a new token. Terms are re-reviewed manually at release time.
- Historical backfill and import default to **no** and need a separate explicit yes. Bulk reprocessing (reattribute, resend, purge-again and similar paths) requires a separate `--allow-preview` opt-in each time. The implementation plan enumerates these paths and proves that none starts bulk Preview sends without that opt-in.
- Remote clients use the `bst2` credential-epoch flow in 7.3; Mistral 5 is not local-only. The host cannot issue a consent-bearing token without the current acknowledgment and a fresh epoch, and older clients are locked out by both key rotation and prefix rejection. Small 4 and all non-Preview providers keep the existing `bst1` behavior.

This keeps ordinary, already-consented local operation usable without repeated prompts and does not copy the Claude subscription flag mechanically.

### 7.5 Key reconfirmation on provider or endpoint changes

An existing `llm_api_key` is not proof that the key belongs to a newly selected service. The setup record therefore stores a non-secret scope hash (setup answer id plus normalized base-URL host) and a confirmation bit, never key material or a key fingerprint.

- Changing the setup provider identity or base-URL host marks the key unconfirmed. Setup, direct install and SSH stop before server start or sends and ask the user to run `backsight secret set llm_api_key` again; `secret set` confirms the current scope, and the provider check must pass before the run continues.
- A model-only change inside the same provider and endpoint keeps the current confirmation.
- Adoption of an existing install records its current scope only after the existing key passes the provider check, so the first run does not demand a needless replacement. Mistral and OpenAI are different scopes even though both normalize to native provider `openai`.
- Conflict checks and printed/SSH commands use the same normalized scope, and tests cover Mistral↔OpenAI, endpoint-host changes and model-only changes.

The provider's `llm_api_key` and the server API key rotated for a consent epoch are different credentials: changing or reconfirming one never prints or replaces the other. Epoch ids are random identifiers, not key fingerprints.

### 7.6 Prices and drift detection

Add standard on-demand USD rows, with no cache-write surcharge:

| Model | Input | Cached input | Output |
|---|---:|---:|---:|
| `mistral-5-flash` | 0.21 | 0.025 | 0.60 |
| `mistral-5-0-flash` | 0.21 | 0.025 | 0.60 |
| `mistral-5-nano` | 0.105 | 0.0125 | 0.30 |
| `mistral-5-0-nano` | 0.105 | 0.0125 | 0.30 |
| `mistral-small-2603` | 0.15 | 0.015 | 0.60 |

Prices were checked on 2027-01-01 against the official model pages above. Batch discounts are not modeled, so estimates may overstate rather than understate spend. Thinking tokens remain charged as output, as the existing cost code already does.

`scripts/pricedrift` gains the `mistral/` lookup prefix and tests for these rows. The current LiteLLM public list contains them, so the weekly check can detect later changes instead of immediately reporting them missing.

### 7.7 Documentation and decision record

Update README, install, configuration, privacy, commands, troubleshooting, update and agent-guide documentation as applicable. `docs/vibe.md` explicitly distinguishes Vibe client authentication from the extraction API key. The privacy provider table names `api.mistral.ai`, Mistral's terms/privacy links, and the Public Preview training/no-opt-out/ZDR limitation.

Create decision `0106-mistral-api-provider.md` and update its INDEX and the affected SPEC sections before product code, following `CONTRIBUTING.md`. User-visible text cites no decision or spec id.

## 8. Verification and acceptance

Test-first changes cover:

1. Preset answer ids, native config writing, reconfigure/adoption, direct-install defaults, normalized conflicts and SSH/print commands.
2. Key-scope reconfirmation on provider/endpoint changes, with model-only changes keeping the current confirmation.
3. Docker and native rendering: global and per-operation temperatures omitted for every Mistral 5 id and alias, reasoning-effort validation, no temperature override for Small 4 or existing providers, and no secret values in output.
4. Rollback refusal before any server change, plus the documented manual-downgrade limitation.
5. Token compatibility and redaction: `bst1` is unchanged for non-Preview providers, older decoders reject `bst2`, and neither prefix nor consent metadata leaks a key.
6. Remote consent epochs: host mismatch refuses before a server change, rotation revokes old access while unsent sessions stay held, client acknowledgment precedes any write or send, refusal writes nothing, the same epoch resumes without reprompting, a new epoch asks again, and switching away rotates back to `bst1`.
7. Preview acknowledgment scope and invalidation, backfill/import defaults, and `--allow-preview` on every audited bulk path.
8. Price lookup, doctor/stats output, spending caps and pricedrift prefixes/aliases.
9. Existing provider, docs, public-text and regression suites; `make check` before every commit.

Final manual proof uses the development binary on **Linux Docker and Linux native**, each in a fresh isolated `BACKSIGHT_HOME` with unique projects/ports, scheduler off and backups off. Windows native has automated rendering/tests and needs its own real-key proof before Windows support is claimed. The temporary key is piped from `pass` without entering agent context. Each proof requires:

- `server llm check` succeeds with `mistral-5-flash`;
- a two-idea note is stored;
- exact-marker search finds the consolidated observation and the second idea remains linked to the same source document;
- stats reports a known Flash price;
- on the Docker proof, a second isolated client joins with `bst2` only after `ack_preview=yes` and completes store/search, while a refusal changes and sends nothing;
- automated compatibility proofs cover an older decoder rejecting `bst2`, rotation holding an older client's unsent sessions, and a provider/model/endpoint/terms change forcing a fresh epoch and acknowledgment;
- the server is stopped and the throwaway environment is removed only with user approval; the user revokes the temporary key afterward.

No branch is pushed and no PR is opened without the author's explicit go-ahead.

## 9. Left to the implementation plan

- Exact helper names, files and the minimal call-site list for preset normalization and display identity.
- The release version constant and concrete update/rollback guard implementation.
- The `bst2` wire structs, consent-epoch state/rotation transaction and compatibility fixtures, plus the setup-record migration for key-scope confirmation.
- Decision 0106's SPEC amendments, release-note/compatibility-row placement and final caveat wording.
