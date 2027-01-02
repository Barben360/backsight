package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/config"
	consentpkg "github.com/Barben360/backsight/internal/consent"
	"github.com/Barben360/backsight/internal/redact"
	"github.com/Barben360/backsight/internal/server"
)

func pendingTestSecrets() config.Secrets {
	return config.Secrets{APIKey: "fake-current-key", UIKey: "fake-ui-key", DBPassword: "fake-db-key", LLMAPIKey: "fake-llm-key", BackupIdentity: "fake-backup-key",
		PendingConsentRotation: &consentpkg.PendingRotation{ID: "rotation", Phase: consentpkg.PhaseWriteAhead, PreviousAPIKey: "fake-old-\"\\-\n-<&-key"}}
}

func TestPendingRotationRedactionEverywhere(t *testing.T) {
	sec := pendingTestSecrets()
	previous := sec.PendingConsentRotation.PreviousAPIKey
	escapedJSON, _ := json.Marshal(previous)
	escaped := strings.TrimSuffix(strings.TrimPrefix(string(escapedJSON), `"`), `"`)
	for _, input := range []string{"raw " + previous, "json " + escaped} {
		if out := server.Redact(server.Redact(input, sec), jsonEscaped(sec)); strings.Contains(out, previous) || strings.Contains(out, escaped) {
			t.Errorf("raw/JSON-escaped redaction left the pending key: %q", out)
		}
	}
	if err := redacted(errors.New("leak "+previous), sec); strings.Contains(err.Error(), previous) {
		t.Errorf("redacted error left the pending key: %v", err)
	}
	tree := redactedTree(map[string]any{"prompt": "leak " + previous}, sec)
	rawTree, _ := json.Marshal(tree)
	if strings.Contains(string(rawTree), previous) {
		t.Errorf("redactedTree left the pending key: %s", rawTree)
	}
	var out bytes.Buffer
	w := redactingWriter{w: &out, sec: func() []config.Secrets { return []config.Secrets{sec} }}
	raw, _ := json.Marshal(map[string]string{"error": "leak " + previous})
	if _, err := w.Write(raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), previous) || strings.Contains(out.String(), escaped) {
		t.Errorf("redactingWriter left the pending key: %s", out.String())
	}
}

func TestSecretValuesIncludePendingPreviousKey(t *testing.T) {
	home := isolate(t)
	d := pathsOf(home)
	sec := pendingTestSecrets()
	if err := config.UpdateSecrets(d.SecretsFile(), func(s *config.Secrets) error { *s = sec; return nil }); err != nil {
		t.Fatal(err)
	}
	previous := sec.PendingConsentRotation.PreviousAPIKey
	values := localSecretValues()
	if !slices.Contains(values, previous) {
		t.Fatalf("localSecretValues omitted the nested pending key")
	}
	if out := redact.Values("leak "+previous, values); strings.Contains(out, previous) {
		t.Errorf("local redaction left the pending key: %q", out)
	}
}
