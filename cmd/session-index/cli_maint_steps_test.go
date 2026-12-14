package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/wamra/session-index/internal/store"
)

// More reusable steps, for the commands that write or check the archive.

// givenSeedTranscript writes (again) the two-line session of seedRoot under root.
func givenSeedTranscript(t *testing.T, root string) string {
	t.Helper()
	return givenTranscript(t, root, "proj", tsid,
		userLine(tsid, "u1", "2026-01-01T00:00:01Z", "Please investigate the zebrafish migration problem in detail"),
		assistantLine(tsid, "a1", "2026-01-01T00:00:02Z", "The zebrafish migration fails because of a missing index on the table."))
}

// givenHealthyInstall makes everything doctor checks outside the archive
// healthy: the plugin is enabled in the settings file of the test's home
// folder, and the model provider is a local server that lists the default
// embedding and summary models. seedRoot or givenArchive must have run.
func givenHealthyInstall(t *testing.T) {
	t.Helper()
	settings := settingsPathDefault()
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte(`{"enabledPlugins":{"session-index@wammy-plugins":true}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/tags" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fmt.Fprint(w, `{"models":[{"name":"embeddinggemma:latest","model":"embeddinggemma:latest"},{"name":"gemma4:e4b","model":"gemma4:e4b"}]}`)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("SESSION_INDEX_OLLAMA", srv.URL)
}

// archiveCounts are row counts of the archive's main tables.
type archiveCounts struct{ files, records, messages, chunks int }

// thenArchiveCounts fails unless the archive at db holds exactly want.
func thenArchiveCounts(t *testing.T, db string, want archiveCounts) {
	t.Helper()
	st, err := store.OpenReadOnly(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var got archiveCounts
	for q, dst := range map[string]*int{
		`SELECT count(*) FROM files`:    &got.files,
		`SELECT count(*) FROM records`:  &got.records,
		`SELECT count(*) FROM messages`: &got.messages,
		`SELECT count(*) FROM chunks`:   &got.chunks,
	} {
		if err := st.DB().QueryRow(q).Scan(dst); err != nil {
			t.Fatal(err)
		}
	}
	if got != want {
		t.Fatalf("archive holds %+v, want %+v", got, want)
	}
}

// givenRows runs statements against the archive at db, to put it in a state
// no command produces (damage, leftovers of older versions). Foreign keys are
// not enforced while it runs, so rows that point nowhere can be made.
func givenRows(t *testing.T, db string, stmts ...string) {
	t.Helper()
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	conn, err := st.DB().Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, q := range append([]string{`PRAGMA foreign_keys=OFF`}, stmts...) {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys=ON`); err != nil {
		t.Fatal(err)
	}
}
