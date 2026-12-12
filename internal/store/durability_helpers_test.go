package store

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"math/rand"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wamra/session-index/internal/keys"
)

// Shared parts of the durability tests (durability_*_test.go).
//
// What they check, in one sentence: a write the archive acknowledged (the
// commit returned) is on disk after a crash, and whatever a crash leaves is
// a database that opens, passes integrity_check and holds only whole
// transactions, in plaintext and encrypted mode.
//
// Settings:
//
//	SI_DURABILITY_SEED=N  replays a run (every failure prints its seed)
//	SI_DURABILITY_LONG=1  longer runs (more rounds and images)
//
// A normal `go test` runs a short window per test; -short skips the tests that
// start processes or take longer than a few seconds.

func durSeed(t *testing.T) int64 {
	t.Helper()
	seed := time.Now().UnixNano()
	if s := os.Getenv("SI_DURABILITY_SEED"); s != "" {
		if v, err := strconv.ParseInt(s, 10, 64); err == nil {
			seed = v
		}
	}
	t.Logf("seed %d (replay with SI_DURABILITY_SEED=%d)", seed, seed)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("FAILED: replay with SI_DURABILITY_SEED=%d go test ./internal/store -run '^%s$'", seed, t.Name())
		}
	})
	return seed
}

func durLong() bool { return os.Getenv("SI_DURABILITY_LONG") != "" }

// durScale returns short in a normal run and long with SI_DURABILITY_LONG.
func durScale(short, long int) int {
	if durLong() {
		return long
	}
	return short
}

// forEncryption runs fn as a "plain" and an "encrypted" subtest.
func forEncryption(t *testing.T, fn func(t *testing.T, enc bool)) {
	t.Run("plain", func(t *testing.T) { fn(t, false) })
	t.Run("encrypted", func(t *testing.T) { fn(t, true) })
}

// durSharedKeyDir is set while parallel scenarios run (durability_bdd_test.go):
// the environment is process-wide, so they share one key folder instead of
// each setting its own.
var durSharedKeyDir string

