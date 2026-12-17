package store

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"

	"sovra/internal/protocol"
	"sovra/internal/store/testschema"
)

func TestB15SwitchBackMigration(t *testing.T) {
	checkB13Upgrade(t, 40, testschema.DropSwitchBack, "session_switches")
}

// 首轮 Windows 在新增迁移之前出现一次建库错误。逐阶段核原始脚本和结构，
// 不通过重复挑选通过结果，也不把未再现的旧迁移错误宣称修复。
func TestB15MigrationSQL(t *testing.T) {
	db, err := openPool(t.Context(), filepath.Join(t.TempDir(), ledger), false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	files, err := migrations.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		raw, err := migrations.ReadFile("migrations/" + file.Name())
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(string(raw)); err != nil {
			var schema sql.NullString
			_ = tx.QueryRow("SELECT sql FROM sqlite_schema WHERE name='assignments'").Scan(&schema)
			t.Fatalf("%s sha256=%s schema=%s: %v", file.Name(), protocol.Digest(raw), schema.String, err)
		}
		var checked string
		if err = tx.QueryRow("PRAGMA integrity_check").Scan(&checked); err != nil || checked != "ok" {
			t.Fatal(file.Name(), checked, err)
		}
		var schema string
		err = tx.QueryRow("SELECT coalesce((SELECT sql FROM sqlite_schema WHERE name='assignments'),'')").Scan(&schema)
		if err != nil {
			t.Fatal(err)
		}
		t.Log(fmt.Sprintf("%s script=%s assignments=%s integrity=ok", file.Name(), protocol.Digest(raw), protocol.Digest([]byte(schema))))
	}
	if len(files) != testschema.Version {
		t.Fatal("迁移版本不一致")
	}
}
