// mkftsnul writes a plaintext archive with the v1.1.0 build (ncruces v0.21.3)
// whose FTS5 tables index text containing NUL bytes. It must be built in a
// v1.1.0 checkout, not this one:
//
//	git worktree add --detach /private/tmp/si-v110 v1.1.0
//	mkdir -p /private/tmp/si-v110/cmd/mkftsnul && cp main.go /private/tmp/si-v110/cmd/mkftsnul/
//	cd /private/tmp/si-v110 && SESSION_INDEX_KEY_DIR=/private/tmp/k go run ./cmd/mkftsnul out.sqlite /private/tmp/root
//	gzip -9 -c out.sqlite > legacy-fts-nul.db.gz
package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/wamra/session-index/internal/ingest"
	"github.com/wamra/session-index/internal/store"
)

const sid = "22222222-2222-2222-2222-222222222222"

func main() {
	out := os.Args[1]
	root := os.Args[2]
	st, err := store.Open(out)
	must(err)
	defer st.Close()
	p := filepath.Join(root, "proj", sid+".jsonl")
	must(os.MkdirAll(filepath.Dir(p), 0o755))
	var lines string
	for i := 0; i < 6; i++ {
		lines += fmt.Sprintf(`{"type":"user","uuid":"u%d","sessionId":"%s","timestamp":"2026-01-01T00:00:%02dZ","cwd":"/work/x","message":{"role":"user","content":"before nul marker %d alphaword\u0000afternul hiddenword%d tail text long enough to be a chunk of its own"}}`+"\n", i, sid, i, i, i)
		lines += fmt.Sprintf(`{"type":"user","uuid":"r%d","sessionId":"%s","timestamp":"2026-01-01T00:01:%02dZ","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t%d","content":"tool output %d visible\u0000zebrahidden%d after the nul byte"}]}}`+"\n", i, sid, i, i, i, i)
	}
	lines += `{"type":"user","uuid":"plainr","sessionId":"` + sid + `","timestamp":"2026-01-01T00:02:01Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tp","content":"plain tool output without nul"}]}}` + "\n"
	lines += `{"type":"user","uuid":"plain","sessionId":"` + sid + `","timestamp":"2026-01-01T00:02:00Z","message":{"role":"user","content":"a plain row without any nul byte in it at all, long enough"}}` + "\n"
	must(os.WriteFile(p, []byte(lines), 0o644))
	ctx := context.Background()
	_, err = ingest.File(ctx, st, root, p, "fixture")
	must(err)
	db := st.DB()
	for i := 0; i < 5; i++ {
		nul := "\x00"
		if i == 4 {
			nul = " "
		}
		_, err = db.Exec(`INSERT INTO assets(path, kind, size, raw) VALUES(?, 'plan', 1, x'00')`, fmt.Sprintf("/fixture/plans/p%d.md", i))
		must(err)
		var id int64
		must(db.QueryRow(`SELECT last_insert_rowid()`).Scan(&id))
		_, err = db.Exec(`INSERT INTO asset_fts(text, asset_id) VALUES(?, ?)`, fmt.Sprintf("asset %d head"+nul+"assettail%d", i, i), id)
		must(err)
		_, err = db.Exec(`INSERT INTO file_fts(file_path, change_id) VALUES(?, ?)`, fmt.Sprintf("/work/f%d"+nul+".go", i), 1000+i)
		must(err)
	}
	for _, t := range []string{"chunk_fts", "tool_fts", "asset_fts", "file_fts"} {
		var n int
		must(db.QueryRow(`SELECT count(*) FROM ` + t).Scan(&n))
		_, err := db.Exec(`INSERT INTO ` + t + `(` + t + `) VALUES('integrity-check')`)
		fmt.Printf("%s rows=%d integrity=%v\n", t, n, err)
	}
	var nulTool, nulChunk int
	db.QueryRow(`SELECT count(*) FROM tool_fts WHERE instr(text, char(0))>0`).Scan(&nulTool)
	db.QueryRow(`SELECT count(*) FROM chunks WHERE instr(text, char(0))>0`).Scan(&nulChunk)
	fmt.Println("nul tool rows", nulTool, "nul chunks", nulChunk)
	_, err = db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	must(err)
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}
