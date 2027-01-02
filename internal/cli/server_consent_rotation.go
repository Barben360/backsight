package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Barben360/backsight/internal/config"
	consentpkg "github.com/Barben360/backsight/internal/consent"
	"github.com/Barben360/backsight/internal/fsutil"
	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/server"
	"github.com/Barben360/backsight/internal/setup"
	"github.com/Barben360/backsight/internal/state"
	"github.com/Barben360/backsight/internal/supervise"
)

// consentAfterStep is a fault-injection seam. Tests panic to simulate a
// process crash or return an error to exercise immediate recovery.
var consentAfterStep func(consentpkg.Phase) error

func runConsentHook(phase consentpkg.Phase) error {
	if consentAfterStep != nil {
		return consentAfterStep(phase)
	}
	return nil
}

func markConsentPhase(d paths.Dirs, id string, phase consentpkg.Phase, recovering bool) error {
	return config.UpdateSecrets(d.SecretsFile(), func(s *config.Secrets) error {
		p := s.PendingConsentRotation
		if p == nil || p.ID != id {
			return errors.New("the consent rotation journal changed while the rotation ran")
		}
		p.Phase = phase
		p.Recovering = recovering
		return nil
	})
}

func completeConsentStep(d paths.Dirs, id string, phase consentpkg.Phase, recovering bool) error {
	if err := markConsentPhase(d, id, phase, recovering); err != nil {
		return err
	}
	return runConsentHook(phase)
}

func sameLLMConsentIdentity(a, b config.LLM) bool {
	aScope := setup.NewPreviewScope(a.Provider, a.Model, a.BaseURL, "", "", "")
	bScope := setup.NewPreviewScope(b.Provider, b.Model, b.BaseURL, "", "", "")
	return a.Provider == b.Provider && a.Model == b.Model && aScope.EndpointHost == bScope.EndpointHost
}

// othersRejoin is what a changed API key means for the other PCs.
const othersRejoin = "the server's API key changed with its model: every other PC keeps its sessions and sends nothing until it joins again with a new token (backsight server token --out FILE here, then backsight connect --token-file FILE there)"

// serverDeployed reports whether cfg's server was ever written here. Before
// that no client can hold its key: a first install has nothing to rotate.
// Files that cannot be read count as deployed.
func serverDeployed(cfg config.Config) bool {
	version, err := runtimeFor(cfg).Deployed()
	return err != nil || version != ""
}

// deployedLLM is cfg's [llm] on the provider, model, base URL and effort in
// the environment file the server was last written with, which follows every
// render and start; the prices, which no server reads, stay cfg's. ok is
// false when the file cannot tell.
func deployedLLM(cfg config.Config) (config.LLM, bool) {
	envFile := filepath.Join(cfg.Server.ComposeDir, ".env")
	if cfg.RuntimeKind() == "native" {
		envFile = (server.Native{Cfg: cfg}).EnvFile()
	}
	raw, err := os.ReadFile(envFile)
	if err != nil {
		return config.LLM{}, false
	}
	llm := cfg.LLM
	llm.Provider, llm.Model, llm.BaseURL, llm.ReasoningEffort = "", "", "", ""
	for _, kv := range supervise.ParseEnv(raw) {
		switch key, value, _ := strings.Cut(kv, "="); key {
		case "HINDSIGHT_API_LLM_PROVIDER":
			llm.Provider = value
		case "HINDSIGHT_API_LLM_MODEL":
			llm.Model = value
		case "HINDSIGHT_API_LLM_BASE_URL":
			llm.BaseURL = value
		case "HINDSIGHT_API_LLM_REASONING_EFFORT":
			llm.ReasoningEffort = value
		}
	}
	return llm, llm.Provider != "" && llm.Model != ""
}

// providerKeyReady reports whether the provider key on record may be used
// for cfg's provider and endpoint: present when needed, and not confirmed
// for another one (an install with no confirmation yet is adopted by its
// provider check).
func providerKeyReady(cfg config.Config, sec config.Secrets, rec *setup.Record) bool {
	if !config.RequiredSecrets(cfg)["llm_api_key"] {
		return true
	}
	answerID, _ := setup.IdentityForConfig(cfg.LLM)
	return sec.LLMAPIKey != "" && (rec == nil || rec.LLMKey == nil || rec.LLMKeyConfirmed(answerID, cfg.LLM.BaseURL))
}

