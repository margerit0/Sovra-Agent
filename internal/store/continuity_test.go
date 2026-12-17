package store

import (
	"testing"

	"sovra/internal/store/testschema"
)

func TestB15ContinuityMigration(t *testing.T) {
	checkB13Upgrade(t, 41, testschema.DropContinuity, "continuity_requests")
}
