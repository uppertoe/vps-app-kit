// Package teamsetting rejects the retired setting without treating it as a team claim.
package teamsetting

import (
	"errors"
	"os"
)

// Check keeps a removed setting from silently making an app unscoped. Empty
// values are unused; any nonempty legacy value needs an explicit migration.
func Check() error {
	if os.Getenv("GATEWAY_SENDS_TENANT") != "" {
		return errors.New("GATEWAY_SENDS_TENANT was removed in v0.30.0; remove it and use GATEWAY_SENDS_TEAM for an app whose gateway signs team claims")
	}
	return nil
}
