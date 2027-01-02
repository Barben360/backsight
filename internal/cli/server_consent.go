package cli

import (
	"errors"
	"fmt"

	"github.com/Barben360/backsight/internal/config"
	consentpkg "github.com/Barben360/backsight/internal/consent"
	"github.com/Barben360/backsight/internal/consentgate"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/setup"
	"github.com/Barben360/backsight/internal/state"
)

const consentRecoveryCommand = "backsight server start"

func llmScopeOf(llm config.LLM) consentpkg.LLMScope {
	return consentpkg.LLMScope{Provider: llm.Provider, Model: llm.Model, BaseURL: llm.BaseURL, ReasoningEffort: llm.ReasoningEffort,
		PriceInput: llm.PriceInput, PriceCached: llm.PriceCached, PriceOutput: llm.PriceOutput, Currency: llm.Currency}
}

func llmOfScope(scope consentpkg.LLMScope) config.LLM {
	return config.LLM{Provider: scope.Provider, Model: scope.Model, BaseURL: scope.BaseURL, ReasoningEffort: scope.ReasoningEffort,
		PriceInput: scope.PriceInput, PriceCached: scope.PriceCached, PriceOutput: scope.PriceOutput, Currency: scope.Currency}
}

func cloneConsent(record *consentpkg.Record) *consentpkg.Record {
	if record == nil {
		return nil
	}
	clone := *record
	return &clone
}

func pendingConsentError(pending *consentpkg.PendingRotation) error {
	phase := "unknown"
	if pending != nil && pending.Phase != "" {
		phase = string(pending.Phase)
	}
	return &output.Error{Code: output.Blocked, Resume: consentRecoveryCommand,
		Message: fmt.Sprintf("a consent credential rotation is unfinished (phase %s): run %s to restore the previous key, LLM configuration and consent record before rendering, starting, exposing, issuing a token or sending; nothing was changed", phase, consentRecoveryCommand),
		Actions: []output.Action{{Kind: "run_as_user", Cmd: consentRecoveryCommand, Why: "finish or roll back the interrupted consent credential rotation"}}}
}

// bindConsentServerID records the bank's server id, once it is read, in the
// active acknowledgment. A restored archive can bring another id: the host,
// its key and the accepted terms are the same, so the record follows it
// (clients key their own acknowledgment by the id in their token).
func bindConsentServerID(d paths.Dirs, serverID string) error {
	st, err := state.Load(d.StateFile())
	if err != nil {
		return err
	}
	if st.Consent == nil || st.Consent.ServerID == serverID {
		return nil
	}
	rec, err := setup.Load(d.SetupFile())
	if err != nil {
		return err
	}
	if rec != nil {
		if current, ok := rec.PreviewConsents[st.ConsentHostID]; ok {
			current.ServerID = serverID
			rec.PreviewConsents[st.ConsentHostID] = current
			if err := rec.Save(d.SetupFile()); err != nil {
				return err
			}
		}
	}
	return state.Update(d, "bind Preview server id", func(st *state.State) error {
		if st.Consent != nil {
			st.Consent.ServerID = serverID
		}
		return nil
	})
}

func consentScopeMismatch(reason string) error {
	return &output.Error{Code: output.NeedsUser, Resume: "backsight setup",
		Message: reason + "; run backsight setup to acknowledge the exact scope and rotate the server credential before rendering, starting, exposing, issuing a token or sending; nothing was changed",
		Actions: []output.Action{{Kind: "run_as_user", Cmd: "backsight setup", Why: "the native LLM provider, model, endpoint, terms or consent epoch does not match the active acknowledgment"}}}
}

// requireConsentState refuses an unfinished rotation first, then requires the
// active host record to match the native provider, model, normalized endpoint,
// terms and epoch exactly. Ordinary configurations have no active record.
func requireConsentState(d paths.Dirs, cfg config.Config, sec config.Secrets) error {
	if sec.PendingConsentRotation != nil {
		return pendingConsentError(sec.PendingConsentRotation)
	}
	err := consentgate.Check(d, cfg.LLM, cfg.Server.Mode == "remote")
	var scopeErr *consentgate.ScopeError
	switch {
	case errors.As(err, &scopeErr):
		return consentScopeMismatch(scopeErr.Reason)
	case err != nil:
		return &output.Error{Code: output.Blocked, Message: err.Error()}
	default:
		return nil
	}
}
