package server

import (
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/consent"
)

func TestSecretRedactionIncludesPendingPreviousKey(t *testing.T) {
	const previous = "fake-previous-server-key"
	sec := config.Secrets{APIKey: "fake-current", PendingConsentRotation: &consent.PendingRotation{PreviousAPIKey: previous}}
	if out := Redact("old "+previous+" new fake-current", sec); strings.Contains(out, previous) || strings.Contains(out, "fake-current") {
		t.Errorf("redaction left a current or pending key: %q", out)
	}
}
