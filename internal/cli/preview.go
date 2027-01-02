package cli

import (
	"strings"

	"github.com/Barben360/backsight/internal/config"
	consentpkg "github.com/Barben360/backsight/internal/consent"
	"github.com/Barben360/backsight/internal/consentgate"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/setup"
	"github.com/Barben360/backsight/internal/state"
)

// previewResume adds the per-invocation flag once, including when the
// command's own resume builder already preserved it.
func previewResume(resume string) string {
	if strings.Contains(resume, "--allow-preview") {
		return resume
	}
	return resume + " --allow-preview"
}

// requirePreviewBulk gates one manual bulk operation on Mistral 5. The flag
// is deliberately per invocation; the acknowledged record must also match
// the current native provider, model, normalized endpoint, terms and epoch.
// A non-Preview model needs neither and returns a nil scope. Refusals read
// state but never write it.
func requirePreviewBulk(d paths.Dirs, cfg config.Config, allow bool, resume string) (*consentpkg.Record, error) {
	if !config.IsMistral5Model(cfg.LLM.Model) {
		return nil, nil
	}
	resume = previewResume(resume)
	if !allow {
		return nil, &output.Error{Code: output.NeedsUser, Resume: resume,
			Message: "this operation sends or reprocesses existing memories with a Mistral Public Preview model: add --allow-preview to go on; nothing was changed"}
	}
	rec, err := setup.Load(d.SetupFile())
	if err != nil {
		return nil, &output.Error{Code: output.Blocked, Message: err.Error()}
	}
	st, err := state.Load(d.StateFile())
	if err != nil {
		return nil, &output.Error{Code: output.Blocked, Message: err.Error()}
	}
	required, confirmed, current, _, err := previewScopeForState(cfg, rec, &st)
	if err != nil {
		return nil, &output.Error{Code: output.Blocked, Message: err.Error()}
	}
	if (!required || !confirmed || current == nil) && cfg.Server.Mode == "remote" {
		return nil, &output.Error{Code: output.NeedsUser, Resume: resume, Message: consentgate.ClientReason + ", then rerun " + resume + "; nothing was changed"}
	}
	if !required || !confirmed || current == nil {
		return nil, &output.Error{Code: output.NeedsUser, Resume: resume,
			Message: "the current Mistral Public Preview scope is not acknowledged; run backsight setup to acknowledge this provider, model and endpoint, then rerun " + resume + "; nothing was changed"}
	}
	scope := *current
	scope.Acknowledged = true
	return &scope, nil
}

// previewQueueHold reports why an unattended queue must not send. The queue
// carries the historical scope its user explicitly allowed; every tick checks
// that record against both the current config and the current acknowledgment.
// A missing, stale or unreadable record holds the queue without changing it.
func previewQueueHold(d paths.Dirs, cfg config.Config, recorded *consentpkg.Record, operation, resume string) string {
	if !config.IsMistral5Model(cfg.LLM.Model) {
		return ""
	}
	resume = previewResume(resume)
	hold := func(reason string) string {
		return operation + " held: " + reason + "; rerun " + resume
	}
	if recorded == nil || !recorded.Acknowledged {
		return hold("no exact Mistral Public Preview scope was recorded for this queue")
	}
	rec, err := setup.Load(d.SetupFile())
	if err != nil {
		return hold("its Preview acknowledgment could not be read")
	}
	st, err := state.Load(d.StateFile())
	if err != nil {
		return hold("its Preview acknowledgment could not be read")
	}
	required, confirmed, current, _, err := previewScopeForState(cfg, rec, &st)
	if err != nil {
		return hold("its Preview acknowledgment could not be read")
	}
	if (!required || !confirmed || current == nil) && cfg.Server.Mode == "remote" {
		return hold(consentgate.ClientReason)
	}
	if !required || !confirmed || current == nil {
		return hold("the current Mistral Public Preview scope is not acknowledged")
	}
	if !recorded.SameScope(*current) {
		return hold("the provider, model, endpoint, terms or consent epoch changed")
	}
	return ""
}
