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
		return fmt.Errorf("the consent rotation journal cannot be read: %w; run backsight server start", err)
	}
	if sec.PendingConsentRotation != nil {
		return fmt.Errorf("a consent credential rotation is unfinished (phase %s): run backsight server start to recover before sending", sec.PendingConsentRotation.Phase)
	}
	return nil
}