// consentRecovered says what a finished recovery put back, and how to switch
// again: the recovery also undid the [llm] edit that asked for the switch.
func consentRecovered(d paths.Dirs, home, tail string) string {
	model := "the previous model"
	if cfg, err := config.Load(d.ConfigFile(), d, home); err == nil {
		model = cfg.LLM.DisplayProvider() + "/" + cfg.LLM.Model
	}
	return "an interrupted change of the server's key and LLM was undone: the server runs on its previous key and on " + model + " again, and " + d.ConfigFile() +
		" says so; to switch again, edit its [llm] table and run backsight setup" + tail
}

// beginConsentRotation atomically writes the fresh current key and the full
// write-ahead journal. It does not write config or active state.
func beginConsentRotation(d paths.Dirs, previousCfg, nextCfg config.Config, nextConsent *consentpkg.Record) (config.Secrets, string, error) {
	st, err := state.Load(d.StateFile())
	if err != nil {
		return config.Secrets{}, "", err
	}
	old, err := config.LoadSecrets(d.SecretsFile())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return old, "", err
	}
	previousLLM := llmScopeOf(previousCfg.LLM)
	// A hand edit already made the on-disk config the next scope. What the
	// server was last deployed on is then what recovery must restore: its own
	// files say it, else the scope in state. Without it, a failed rotation
	// would run the new model on the old key. A rotation that changes no
	// scope restores the key alone, and [llm] as it is.
	sameConsent := st.Consent == nil && nextConsent == nil || st.Consent != nil && nextConsent != nil && st.Consent.SameScope(*nextConsent)
	if sameLLMConsentIdentity(previousCfg.LLM, nextCfg.LLM) && !sameConsent {
		if deployed, ok := deployedLLM(previousCfg); ok {
			previousLLM = llmScopeOf(deployed)
		} else if st.ServerLLM != nil {
			previousLLM = *st.ServerLLM
		}
	}
	id, err := consentpkg.NewRotationID()
	if err != nil {
		return old, "", err
	}
	previousHost := st.ConsentHostID
	nextHost := previousHost
	if nextConsent != nil {
		nextHost = nextConsent.HostID
	}
	pending := &consentpkg.PendingRotation{ID: id, Phase: consentpkg.PhaseWriteAhead,
		PreviousLLM: previousLLM, NextLLM: llmScopeOf(nextCfg.LLM),
		PreviousConsent: cloneConsent(st.Consent), NextConsent: cloneConsent(nextConsent),
		PreviousHostID: previousHost, NextHostID: nextHost}
	var next config.Secrets
	err = config.UpdateSecrets(d.SecretsFile(), func(s *config.Secrets) error {
		if s.PendingConsentRotation != nil {
			return errors.New("another change of the server's API key is unfinished")
		}
		if s.APIKey != old.APIKey {
			return fsutil.ErrConflict
		}
		pending.PreviousAPIKey = s.APIKey
		var fresh config.Secrets
		config.GenerateMissing(&fresh)
		s.APIKey = fresh.APIKey
		s.PendingConsentRotation = pending
		next = *s
		return nil
	})
	if err != nil {
		return old, "", redacted(fmt.Errorf("writing the journal of the key change: %w; nothing was changed", err), old)
	}
	if err := runConsentHook(consentpkg.PhaseWriteAhead); err != nil {
		return next, id, err
	}
	return next, id, nil
}

// writeLLMConfig sets [llm] of config.toml to llm, leaving the rest of the
// file as it is. The result is parsed before it is written: a file backsight
// cannot edit safely stays as it was.
func writeLLMConfig(path string, d paths.Dirs, home string, llm config.LLM) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	current, err := config.Parse(raw, path, d, home)
	if err != nil {
		return err
	}
	if current.LLM == llm {
		return nil
	}
	out, err := config.SetLLM(raw, llm)
	if err != nil {
		return err
	}
	next, err := config.Parse(out, path, d, home)
	if err != nil {
		return err
	}
	if next.LLM != llm {
		return errors.New("config.toml once edited would not hold the LLM configuration of the rotation: set [llm] by hand")
	}
	return fsutil.WriteAtomic(path, out, 0o600)
}

