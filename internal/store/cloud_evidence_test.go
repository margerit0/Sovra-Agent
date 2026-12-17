package store

import (
	"sovra/internal/store/testschema"
	"testing"
)

func TestB13EvidenceMigration(t *testing.T) {
	checkB13Upgrade(t, 36, testschema.DropCloud, "cloud_evidence")
}
