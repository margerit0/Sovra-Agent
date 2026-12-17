package store

import (
	"path/filepath"
	"testing"

	"sovra/internal/domain"
	"sovra/internal/store/testschema"
)

func TestB12WriterMigration(t *testing.T) {
	for _, fail := range []bool{false, true} {
		name := "upgrade"
		if fail {
			name = "rollback"
		}
		t.Run(name, func(t *testing.T) {
			loc := location(t)
			s := mustOpen(t, loc)
			o, b := attemptTicket(t, s, 1, domain.Patch)
			if _, err := s.Assign(t.Context(), o.TicketID, b); err != nil {
				t.Fatal(err)
			}
			sql := testschema.DropTransfer + "DROP TABLE workspace_writers; PRAGMA user_version=34;"
			if fail {
				sql += "CREATE TABLE workspace_writers(collision INTEGER);"
			}
			if _, err := s.writer.Exec(sql); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			upgraded, err := Open(t.Context(), loc)
			if upgraded != nil {
				defer upgraded.Close()
			}
			if (err != nil) != fail {
				t.Fatal(err)
			}
			db, err := openPool(t.Context(), filepath.Join(loc.Dir, ledger), true)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var version, count int
			want := testschema.Version
			if fail {
				want = 34
			}
			if err = db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != want {
				t.Fatal(version, err)
			}
			if err = db.QueryRow("SELECT count(*) FROM workspace_bindings WHERE ticket_id=? AND workspace_id=? AND base_ref=?", o.TicketID, b.ID, b.Base).Scan(&count); err != nil || count != 1 {
				t.Fatal(count, err)
			}
			if err = db.QueryRow("SELECT count(*) FROM workspace_writers").Scan(&count); err != nil || count != 0 {
				t.Fatal(count, err)
			}
		})
	}
}