func saveActiveConsent(d paths.Dirs, command, hostID string, record *consentpkg.Record, llm config.LLM) error {
	return state.Update(d, command, func(st *state.State) error {
		st.ConsentHostID = hostID
		st.Consent = cloneConsent(record)
		scope := llmScopeOf(llm)
		st.ServerLLM = &scope
		return nil
	})
}

func saveNextSetupConsent(d paths.Dirs, hostID string, record *consentpkg.Record) error {
	if record == nil {
		return nil
	}
	rec, err := setup.Load(d.SetupFile())
	if err != nil {
		return err
	}
	if rec == nil {
		rec = &setup.Record{SchemaVersion: setup.RecordVersion, Finished: true, Answers: map[string]string{}, Steps: []setup.Step{}}
	}
	rec.ConfirmPreviewConsent(hostID, *record)
	return rec.Save(d.SetupFile())
}

func restorePreviousSetupConsent(d paths.Dirs, pending *consentpkg.PendingRotation) error {
	rec, err := setup.Load(d.SetupFile())
	if err != nil || rec == nil {
		return err
	}
	changed := false
	if pending.PreviousConsent != nil {
		rec.ConfirmPreviewConsent(pending.PreviousHostID, *pending.PreviousConsent)
		changed = true
	}
	if pending.NextConsent != nil && pending.NextHostID != pending.PreviousHostID {
		delete(rec.PreviewConsents, pending.NextHostID)
		changed = true
	} else if pending.NextConsent != nil && pending.PreviousConsent == nil {
		delete(rec.PreviewConsents, pending.NextHostID)
		changed = true
	}
	if !changed {
		return nil
	}
	return rec.Save(d.SetupFile())
}

func readBankOnKey(ctx context.Context, cfg config.Config, sec config.Secrets) error {
	cl, err := hindsight.New(cfg.Server.URL, sec.APIKey, 30*time.Second)
	if err != nil {
		return err
	}
	_, err = retain.ReadServerID(ctx, cl, cfg.Server.Bank)
	return err
}

func clearConsentJournal(d paths.Dirs, id string) error {
	return config.UpdateSecrets(d.SecretsFile(), func(s *config.Secrets) error {
		if s.PendingConsentRotation == nil || s.PendingConsentRotation.ID != id {
			return errors.New("the consent rotation journal changed before it could be cleared")
		}
		s.PendingConsentRotation = nil
		return nil
	})
}

func recoveryError(d paths.Dirs, fallback config.Secrets, cause error) (config.Secrets, hindsight.Version, error) {
	sec, err := config.LoadSecrets(d.SecretsFile())
	if err != nil {
		sec = fallback
	}
	message := redacted(fmt.Errorf("putting the server's previous API key back failed (%w): the key, [llm] and the accepted Preview terms may not all be restored; run %s to try again, before any render, token or send", cause, consentRecoveryCommand), sec).Error()
	return sec, hindsight.Version{}, &output.Error{Code: output.Partial, Message: message, Resume: consentRecoveryCommand,
		Actions: []output.Action{{Kind: "run_as_user", Cmd: consentRecoveryCommand, Why: "put the server's previous API key back"}}}
}

