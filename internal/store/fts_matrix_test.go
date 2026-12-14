package store

import (
	"context"
	"database/sql"
	"testing"

	"github.com/wamra/session-index/internal/matrixtest"
)

// The row every combination adds, without and with a NUL byte. Indexed text
// never keeps a NUL: a rebuild replaces it by a space (FTSText).
const (
	ftsClean   = "wombat alpha"
	ftsWithNul = "wombat\x00alpha"
	ftsWord    = "wombat"
	ftsRowID   = 50
)

// Full: 12 combinations; the kind of table and the NUL byte each change what
// an operation may do.
var ftsMatrix = matrixtest.Matrix{
	Name:     "full-text index maintenance",
	Strategy: matrixtest.Full,
	Dims: []matrixtest.Dim{
		{Name: "table", Levels: []string{"tool_fts", "chunk_fts"}}, // content stored in the table / in chunks
		{Name: "text", Levels: []string{"clean", "nul"}},
		{Name: "operation", Levels: []string{"delete", "clear", "rebuild"}},
	},
}

// The oracle, from the comment at the top of fts_nul.go and the documentation
// of DeleteFTS, DeleteChunkFTS, ClearFTS and RebuildFTS:
//   - delete: a clean row leaves the index at once; a row with a NUL is left
//     and recorded in fts_pending, and the next normal open removes it;
//   - clear: every row of that table leaves the index and its pending deletes
//     go, other tables keep theirs, and the content of an external-content
//     table is not touched;
//   - rebuild: nothing is lost, a NUL in the indexed text becomes a space,
//     every pending delete is applied and the archive is marked.
func TestFTSMatrix(t *testing.T) {
	ctx := context.Background()
	matrixtest.Run(t, ftsMatrix, func(t *testing.T, c matrixtest.Combo) {
		table, withNul := c.Get("table"), c.Is("text", "nul")
		other := map[string]string{"tool_fts": "chunk_fts", "chunk_fts": "tool_fts"}[table]
		seeded := map[string]int{"tool_fts": seedTools, "chunk_fts": seedRecords}
		text := ftsClean
		if withNul {
			text = ftsWithNul
		}
		path := givenArchiveFile(t, atPlain)
		st, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		closed := false
		defer func() {
			if !closed {
				st.Close()
			}
		}()
		db := st.DB()
		find := func(db *sql.DB, tbl, word string, want int) {
			t.Helper()
			thenCount(t, db, want, `SELECT count(*) FROM "`+tbl+`" WHERE "`+tbl+`" MATCH ?`, word)
		}
		if table == "tool_fts" {
			_, err = db.Exec(`INSERT INTO tool_fts(rowid, text, record_id) VALUES(?, ?, 1)`, ftsRowID, text)
		} else {
			if _, err = db.Exec(`INSERT INTO chunks(id, record_id, session_id, seq, text) VALUES(?, 1, 's1', 1, ?)`, ftsRowID, text); err == nil {
				_, err = db.Exec(`INSERT INTO chunk_fts(rowid, text) VALUES(?, ?)`, ftsRowID, text)
			}
		}
		if err != nil {
			t.Fatal(err)
		}
		find(db, table, ftsWord, 1)
		// A pending delete of another table, which no operation on this one may drop
		// except the rebuild of everything.
		if _, err := db.Exec(`INSERT INTO fts_pending(tbl, rid, digest) VALUES(?, 999, 'none')`, other); err != nil {
			t.Fatal(err)
		}

		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		switch c.Get("operation") {
		case "delete":
			if table == "tool_fts" {
				n, err := DeleteFTS(ctx, tx, table, `rowid=?`, ftsRowID)
				if err != nil || n != 1 {
					t.Fatalf("DeleteFTS = %d, %v; want 1 row", n, err)
				}
			} else {
				if err := DeleteChunkFTS(ctx, tx, ftsRowID, text); err != nil {
					t.Fatal(err)
				}
				if _, err := tx.Exec(`DELETE FROM chunks WHERE id=?`, ftsRowID); err != nil {
					t.Fatal(err)
				}
			}
		case "clear":
			if err := ClearFTS(ctx, tx, table); err != nil {
				t.Fatal(err)
			}
		case "rebuild":
			if _, err := tx.Exec(`DELETE FROM meta WHERE key=?`, FTSRebuiltKey); err != nil {
				t.Fatal(err)
			}
			if err := RebuildFTS(ctx, tx); err != nil {
				t.Fatal(err)
			}
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}

		pending := func(tbl string, want int) {
			t.Helper()
			thenCount(t, db, want, `SELECT count(*) FROM fts_pending WHERE tbl=?`, tbl)
		}
		switch c.Get("operation") {
		case "delete":
			pending(other, 1)
			if !withNul {
				pending(table, 0)
				find(db, table, ftsWord, 0)
				find(db, table, seedWord, seeded[table])
				return
			}
			thenCount(t, db, 1, `SELECT count(*) FROM fts_pending WHERE tbl=? AND rid=?`, table, ftsRowID)
			if table == "tool_fts" {
				find(db, table, ftsWord, 1) // left in place until the next normal open
			}
			// The next normal open applies the pending delete and rebuilds.
			if err := st.Close(); err != nil {
				t.Fatal(err)
			}
			closed = true
			again := givenOpen(t, path)
			find(again.DB(), table, ftsWord, 0)
			thenCount(t, again.DB(), 0, `SELECT count(*) FROM fts_pending`)
			thenSeedIntact(t, again.DB())
			if err := ftsIntegrity(again.DB(), table); err != nil {
				t.Fatalf("integrity-check after the open: %v", err)
			}
		case "clear":
			pending(table, 0)
			pending(other, 1)
			find(db, table, ftsWord, 0)
			find(db, table, seedWord, 0)
			find(db, other, seedWord, seeded[other])
			if table == "chunk_fts" {
				thenCount(t, db, seedRecords+1, `SELECT count(*) FROM chunks`)
			} else {
				thenCount(t, db, 0, `SELECT count(*) FROM tool_fts`)
			}
			if err := ftsIntegrity(db, other); err != nil {
				t.Fatalf("integrity-check of the other table: %v", err)
			}
		case "rebuild":
			thenCount(t, db, 0, `SELECT count(*) FROM fts_pending`)
			thenCount(t, db, 1, `SELECT count(*) FROM meta WHERE key=?`, FTSRebuiltKey)
			find(db, table, ftsWord, 1)
			thenSeedIntact(t, db)
			src := `SELECT text FROM tool_fts WHERE rowid=?`
			if table == "chunk_fts" {
				src = `SELECT text FROM chunks WHERE id=?`
			}
			var got string
			if err := db.QueryRow(src, ftsRowID).Scan(&got); err != nil || got != ftsClean {
				t.Fatalf("indexed text %q (%v), want %q", got, err, ftsClean)
			}
			for _, tbl := range legacyFTS {
				if err := ftsIntegrity(db, tbl); err != nil {
					t.Fatalf("integrity-check of %s: %v", tbl, err)
				}
			}
		}
	})
}

