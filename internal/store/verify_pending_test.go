package store

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// givenSeededPlainArchive returns the path of a closed plaintext archive that
// holds the seeded rows, and its table row counts.
func givenSeededPlainArchive(t *testing.T) (string, map[string]int64) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "a.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	seedRows(t, st.DB())
	counts, err := tableCounts(context.Background(), st.DB())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if counts["records"] != seedRecords {
		t.Fatalf("fixture: %d records counted, want %d", counts["records"], seedRecords)
	}
	return path, counts
}

// A finished copy is accepted only when it has the same tables with the same
// number of rows as the archive it was made from (convert.go: "checks the
// finished copy at tmp against the source counts"). Each row changes the
// source counts by one step and names the difference the error must report.
func TestCopyIsVerifiedAgainstTheSourceCounts(t *testing.T) {
	path, counts := givenSeededPlainArchive(t)
	tables := len(counts)
	with := func(change func(m map[string]int64)) map[string]int64 {
		m := make(map[string]int64, len(counts))
		for k, v := range counts {
			m[k] = v
		}
		change(m)
		return m
	}
	for _, tc := range []struct {
		name string
		want map[string]int64
		err  string // "" = the copy is accepted
	}{
		{"the same tables and rows", with(func(map[string]int64) {}), ""},
		{"the archive had one more row in a table", with(func(m map[string]int64) { m["records"]++ }),
			fmt.Sprintf("table records: the copy has %d rows, the archive %d", seedRecords, seedRecords+1)},
		{"the archive had one row fewer in a table", with(func(m map[string]int64) { m["records"]-- }),
			fmt.Sprintf("table records: the copy has %d rows, the archive %d", seedRecords, seedRecords-1)},
		{"the archive had one more table", with(func(m map[string]int64) { m["extra_table"] = 0 }),
			fmt.Sprintf("the copy has %d tables, the archive %d", tables, tables+1)},
		{"the archive had one table fewer", with(func(m map[string]int64) { delete(m, "records") }),
			fmt.Sprintf("the copy has %d tables, the archive %d", tables, tables-1)},
		{"the archive had another table of the same size in place of one", with(func(m map[string]int64) {
			m["other_table"] = m["files"]
			delete(m, "files")
		}), "table other_table: the copy has 0 rows"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := verifyCopy(context.Background(), path, "", tc.want)
			if tc.err == "" {
				if err != nil {
					t.Fatalf("a faithful copy was refused: %v", err)
				}
				return
			}
			thenErrHas(t, err, tc.err)
		})
	}
}

// The note a reader prints names how many upgrades are still to be applied.
// The baseline is the schema itself and not an upgrade (pending.go), so an
// archive that records nothing lacks every migration but the first.
func TestUpgradeNoteCountsTheMigrationsNotApplied(t *testing.T) {
	last := migrations[len(migrations)-1].id
	for _, tc := range []struct {
		name   string
		change string // run on a current archive
		want   int    // upgrades the note must name; 0 = no note
	}{
		{"every migration recorded", ``, 0},
		{"the last migration not recorded", fmt.Sprintf(`DELETE FROM migrations WHERE id = %d`, last), 1},
		{"a migration of a later version recorded as well", fmt.Sprintf(`INSERT INTO migrations (id, name, applied_at, app) VALUES (%d, 'later', 'x', 'x')`, last+1), 0},
		{"no migration recorded", `DELETE FROM migrations`, len(migrations)},
		{"no migrations table", `DROP TABLE migrations`, len(migrations) - 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, _ := givenSeededPlainArchive(t)
			db, err := openRaw(path, "", false)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if tc.change != "" {
				if _, err := db.Exec(tc.change); err != nil {
					t.Fatal(err)
				}
			}
			up, err := PendingUpgrade(context.Background(), db)
			if err != nil || len(up.Missing) != 0 {
				t.Fatalf("PendingUpgrade: %+v %v", up, err)
			}
			var notes []string
			for _, n := range up.Notes {
				if strings.Contains(n, "archive upgrade(s)") {
					notes = append(notes, n)
				}
			}
			if tc.want == 0 {
				if len(notes) != 0 {
					t.Fatalf("an upgrade is noted on an archive that had them all: %q", notes)
				}
				return
			}
			want := fmt.Sprintf("%d archive upgrade(s) of this version are not applied yet", tc.want)
			if len(notes) != 1 || !strings.HasPrefix(notes[0], want) {
				t.Fatalf("notes %q, want one starting with %q", notes, want)
			}
		})
	}
}