// recoverPendingRotation restores the previous key, complete LLM scope and
// consent record, redeploys them and proves the old key with a bank read. Any
// failure leaves the journal in place. The caller holds the server locks.
func recoverPendingRotation(ctx context.Context, d paths.Dirs, home string, cfg config.Config) (config.Secrets, hindsight.Version, error) {
	sec, err := config.LoadSecrets(d.SecretsFile())
	if err != nil {
		return sec, hindsight.Version{}, err
	}
	pending := sec.PendingConsentRotation
	if pending == nil {
		return sec, hindsight.Version{}, nil
	}
	id := pending.ID
	previousCfg := cfg
	previousCfg.LLM = llmOfScope(pending.PreviousLLM)
	rt := ownGroupRuntime(previousCfg) // renders what it restores, not the config on disk
	fail := func(cause error) (config.Secrets, hindsight.Version, error) {
		return recoveryError(d, sec, cause)
	}
	if err := config.UpdateSecrets(d.SecretsFile(), func(s *config.Secrets) error {
		p := s.PendingConsentRotation
		if p == nil || p.ID != id {
			return errors.New("the consent rotation journal changed before recovery")
		}
		s.APIKey = p.PreviousAPIKey
		p.Phase = consentpkg.PhaseWriteAhead
		p.Recovering = true
		return nil
	}); err != nil {
		return fail(err)
	}
	if err := runConsentHook(consentpkg.PhaseWriteAhead); err != nil {
		return fail(err)
	}
	sec, err = config.LoadSecrets(d.SecretsFile())
	if err != nil {
		return fail(err)
	}
	if err := writeLLMConfig(d.ConfigFile(), d, home, previousCfg.LLM); err != nil {
		return fail(err)
	}
	if err := completeConsentStep(d, id, consentpkg.PhaseConfig, true); err != nil {
		return fail(err)
	}
	files, err := renderOnRotation(rt, sec, consentRecoveryCommand)
	if err != nil {
		return fail(err)
	}
	if _, err := rt.Write(files); err != nil {
		return fail(err)
	}
	if err := completeConsentStep(d, id, consentpkg.PhaseRendered, true); err != nil {
		return fail(err)
	}
	if err := rt.Start(ctx); err != nil {
		return fail(err)
	}
	if err := completeConsentStep(d, id, consentpkg.PhaseStarted, true); err != nil {
		return fail(err)
	}
	if err := saveActiveConsent(d, "consent recovery", pending.PreviousHostID, pending.PreviousConsent, previousCfg.LLM); err != nil {
		return fail(err)
	}
	if err := restorePreviousSetupConsent(d, pending); err != nil {
		return fail(err)
	}
	if err := completeConsentStep(d, id, consentpkg.PhaseState, true); err != nil {
		return fail(err)
	}
	version, err := waitHealthy(ctx, rt, previousCfg, sec)
	if err != nil {
		return fail(err)
	}
	if err := completeConsentStep(d, id, consentpkg.PhaseHealthy, true); err != nil {
		return fail(err)
	}
	if err := readBankOnKey(ctx, previousCfg, sec); err != nil {
		return fail(err)
	}
	if err := completeConsentStep(d, id, consentpkg.PhaseVerified, true); err != nil {
		return fail(err)
	}
	if err := clearConsentJournal(d, id); err != nil {
		return fail(err)
	}
	sec, err = config.LoadSecrets(d.SecretsFile())
	return sec, version, err
}

// continueConsentRotation finishes a journaled rotation. Errors recover the
// previous scope immediately; panics from the crash seam leave the journal
// for the next invocation, just like a real process crash.
func continueConsentRotation(ctx context.Context, d paths.Dirs, home string, nextCfg config.Config, id string) (config.Secrets, hindsight.Version, error) {
	sec, err := config.LoadSecrets(d.SecretsFile())
	if err != nil {
		return sec, hindsight.Version{}, err
	}
	pending := sec.PendingConsentRotation
	if pending == nil || pending.ID != id {
		return sec, hindsight.Version{}, errors.New("the consent rotation journal is missing or changed")
	}
	if pending.Recovering {
		return sec, hindsight.Version{}, pendingConsentError(pending)
	}
	rt := ownGroupRuntime(nextCfg)
	fail := func(cause error) (config.Secrets, hindsight.Version, error) {
		masked := redacted(cause, sec).Error()
		recovered, version, rerr := recoverPendingRotation(context.WithoutCancel(ctx), d, home, nextCfg)
		if rerr != nil {
			var outputErr *output.Error
			if errors.As(rerr, &outputErr) {
				joined := *outputErr
				joined.Message = redacted(fmt.Errorf("the rotation failed (%s); %s", masked, outputErr.Message), sec).Error()
				return recovered, version, &joined
			}
			return recovered, version, rerr
		}
		return recovered, version, &output.Error{Code: output.RolledBack,
			Message: fmt.Sprintf("the server did not run on its new API key (%s): it is back on the previous key and [llm], and healthy; the old token still works", masked)}
	}
	// The effort and the prices are config.toml's own: setup, which journals
	// the scope it was answered, does not ask for them.
	if !sameLLMConsentIdentity(nextCfg.LLM, llmOfScope(pending.NextLLM)) {
		return fail(errors.New("config.toml names another provider, model or endpoint than this change of key was started for"))
	}
	if err := writeLLMConfig(d.ConfigFile(), d, home, nextCfg.LLM); err != nil {
		return fail(err)
	}
	if err := completeConsentStep(d, id, consentpkg.PhaseConfig, false); err != nil {
		return fail(err)
	}
	files, err := renderOnRotation(rt, sec, "backsight server token --rotate")
	if err != nil {
		return fail(err)
	}
	if _, err := rt.Write(files); err != nil {
		return fail(err)
	}
	if err := completeConsentStep(d, id, consentpkg.PhaseRendered, false); err != nil {
		return fail(err)
	}
	if err := rt.Start(ctx); err != nil {
		return fail(err)
	}
	if err := completeConsentStep(d, id, consentpkg.PhaseStarted, false); err != nil {
		return fail(err)
	}
	if err := saveActiveConsent(d, "consent rotation", pending.NextHostID, pending.NextConsent, nextCfg.LLM); err != nil {
		return fail(err)
	}
	if err := saveNextSetupConsent(d, pending.NextHostID, pending.NextConsent); err != nil {
		return fail(err)
	}
	if err := completeConsentStep(d, id, consentpkg.PhaseState, false); err != nil {
		return fail(err)
	}
	version, err := waitHealthy(ctx, rt, nextCfg, sec)
	if err != nil {
		return fail(err)
	}
	if err := completeConsentStep(d, id, consentpkg.PhaseHealthy, false); err != nil {
		return fail(err)
	}
	if err := readBankOnKey(ctx, nextCfg, sec); err != nil {
		return fail(err)
	}
	if err := completeConsentStep(d, id, consentpkg.PhaseVerified, false); err != nil {
		return fail(err)
	}
	if err := clearConsentJournal(d, id); err != nil {
		return fail(err)
	}
	sec, err = config.LoadSecrets(d.SecretsFile())
	return sec, version, err
}