// Which FTS helper accepts which table, and what a wrong name gets.
func TestFTSHelpersRefuseWrongTables(t *testing.T) {
	ctx := context.Background()
	st := givenOpen(t, givenArchiveFile(t, atPlain))
	db := st.DB()
	for name, tc := range map[string]struct {
		run  func() error
		want string
	}{
		"DeleteFTS on an external-content table": {func() error { _, err := DeleteFTS(ctx, db, "chunk_fts", "rowid=1"); return err }, "external-content table chunk_fts"},
		"DeleteFTS on a table that is not there": {func() error { _, err := DeleteFTS(ctx, db, "nope_fts", "rowid=1"); return err }, "no fts table nope_fts"},
		"DeleteFTS with a quoted name":           {func() error { _, err := DeleteFTS(ctx, db, `a"b`, "rowid=1"); return err }, "fts table name"},
		"DeleteFTS with a broken condition":      {func() error { _, err := DeleteFTS(ctx, db, "tool_fts", "no_such_column=1"); return err }, "no_such_column"},
		"ClearFTS on a table that is not there":  {func() error { return ClearFTS(ctx, db, "nope_fts") }, "no fts table nope_fts"},
		"FTSCommand with a spaced name":          {func() error { return FTSCommand(ctx, db, "tool fts", "rebuild") }, "fts table name"},
		"FTSCommand with an unknown command":     {func() error { return FTSCommand(ctx, db, "tool_fts", "no-such-command") }, "tool_fts no-such-command"},
		"rebuild of a table that is not there":   {func() error { return rebuildFTSTable(ctx, db, "nope_fts") }, "no fts table nope_fts"},
	} {
		t.Run(name, func(t *testing.T) { thenErrHas(t, tc.run(), tc.want) })
	}
	thenSeedIntact(t, db)
	got, err := FTSTables(ctx, db)
	if err != nil || len(got) != len(legacyFTS) {
		t.Fatalf("FTSTables = %v, %v", got, err)
	}
	for i, n := range legacyFTS {
		if got[i] != n {
			t.Fatalf("FTSTables = %v, want %v", got, legacyFTS)
		}
	}
}
