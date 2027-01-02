package doctor

import (
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/consent"
)

func consentCheckOrNil(r Report) *Check {
	for i := range r.Checks {
		if r.Checks[i].ID == "consent" {
			return &r.Checks[i]
		}
	}
	return nil
}

// A server stuck in the middle of a key change, whatever its model, sends
// nothing until someone acts: doctor names it and the command, never the key.
func TestDoctorNamesAnUnfinishedKeyChange(t *testing.T) {
	f := newFixture(t)
	putMistralConfig(t, f, "", "mistral-small-2603", "")
	if err := config.UpdateSecrets(f.env.Dirs.SecretsFile(), func(s *config.Secrets) error {
		s.PendingConsentRotation = &consent.PendingRotation{ID: "r", Phase: consent.PhaseStarted, PreviousAPIKey: "previous-key-previous-key"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	c := consentCheckOrNil(f.run())
	if c == nil || c.Status != Error || !strings.Contains(c.Fix, "backsight server start") || strings.Contains(c.Summary+c.Detail+c.Fix, "previous-key") {
		t.Errorf("check %+v", c)
	}
}

// A Preview model nobody accepted holds every send: the host's fix is setup,
// a client's is connect. An ordinary install gets no line about it.
func TestDoctorNamesAPreviewModelNotAccepted(t *testing.T) {
	for runtime, fix := range map[string]string{"": "backsight setup", "remote": "backsight connect"} {
		f := newFixture(t)
		putMistralConfig(t, f, runtime, "mistral-5-flash", "")
		if c := consentCheckOrNil(f.run()); c == nil || c.Status != Error || !strings.Contains(c.Fix, fix) {
			t.Errorf("runtime %q: check %+v, want an error fixed by %s", runtime, c, fix)
		}
		putMistralConfig(t, f, runtime, "mistral-small-2603", "")
		if c := consentCheckOrNil(f.run()); c != nil {
			t.Errorf("runtime %q, an ordinary model: %+v", runtime, c)
		}
	}
}
