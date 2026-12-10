package main

import (
	"io"
	"path/filepath"
	"testing"
)

// Another process can create the archive between search's failed read-only
// open and its check that the file exists. Search must then open it, not
// report the stale "no such file".
func TestSearchOpenWhileArchiveIsCreated(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("SESSION_INDEX_DB", filepath.Join(t.TempDir(), "archive.db"))
	afterSearchOpenFailed = func() {
		st, err := openStore()
		if err != nil {
			t.Fatal(err)
		}
		st.Close()
	}
	defer func() { afterSearchOpenFailed = nil }()
	st, err := openSearchStore(io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
}
