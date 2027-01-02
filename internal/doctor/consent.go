package doctor

import (
	"errors"
	"os"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/consentgate"
	"github.com/Barben360/backsight/internal/paths"
)

// checkConsent names what holds every send of this PC until someone acts: a
// change of the server's API key that did not finish, or Mistral Public
// Preview terms not accepted for what the config names. nil when neither
// does: an ordinary install has no such line.
func checkConsent(d paths.Dirs, cfg config.Config) *Check {
	remote := cfg.Server.Mode == "remote"
	sec, err := config.LoadSecrets(d.SecretsFile())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil // the secrets check says so
	}
	if sec.PendingConsentRotation != nil {
		return &Check{ID: "consent", Status: Error, Summary: "a change of the server's API key did not finish: nothing is sent, and no connection token is made",
			Fix: "run backsight server start, which puts the previous key back"}
	}
	err = consentgate.Check(d, cfg.LLM, remote)
	if err == nil {
		return nil
	}
	c := &Check{ID: "consent", Status: Error, Summary: "nothing is sent: the Mistral Public Preview terms are not accepted for this configuration", Detail: err.Error(),
		Fix: "run backsight setup, which asks for them"}
	if remote {
		c.Fix = "make a new token on the host (backsight server token --out FILE), then run backsight connect --token-file FILE here"
	}
	return c
}
