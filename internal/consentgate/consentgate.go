// Package consentgate compares the configured native LLM scope with the
// active host acknowledgment. It sits below cli and retain so every send path
// uses the same check without an import cycle.
package consentgate

import (
	"fmt"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/consent"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/setup"
	"github.com/Barben360/backsight/internal/state"
)

// ScopeError is a missing or mismatched acknowledgment, not an I/O failure.
type ScopeError struct{ Reason string }

func (e *ScopeError) Error() string { return e.Reason }

func scopeError(reason string) error { return &ScopeError{Reason: reason} }

// Check requires an exact active record for Mistral 5 and no active Preview
// record for an ordinary model. It reads state and the setup acknowledgment;
// it never writes either one. remote: this PC is a client, whose [llm] is its
// host's; what it accepted is then recorded under the joined server's id.
func Check(d paths.Dirs, llm config.LLM, remote bool) error {
	st, err := state.Load(d.StateFile())
	if err != nil {
		return fmt.Errorf("reading the active consent state: %w", err)
	}
	if remote {
		return checkClient(d, llm, st)
	}
	if !config.IsMistral5Model(llm.Model) {
		if st.Consent != nil {
			return scopeError("the configuration switched away from the acknowledged Mistral Public Preview scope without rotating the server credential")
		}
		return nil
	}
	if st.Consent == nil {
		return scopeError("the Mistral Public Preview scope has no active acknowledged host record")
	}
	active := *st.Consent
	if st.ConsentHostID == "" || active.HostID != st.ConsentHostID || active.ConsentEpoch == "" || !active.Acknowledged {
		return scopeError("the active Mistral Public Preview host, epoch or acknowledgment is incomplete")
	}
	rec, err := setup.Load(d.SetupFile())
	if err != nil {
		return fmt.Errorf("reading the Preview acknowledgment: %w", err)
	}
	var recorded setupRecord
	if rec != nil {
		recorded.value, recorded.ok = rec.PreviewConsents[st.ConsentHostID]
	}
	desired := setup.NewPreviewScope(llm.Provider, llm.Model, llm.BaseURL, st.ConsentHostID, recorded.value.ServerID, recorded.value.ConsentEpoch)
	if !recorded.ok || !recorded.value.Acknowledged || !recorded.value.SameScope(desired) || !active.SameScope(desired) {
		return scopeError("the native LLM provider, model, normalized endpoint host, terms or consent epoch changed")
	}
	return nil
}

// ClientReason is why a client's Preview scope holds its sends, and the way out.
const ClientReason = "this PC has not accepted the Mistral Public Preview terms its server's host extracts under: join it again with backsight connect and a new token (backsight server token, on the host)"

func checkClient(d paths.Dirs, llm config.LLM, st state.State) error {
	if !config.IsMistral5Model(llm.Model) {
		return nil
	}
	rec, err := setup.Load(d.SetupFile())
	if err != nil {
		return fmt.Errorf("reading the Preview acknowledgment: %w", err)
	}
	serverID := ""
	if st.RemoteServer != nil {
		serverID = st.RemoteServer.ID
	}
	if _, confirmed := rec.ClientPreviewScope(serverID, llm.Provider, llm.Model); !confirmed {
		return scopeError(ClientReason)
	}
	return nil
}

// setupRecord is the optional acknowledgment for the active host.
type setupRecord struct {
	value consent.Record
	ok    bool
}