// durArchive returns the path of a new archive in a fresh folder. With enc
// a key file sits next to it and its key is cached in a per-test key folder,
// so the first open creates an encrypted archive.
func durArchive(t *testing.T, enc bool) string {
	t.Helper()
	dir := t.TempDir()
	if durSharedKeyDir == "" {
		t.Setenv("SESSION_INDEX_KEY_DIR", filepath.Join(dir, "keys"))
	}
	path := filepath.Join(dir, "archive.sqlite")
	if enc {
		id, key, err := keys.Create(keys.Path(path), []byte("correct horse"), cheapKDF)
		if err != nil {
			t.Fatal(err)
		}
		if err := keys.Store(id, key); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

// ---- the workload ----

const batchRecs = 3

// A batch is one transaction: batchRecs records with random bytes, a chunk
// for each (its text carries the SHA-256 of the record) and the chunk's
// chunk_fts row. line_no = seq*batchRecs + j + 1 identifies it.
type durWriter struct {
	db     *sql.DB
	id     string // letters and digits only (it is part of an FTS token)
	fileID int64
	rng    *rand.Rand
	seq    int
}

func newDurWriter(db *sql.DB, id string, seed int64) (*durWriter, error) {
	if _, err := db.Exec(`INSERT OR IGNORE INTO files(path, session_id, kind) VALUES (?, ?, 'dur')`, id, id); err != nil {
		return nil, err
	}
	w := &durWriter{db: db, id: id, rng: rand.New(rand.NewSource(seed))}
	if err := db.QueryRow(`SELECT id FROM files WHERE path = ?`, id).Scan(&w.fileID); err != nil {
		return nil, err
	}
	var max sql.NullInt64
	if err := db.QueryRow(`SELECT max(line_no) FROM records WHERE file_id = ?`, w.fileID).Scan(&max); err != nil {
		return nil, err
	}
	w.seq = int(max.Int64) / batchRecs
	return w, nil
}

func durTag(id string, seq, j int) string { return fmt.Sprintf("tag%sx%dx%d", id, seq, j) }

// commit writes the next batch in one transaction. The sequence number is
// used up even when the commit fails (a failed commit may still have reached
// the disk).
func (w *durWriter) commit() error {
	s := w.seq
	w.seq++
	tx, err := w.db.Begin()
	if err != nil {
		return err
	}
	for j := 0; j < batchRecs; j++ {
		raw := make([]byte, 200+w.rng.Intn(3000))
		w.rng.Read(raw)
		sum := sha256.Sum256(raw)
		line := s*batchRecs + j + 1
		res, err := tx.Exec(`INSERT INTO records(file_id, line_no, byte_off, byte_len, uuid, type, session_id, ts, raw) VALUES (?, ?, ?, ?, ?, 'dur', ?, ?, ?)`,
			w.fileID, line, line*10, len(raw), durTag(w.id, s, j), w.id, "2026-01-01T00:00:00Z", raw)
		if err != nil {
			tx.Rollback()
			return err
		}
		rid, _ := res.LastInsertId()
		text := fmt.Sprintf("durneedle %s %s", durTag(w.id, s, j), hex.EncodeToString(sum[:]))
		res, err = tx.Exec(`INSERT INTO chunks(record_id, session_id, kind, role, ts, seq, text) VALUES (?, ?, 'text', 'user', '2026-01-01T00:00:00Z', ?, ?)`, rid, w.id, j, text)
		if err != nil {
			tx.Rollback()
			return err
		}
		cid, _ := res.LastInsertId()
		if _, err := tx.Exec(`INSERT INTO chunk_fts(rowid, text) VALUES (?, ?)`, cid, text); err != nil {
			tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

// durAck lists, per writer id, the batch numbers whose commit returned.
type durAck map[string][]int

func (a durAck) total() int {
	n := 0
	for _, s := range a {
		n += len(s)
	}
	return n
}

type durCheckResult struct {
	Batches int // whole batches present
	Missing int // acknowledged batches that are not there
}

// checkArchive verifies an open, writable archive: PRAGMA integrity_check,
// the FTS5 integrity checks, every batch whole (records, chunks, and FTS
// rows), the content of every row (hash of the random bytes against the
// chunk text), and that every acknowledged batch is present. It returns all
// problems found (up to a limit) as one error.
func checkArchive(db *sql.DB, acked durAck) (durCheckResult, error) {
	var res durCheckResult
	var problems []string
	add := func(format string, a ...any) {
		if len(problems) < 25 {
			problems = append(problems, fmt.Sprintf(format, a...))
		}
	}
	ctx := context.Background()

	rows, err := db.QueryContext(ctx, `PRAGMA integrity_check`)
	if err != nil {
		add("integrity_check: %v", err)
	} else {
		var lines []string
		for rows.Next() {
			var l string
			if err := rows.Scan(&l); err != nil {
				add("integrity_check scan: %v", err)
			}
			lines = append(lines, l)
		}
		rows.Close()
		if len(lines) != 1 || lines[0] != "ok" {
			add("integrity_check: %s", strings.Join(lines, " | "))
		}
	}

	// chunk_fts is an external-content table: only rank=1 compares its index with the chunks
	if _, err := db.ExecContext(ctx, `INSERT INTO chunk_fts(chunk_fts, rank) VALUES ('integrity-check', 1)`); err != nil {
		add("chunk_fts integrity-check against the chunks: %v", err)
	}
	fts, err := FTSTables(ctx, db)
	if err != nil {
		add("list FTS tables: %v", err)
	}
	for _, tbl := range fts {
		if err := FTSCommand(ctx, db, tbl, "integrity-check"); err != nil {
			add("FTS integrity-check: %v", err)
		}
	}

	// every record and its chunk
	rows, err = db.QueryContext(ctx, `SELECT f.path, r.uuid, r.raw, r.line_no, c.id, c.text FROM records r JOIN files f ON f.id = r.file_id LEFT JOIN chunks c ON c.record_id = r.id WHERE r.type = 'dur'`)
	if err != nil {
		add("read records: %v", err)
		return res, fmt.Errorf("%s", strings.Join(problems, "\n"))
	}
	type key struct {
		w string
		s int
	}
	perBatch := map[key]int{}
	chunksOf := map[string]int{}
	present := map[string]map[int]bool{}
	for rows.Next() {
		var path, uuid, text sql.NullString
		var raw []byte
		var line int
		var cid sql.NullInt64
		if err := rows.Scan(&path, &uuid, &raw, &line, &cid, &text); err != nil {
			add("scan record: %v", err)
			break
		}
		s := (line - 1) / batchRecs
		j := (line - 1) % batchRecs
		if uuid.String != durTag(path.String, s, j) {
			add("record %s line %d has uuid %q", path.String, line, uuid.String)
		}
		if !cid.Valid {
			add("record %s line %d has no chunk", path.String, line)
			continue
		}
		chunksOf[uuid.String]++
		sum := sha256.Sum256(raw)
		if want := fmt.Sprintf("durneedle %s %s", uuid.String, hex.EncodeToString(sum[:])); text.String != want {
			add("record %s line %d: chunk text does not match the record bytes (len %d)", path.String, line, len(raw))
		}
		perBatch[key{path.String, s}]++
		if present[path.String] == nil {
			present[path.String] = map[int]bool{}
		}
	}
	if err := rows.Err(); err != nil {
		add("read records: %v", err)
	}
	rows.Close()
	for k, n := range perBatch {
		if n != batchRecs {
			add("batch %s/%d is partial: %d of %d records", k.w, k.s, n, batchRecs)
			continue
		}
		present[k.w][k.s] = true
		res.Batches++
	}
	for tag, n := range chunksOf {
		if n != 1 {
			add("record %s has %d chunks", tag, n)
		}
	}
	var orphans int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM chunks c WHERE NOT EXISTS (SELECT 1 FROM records r WHERE r.id = c.record_id)`).Scan(&orphans); err != nil {
		add("count orphan chunks: %v", err)
	} else if orphans != 0 {
		add("%d chunks without a record", orphans)
	}

	// acknowledged batches are all there
	var missing []string
	for w, seqs := range acked {
		for _, s := range seqs {
			if !present[w][s] {
				res.Missing++
				if len(missing) < 10 {
					missing = append(missing, fmt.Sprintf("%s/%d", w, s))
				}
			}
		}
	}
	if res.Missing > 0 {
		sort.Strings(missing)
		add("%d acknowledged batches are missing, for example %s", res.Missing, strings.Join(missing, " "))
	}

	// the FTS index finds acknowledged rows (a sample: the newest of each writer and some others)
	sample := 0
	for w, seqs := range acked {
		for i, s := range seqs {
			if i != len(seqs)-1 && i%37 != 0 {
				continue
			}
			sample++
			if !present[w][s] {
				continue
			}
			var n int
			q := `"` + durTag(w, s, 1) + `"`
			if err := db.QueryRowContext(ctx, `SELECT count(*) FROM chunk_fts WHERE chunk_fts MATCH ?`, q).Scan(&n); err != nil {
				add("FTS query %s: %v", q, err)
			} else if n != 1 {
				add("FTS finds %d rows for %s, want 1", n, q)
			}
			if sample > 300 {
				break
			}
		}
	}
	if len(problems) > 0 {
		return res, fmt.Errorf("%s", strings.Join(problems, "\n"))
	}
	return res, nil
}

// ---- a recorded connection ----

// openRecorded opens the archive at path the way OpenWith does (same query,
// same pragmas, same migration) but through the recording VFS ctl. The one
// connection is pinned, so a pragma set on it holds. TestRecordedOpenMatchesProduction
// guards against the pragmas drifting from OpenWith.
func openRecorded(path string, ctl *ioCtl, journal string, enc bool) (*sql.DB, error) {
	registerDurVFS()
	durCtls.Store(filepath.Base(path), ctl)
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(30000)")
	q.Add("_pragma", "journal_mode("+journal+")")
	q.Add("_pragma", "synchronous(FULL)")
	if enc {
		key, _, err := keys.ForArchive(path)
		if err != nil {
			return nil, err
		}
		q.Set("vfs", durAdiVFS)
		q.Set("hexkey", hex.EncodeToString(key))
	} else {
		q.Set("vfs", durOSVFS)
	}
	db, err := openDB(path, q)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := MigrateWith(db, Opts{}); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// ---- helper processes ----

// The tests start real OS processes by running this test binary again with
// SI_DUR_ROLE set (see TestDurWorker); a process is stopped with
// Process.Kill (SIGKILL on Unix, TerminateProcess on Windows).

type durProc struct {
	cmd    *exec.Cmd
	log    string
	killed bool
	done   bool
}

type durProcs struct {
	t    *testing.T
	dir  string
	mu   sync.Mutex
	seq  int
	live map[*durProc]bool
}

func newDurProcs(t *testing.T) *durProcs {
	ps := &durProcs{t: t, dir: t.TempDir(), live: map[*durProc]bool{}}
	t.Cleanup(func() {
		ps.mu.Lock()
		defer ps.mu.Unlock()
		for p := range ps.live {
			p.cmd.Process.Kill()
			p.cmd.Wait()
		}
	})
	return ps
}

func (ps *durProcs) start(role string, env ...string) *durProc {
	ps.t.Helper()
	ps.mu.Lock()
	ps.seq++
	n := ps.seq
	ps.mu.Unlock()
	logPath := filepath.Join(ps.dir, fmt.Sprintf("%04d-%s.log", n, role))
	lf, err := os.Create(logPath)
	if err != nil {
		ps.t.Fatal(err)
	}
	defer lf.Close()
	cmd := exec.Command(os.Args[0], "-test.run=^TestDurWorker$", "-test.count=1", "-test.timeout=0")
	cmd.Env = append(os.Environ(), append([]string{"SI_DUR_ROLE=" + role}, env...)...)
	cmd.Stdout, cmd.Stderr = lf, lf
	if err := cmd.Start(); err != nil {
		ps.t.Fatal(err)
	}
	p := &durProc{cmd: cmd, log: logPath}
	ps.mu.Lock()
	ps.live[p] = true
	ps.mu.Unlock()
	return p
}

// kill stops p abruptly and waits for it.
func (ps *durProcs) kill(p *durProc) {
	if p.done {
		return
	}
	if p.cmd.Process.Kill() == nil {
		p.killed = true
	}
	ps.wait(p)
}

// wait returns the exit code (-1 when killed) and the output.
func (ps *durProcs) wait(p *durProc) (int, string) {
	if !p.done {
		p.cmd.Wait()
		p.done = true
		ps.mu.Lock()
		delete(ps.live, p)
		ps.mu.Unlock()
	}
	b, _ := os.ReadFile(p.log)
	code := p.cmd.ProcessState.ExitCode()
	if p.killed {
		code = -1
	}
	return code, string(b)
}

func sleepMs(ms int) { time.Sleep(time.Duration(ms) * time.Millisecond) }

// readLedgers reads ledger files: one "writer seq" line per acknowledged
// batch, appended by the writer only after its commit returned. A last line
// without a newline (the process died inside the write) is ignored.
func readLedgers(paths ...string) durAck {
	a := durAck{}
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		data, _ := readAllLines(f)
		f.Close()
		for _, l := range data {
			var w string
			var s int
			if n, _ := fmt.Sscanf(l, "%s %d", &w, &s); n == 2 {
				a[w] = append(a[w], s)
			}
		}
	}
	return a
}

func readAllLines(f *os.File) ([]string, error) {
	var out []string
	r := bufio.NewReader(f)
	for {
		l, err := r.ReadString('\n')
		if err != nil {
			return out, err // an unterminated last line is dropped
		}
		out = append(out, strings.TrimSuffix(l, "\n"))
	}
}

// ledgerPaths lists the *.ledger files of dir.
func ledgerPaths(dir string) []string {
	m, _ := filepath.Glob(filepath.Join(dir, "*.ledger"))
	return m
}

// TestDurWorker is the body of the helper processes; a normal test run skips it.
func TestDurWorker(t *testing.T) {
	role := os.Getenv("SI_DUR_ROLE")
	if role == "" {
		t.Skip("helper process of the durability tests")
	}
	os.Exit(durWorkerMain(role))
}

func durEnvInt(name string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return v
	}
	return def
}

func isCorruptMsg(m string) bool {
	m = strings.ToLower(m)
	for _, s := range []string{"malformed", "not a database", "corrupt", "disk i/o error", "protocol"} {
		if strings.Contains(m, s) {
			return true
		}
	}
	return false
}

// Exit codes of a worker: 0 fine, 1 could not start, 2 saw damage, 3 the check failed.
func durWorkerMain(role string) int {
	path := os.Getenv("SI_DUR_PATH")
	deadline := time.Now().Add(time.Duration(durEnvInt("SI_DUR_MAXSECS", 60)) * time.Second)
	seed, _ := strconv.ParseInt(os.Getenv("SI_DUR_SEED"), 10, 64)
	switch role {
	case "writer":
		st, err := Open(path)
		if err != nil {
			fmt.Println("open:", err)
			return 1
		}
		st.DB().SetMaxOpenConns(1)
		if os.Getenv("SI_DUR_NOAUTOCKPT") != "" {
			if _, err := st.DB().Exec(`PRAGMA wal_autocheckpoint=0`); err != nil {
				fmt.Println("autocheckpoint:", err)
				return 1
			}
		}
		w, err := newDurWriter(st.DB(), os.Getenv("SI_DUR_ID"), seed)
		if err != nil {
			fmt.Println("writer:", err)
			return 1
		}
		led, err := os.OpenFile(os.Getenv("SI_DUR_LEDGER"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			fmt.Println("ledger:", err)
			return 1
		}
		count, n, errs := durEnvInt("SI_DUR_COUNT", 0), 0, 0
		for time.Now().Before(deadline) && (count == 0 || n < count) {
			s := w.seq
			if err := w.commit(); err != nil {
				errs++
				fmt.Println("commit error:", err)
				if isCorruptMsg(err.Error()) {
					return 2
				}
				continue
			}
			// acknowledged: only now is it written to the ledger
			if _, err := fmt.Fprintf(led, "%s %d\n", w.id, s); err != nil {
				fmt.Println("ledger write:", err)
				return 1
			}
			n++
			if p := durEnvInt("SI_DUR_PAUSEMS", 0); p > 0 {
				time.Sleep(time.Duration(p) * time.Millisecond)
			}
		}
		fmt.Printf("RESULT writes=%d errors=%d\n", n, errs)
		if done := os.Getenv("SI_DUR_DONE"); done != "" {
			os.WriteFile(done, []byte("done"), 0o600)
		}
		if os.Getenv("SI_DUR_HOLD") != "" {
			// stay open with an unclean state until the parent kills us
			for time.Now().Before(deadline) {
				time.Sleep(50 * time.Millisecond)
			}
		}
		st.Close()
		return 0
	case "checkpointer":
		st, err := Open(path)
		if err != nil {
			fmt.Println("open:", err)
			return 1
		}
		defer st.Close()
		rng := rand.New(rand.NewSource(seed))
		runs, busy := 0, 0
		for time.Now().Before(deadline) {
			if err := st.Checkpoint(); err != nil {
				busy++
				if isCorruptMsg(err.Error()) {
					fmt.Println("checkpoint:", err)
					return 2
				}
			}
			runs++
			time.Sleep(time.Duration(rng.Intn(4)) * time.Millisecond)
		}
		fmt.Printf("RESULT checkpoints=%d errors=%d\n", runs, busy)
		return 0
	case "reader":
		st, err := OpenReadOnly(path)
		if err != nil {
			fmt.Println("open:", err)
			return 1
		}
		defer st.Close()
		reads, bad := 0, 0
		for time.Now().Before(deadline) {
			rows, err := st.DB().Query(`SELECT r.raw, c.text FROM chunks c JOIN records r ON r.id = c.record_id WHERE r.type = 'dur' ORDER BY c.id DESC LIMIT 48`)
			if err != nil {
				fmt.Println("read:", err)
				if isCorruptMsg(err.Error()) {
					return 2
				}
				continue
			}
			for rows.Next() {
				var raw []byte
				var text string
				if err := rows.Scan(&raw, &text); err != nil {
					fmt.Println("scan:", err)
					bad++
					break
				}
				sum := sha256.Sum256(raw)
				if !strings.HasSuffix(text, hex.EncodeToString(sum[:])) {
					bad++
				}
			}
			if err := rows.Err(); err != nil {
				fmt.Println("rows:", err)
				if isCorruptMsg(err.Error()) {
					bad++
				}
			}
			rows.Close()
			reads++
		}
		fmt.Printf("RESULT reads=%d bad=%d\n", reads, bad)
		if bad > 0 {
			return 2
		}
		return 0
	case "open":
		st, err := Open(path)
		if err != nil {
			fmt.Println("open:", err)
			return 1
		}
		defer st.Close()
		var ledgers []string
		if l := os.Getenv("SI_DUR_LEDGERS"); l != "" {
			ledgers = strings.Split(l, string(os.PathListSeparator))
		}
		res, err := checkArchive(st.DB(), readLedgers(ledgers...))
		if err != nil {
			fmt.Println("check:", err)
			return 3
		}
		fmt.Printf("RESULT batches=%d\n", res.Batches)
		return 0
	}
	fmt.Println("unknown role", role)
	return 1
}