func consentRotationNeeded(previousCfg, nextCfg config.Config, st state.State, nextConsent *consentpkg.Record) bool {
	if config.IsMistral5Model(nextCfg.LLM.Model) {
		if nextConsent == nil || st.Consent == nil || !st.Consent.Acknowledged {
			return true
		}
		desired := setup.NewPreviewScope(nextCfg.LLM.Provider, nextCfg.LLM.Model, nextCfg.LLM.BaseURL, nextConsent.HostID, nextConsent.ServerID, nextConsent.ConsentEpoch)
		return !st.Consent.SameScope(desired)
	}
	return st.Consent != nil || config.IsMistral5Model(previousCfg.LLM.Model) || st.ServerLLM != nil && config.IsMistral5Model(st.ServerLLM.Model)
}

func resetSetupRotation(d paths.Dirs, rec *setup.Record) error {
	if rec == nil {
		return nil
	}
	rec.ConsentRotationID = ""
	rec.Finished = false
	for i := range rec.Steps {
		if rec.Steps[i].Name == "config" || rec.Steps[i].Name == "server" {
			rec.Steps[i].Status = "planned"
		}
	}
	return rec.Save(d.SetupFile())
}

// continueConsentRotationCommand is setup server step's locked handoff to the
// journal created after acknowledgment and before the config write.
func continueConsentRotationCommand(ctx context.Context, d paths.Dirs, home, id string, rec *setup.Record) error {
	sec, err := config.LoadSecrets(d.SecretsFile())
	if err != nil {
		return err
	}
	if sec.PendingConsentRotation == nil {
		return nil
	}
	if sec.PendingConsentRotation.ID != id {
		return pendingConsentError(sec.PendingConsentRotation)
	}
	unlock, _, err := serverMaintenanceLock(d, "setup consent rotation")
	if err != nil {
		return err
	}
	defer unlock()
	cfg, err := config.Load(d.ConfigFile(), d, home)
	if err != nil {
		return err
	}
	_, _, err = continueConsentRotation(ctx, d, home, cfg, id)
	if err != nil {
		sec, loadErr := config.LoadSecrets(d.SecretsFile())
		if loadErr == nil && sec.PendingConsentRotation == nil {
			_ = resetSetupRotation(d, rec)
		}
		return err
	}
	rec.ConsentRotationID = ""
	return rec.Save(d.SetupFile())
}

