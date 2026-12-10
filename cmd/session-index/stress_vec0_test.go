package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wamra/session-index/internal/keys"
	"github.com/wamra/session-index/internal/store"
)

const stressHoldConvertEnv = "SI_STRESS_HOLD_CONVERT"

func init() {
	// A child with SI_STRESS_HOLD_CONVERT=FILE stops inside the vec0
	// conversion, just before its COMMIT, and announces it by writing FILE.
	stressChildSetup = append(stressChildSetup, func() {
		if f := os.Getenv(stressHoldConvertEnv); f != "" {
			store.BeforeVecConvertCommit = func() {
				os.WriteFile(f, []byte("holding"), 0o600)
				select {}
			}
		}
	})
}

// The first writable opens of an archive from an earlier version (vec0
// chunk_vec) run in parallel while the process converting it is killed just
// before its COMMIT, while the others wait for the write lock. Nothing may be
// lost: the conversion rolls back, a later open converts, every vector of
// the earlier version is kept, hooks archive meanwhile, and the archive
// passes its checks.
func TestStressVec0FirstOpenKilledDuringConversion(t *testing.T) {
	if testing.Short() {
		t.Skip("-short; starts many processes")
	}
	for _, encrypted := range []bool{false, true} {
		t.Run(fmt.Sprintf("encrypted=%v", encrypted), func(t *testing.T) {
			stressVec0(t, encrypted)
		})
	}
}

func vec0Rows(t *testing.T, db string) map[int64]string {
	t.Helper()
	ro, err := store.OpenReadOnly(db)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	m := map[int64]string{}
	err = store.ScanVectors(context.Background(), ro.DB(), store.VecFilter{Meta: true}, func(r *store.VecRow) error {
		s := sha256.Sum256(r.Embedding)
		m[r.ID] = fmt.Sprintf("%s %s %s %s %s %d", hex.EncodeToString(s[:]), r.SessionID, r.Project, r.Kind, r.Role, r.TS)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func stressVec0(t *testing.T, encrypted bool) {
	r := newStressRun(t, 3, 4)
	installLegacyArchive(t, r.db)
	// The fixture records the 768-dim fingerprint of the default embedder;
	// match it to its 4-dim vectors (the embed.dims of this run) so embed runs.
	st, err := store.OpenWith(r.db, store.Opts{DeferVecConvert: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`UPDATE meta SET value = 'ollama|embeddinggemma|4|title: none | text: |v1' WHERE key = 'embedder_fingerprint'`); err != nil {
		t.Fatal(err)
	}
	st.Close()
	old := kdfParams
	kdfParams = keys.Params{Time: 1, MemoryKiB: 64, Threads: 1}
	defer func() { kdfParams = old; stdin = os.Stdin }()
	if encrypted {
		if code, _, e := runWith(t, testPass+"\n", "encrypt"); code != 0 {
			t.Fatalf("encrypt: %d %s", code, e)
		}
	}
	before := vec0Rows(t, r.db)
	if len(before) == 0 || chunkVecLayout(t, r.db) != store.VecLegacy {
		t.Fatalf("fixture: %d vectors, layout %v", len(before), chunkVecLayout(t, r.db))
	}

	flag := filepath.Join(r.dir, "holding")
	var holder *stressProc
	holder, err = r.spawnEnv("holder", "", []string{stressHoldConvertEnv + "=" + flag}, "embed")
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(60 * time.Second)
	for {
		if _, err := os.Stat(flag); err == nil {
			break
		}
		if time.Now().After(deadline) {
			holder.cmd.Process.Kill()
			r.wait(holder)
			b, _ := os.ReadFile(holder.log)
			t.Fatalf("the converting process never reached its COMMIT: %s", b)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// the other first opens start while the conversion holds the write lock
	var others []*stressProc
	start := func(role, in string, args ...string) {
		p, err := r.spawn(role, in, args...)
		if err != nil {
			t.Fatal(err)
		}
		others = append(others, p)
	}
	for i := 0; i < 3; i++ {
		start("embed", "", "embed")
		start("hook", r.hooks[i][0], "ingest", "--stdin-hook")
	}
	start("search", "", "search", "zebrafish", "--mode", "fts", "--json")
	start("stats", "", "stats")
	time.Sleep(500 * time.Millisecond)
	r.mu.Lock()
	if holder.cmd.Process.Kill() == nil {
		holder.killed = true
		r.kills.Add(1)
	}
	r.mu.Unlock()
	r.wait(holder)
	for _, p := range others {
		if code, out := r.wait(p); code != 0 {
			r.fail("%s exited %d: %s", p.role, code, tail(out, 400))
		}
	}
	r.killDetached()

	// catch-up, then the checks
	for _, f := range r.files {
		p, _ := r.spawn("catchup", "", "ingest", "--transcript", f.path)
		if code, out := r.wait(p); code != 0 {
			r.fail("catch-up ingest: %d %s", code, tail(out, 400))
		}
	}
	p, _ := r.spawn("catchup-embed", "", "embed")
	if code, out := r.wait(p); code != 0 {
		r.fail("catch-up embed: %d %s", code, tail(out, 400))
	}
	if l := chunkVecLayout(t, r.db); l != store.VecTable {
		r.fail("layout %v after the catch-up", l)
	}
	if _, err := os.Stat(store.VecConvertFailedPath(r.db)); err == nil {
		b, _ := os.ReadFile(store.VecConvertFailedPath(r.db))
		r.fail("a conversion failed: %s", b)
	}
	r.verify(false)

	// every vector of the earlier version is kept, except those whose rowid a
	// new chunk took over (its vector was replaced by the new embedding)
	after := vec0Rows(t, r.db)
	st, err = store.OpenReadOnly(r.db)
	if err != nil {
		t.Fatal(err)
	}
	chunkIDs := map[int64]bool{}
	rows, _ := st.DB().Query(`SELECT id FROM chunks`)
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		chunkIDs[id] = true
	}
	rows.Close()
	var pending int
	st.DB().QueryRow(`SELECT count(*) FROM chunks WHERE embedded_at IS NULL OR embedded_at = 'failed'`).Scan(&pending)
	st.Close()
	if len(chunkIDs) == 0 || pending != 0 {
		r.fail("%d chunks archived, %d not embedded", len(chunkIDs), pending)
	}
	for id, v := range before {
		if chunkIDs[id] {
			continue
		}
		if after[id] != v {
			r.fail("vector %d of the earlier version changed or was lost", id)
			break
		}
	}
	for id := range chunkIDs {
		if _, ok := after[id]; !ok {
			r.fail("chunk %d has no vector", id)
			break
		}
	}
	t.Logf("vectors: %d before, %d after, %d chunks; kills %d", len(before), len(after), len(chunkIDs), r.kills.Load())
	r.report()
}
