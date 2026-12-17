package store

import (
	"fmt"
	"path/filepath"
	"sovra/internal/store/testschema"
	"testing"
	"time"
)

func checkB13Upgrade(t *testing.T, version int, drop, table string) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint("rollback-", fail), func(t *testing.T) {
			loc := location(t)
			s := mustOpen(t, loc)
			stmt := drop + fmt.Sprintf(" PRAGMA user_version=%d;", version)
			if fail {
				stmt += "CREATE TABLE " + table + "(collision INTEGER);"
			}
			if _, err := s.writer.Exec(stmt); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			up, err := Open(t.Context(), loc)
			if up != nil {
				defer up.Close()
			}
			if (err != nil) != fail {
				t.Fatal(err)
			}
			db, err := openPool(t.Context(), filepath.Join(loc.Dir, ledger), true)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var got int
			want := testschema.Version
			if fail {
				want = version
			}
			if err = db.QueryRow("PRAGMA user_version").Scan(&got); err != nil || got != want {
				t.Fatal(got, err)
			}
		})
	}
}
func TestB13TransferMigration(t *testing.T) {
	checkB13Upgrade(t, 35, testschema.DropTransfer, "transfers")
}

func TestB13TransferClock(t *testing.T) {
	// 模拟同一次观测中独立的墙钟读数与单调时长。
	b := time.Unix(100, 0)
	if currentTransferTime(b, 2*time.Second, time.Unix(99, 0)) != time.Unix(102, 0).UnixNano() {
		t.Fatal("rollback extended deadline")
	}
}
