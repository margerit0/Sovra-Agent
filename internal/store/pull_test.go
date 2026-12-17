package store

import (
	"sovra/internal/store/testschema"
	"testing"
)

func TestB14PullMigration(t *testing.T) {
	checkB13Upgrade(t, 39, testschema.DropPull, "pull_deliveries")
}