// rotateDirectInstallConsent rotates an existing installation only when its
// active scope and desired native scope differ. First install is activated
// after its generated key passes the install's health and provider checks.
func rotateDirectInstallConsent(ctx context.Context, d paths.Dirs, home string, cfg config.Config, nextConsent *consentpkg.Record) error {
	sec, err := config.LoadSecrets(d.SecretsFile())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if sec.PendingConsentRotation != nil {
		return pendingConsentError(sec.PendingConsentRotation)
	}
	st, err := state.Load(d.StateFile())
	if err != nil {
		return err
	}
	if !consentRotationNeeded(cfg, cfg, st, nextConsent) || sec.APIKey == "" || !serverDeployed(cfg) {
		return nil
	}
	unlock, _, err := serverMaintenanceLock(d, "server install consent rotation")
	if err != nil {
		return err
	}
	defer unlock()
	cfg, err = config.Load(d.ConfigFile(), d, home)
	if err != nil {
		return err
	}
	st, err = state.Load(d.StateFile())
	if err != nil {
		return err
	}
	if !consentRotationNeeded(cfg, cfg, st, nextConsent) {
		return nil
	}
	_, id, err := beginConsentRotation(d, cfg, cfg, nextConsent)
	if err != nil {
		return err
	}
	_, _, err = continueConsentRotation(ctx, d, home, cfg, id)
	return err
}

// finalizeInstallConsent activates the acknowledged scope only after the
// install succeeded. Ordinary installs record their deployed LLM scope but
// never clear a still-active Preview record without a rotation.
func finalizeInstallConsent(d paths.Dirs, cfg config.Config, sec config.Secrets) error {
	if sec.PendingConsentRotation != nil {
		return pendingConsentError(sec.PendingConsentRotation)
	}
	st, err := state.Load(d.StateFile())
	if err != nil {
		return err
	}
	if !config.IsMistral5Model(cfg.LLM.Model) {
		if st.Consent != nil {
			return consentScopeMismatch("the install switched away from Preview without rotating the server credential")
		}
		return state.Update(d, "server install", func(st *state.State) error {
			scope := llmScopeOf(cfg.LLM)
			st.ServerLLM = &scope
			return nil
		})
	}
	rec, err := setup.Load(d.SetupFile())
	if err != nil {
		return err
	}
	_, confirmed, scope, hostID, err := previewScopeForState(cfg, rec, &st)
	if err != nil {
		return err
	}
	if !confirmed || scope == nil {
		return consentScopeMismatch("the Mistral Public Preview scope is not acknowledged")
	}
	scope.Acknowledged = true
	if err := saveActiveConsent(d, "server install", hostID, scope, cfg.LLM); err != nil {
		return err
	}
	return saveNextSetupConsent(d, hostID, scope)
}

// recoverPendingCommand is the locked recovery entry point used by start,
// setup and install. It returns recovered=true after a successful rollback;
// the caller decides whether to stop or continue its now-safe operation.
func recoverPendingCommand(ctx context.Context, d paths.Dirs, home, command string) (bool, error) {
	sec, err := config.LoadSecrets(d.SecretsFile())
	if errors.Is(err, os.ErrNotExist) || err == nil && sec.PendingConsentRotation == nil {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	unlock, _, err := serverMaintenanceLock(d, command+" consent recovery")
	if err != nil {
		return false, err
	}
	defer unlock()
	sec, err = config.LoadSecrets(d.SecretsFile())
	if err != nil {
		return false, err
	}
	if sec.PendingConsentRotation == nil {
		return false, nil
	}
	cfg, err := config.Load(d.ConfigFile(), d, home)
	if err != nil {
		_, _, err = recoveryError(d, sec, err)
		return true, err
	}
	_, _, err = recoverPendingRotation(context.WithoutCancel(ctx), d, home, cfg)
	return true, err
}

// rotateKey is the ordinary manual rotation. It keeps an unchanged Preview
// scope and epoch; setup uses begin/continue directly when the scope changes.
func rotateKey(ctx context.Context, d paths.Dirs, cfg config.Config, old config.Secrets) (config.Secrets, hindsight.Version, error) {
	_, home, err := machine()
	if err != nil {
		return old, hindsight.Version{}, err
	}
	st, err := state.Load(d.StateFile())
	if err != nil {
		return old, hindsight.Version{}, err
	}
	next, id, err := beginConsentRotation(d, cfg, cfg, cloneConsent(st.Consent))
	if err != nil {
		if next.PendingConsentRotation != nil {
			return recoverPendingRotation(context.WithoutCancel(ctx), d, home, cfg)
		}
		return old, hindsight.Version{}, err
	}
	return continueConsentRotation(ctx, d, home, cfg, id)
}
