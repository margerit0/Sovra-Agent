package store

import (
	"sovra/internal/store/testschema"
	"testing"
)

func TestB13RetentionMigration(t *testing.T) {
	checkB13Upgrade(t, 37, testschema.DropRetention, "evidence_retention")
}

func TestB13RetentionClock(t *testing.T) {
	for _, tc := range [][2]int64{{999, 1000}, {1000, 999}, {1000, 1000}} {
		first, last := evidenceWindow(tc[0], tc[1])
		if last < 1000 || first >= 1000 && (tc[0] < 1000 || tc[1] < 1000) {
			t.Fatal("clock disagreement")
		}
	}
}
