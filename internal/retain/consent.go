package retain

import (
	"errors"
	"fmt"
	"os"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/paths"
)

// PendingRotationHold refuses every send while a host credential rotation is
// unfinished. Reading the journal fails closed; its previous key is never
// included in the error.
func PendingRotationHold(d paths.Dirs) error {
	sec, err := config.LoadSecrets(d.SecretsFile())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("secrets.toml, which says whether a change of the server's API key is unfinished, cannot be read: %w", err)
	}
	if sec.PendingConsentRotation != nil {
		return fmt.Errorf("a change of the server's API key is unfinished (phase %s): run backsight server start, which puts the previous key back", sec.PendingConsentRotation.Phase)
	}
	return nil
}
