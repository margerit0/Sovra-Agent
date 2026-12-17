package store

import (
	"sovra/internal/store/testschema"
	"testing"
)

func TestB14ReconnectMigration(t *testing.T) {
	checkB13Upgrade(t, 38, testschema.DropReconnect, "remote_sync")
}
