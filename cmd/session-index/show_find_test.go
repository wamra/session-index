package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wamra/session-index/internal/store"
)

func TestShowFindListsToolTextOldestFirst(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	db := st.DB()
	for _, r := range []struct {
		id       int64
		uuid, ts string
		toolText string
	}{
		{1, "u-late", "2026-01-02T00:00:00Z", "later mention of zebra_token here"},
		{2, "u-early", "2026-01-01T00:00:00Z", "const K = \"zebra_token\""},
		{3, "u-none", "2026-01-01T12:00:00Z", "unrelated"},
	} {
		if _, err := db.Exec(`INSERT INTO files(id,path) VALUES (?,?)`, r.id, r.uuid); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO records(id,file_id,line_no,byte_off,byte_len,uuid,type,session_id,ts) VALUES (?,?,1,0,0,?,'assistant','s1',?)`, r.id, r.id, r.uuid, r.ts); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO tool_fts(text,record_id) VALUES (?,?)`, r.toolText, r.id); err != nil {
			t.Fatal(err)
		}
	}
	var out, errw bytes.Buffer
	if code := showFind(t.Context(), db, "s1", "zebra_token", &out, &errw); code != 0 {
		t.Fatalf("code %d: %s", code, errw.String())
	}
	got := out.String()
	if strings.Index(got, "u-early") < 0 || strings.Index(got, "u-early") > strings.Index(got, "u-late") || strings.Contains(got, "u-none") {
		t.Fatalf("order/filter wrong:\n%s", got)
	}
	if code := showFind(t.Context(), db, "s1", "absent_token", &out, &errw); code != 1 {
		t.Fatalf("missing token: code %d", code)
	}
}
