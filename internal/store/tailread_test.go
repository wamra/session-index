package store

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	mrand "math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wamra/session-index/internal/keys"
)

// TestTailRead: one writer and eight reader processes on the last 64 rows of an encrypted
// WAL archive opened through this package (synchronous=FULL). Readers re-hash
// every body they read; a torn read (ncruces/go-sqlite3 #445, Adiantum under
// WAL) shows up as a hash mismatch or a "malformed" error. It runs for 8 s in a
// normal test run (skipped with -short) and for TAILREAD_SECS seconds when set.
func TestTailRead(t *testing.T) {
	secs, _ := strconv.Atoi(os.Getenv("TAILREAD_SECS"))
	if secs == 0 {
		if testing.Short() {
			t.Skip("-short; set TAILREAD_SECS to run")
		}
		secs = 8
	}
	dir := t.TempDir()
	if d := os.Getenv("TAILREAD_DIR"); d != "" {
		dir = d
		os.MkdirAll(dir, 0o700)
	}
	t.Setenv("SESSION_INDEX_KEY_DIR", filepath.Join(dir, "keys"))
	path := filepath.Join(dir, "archive.sqlite")
	id, key, err := keys.Create(keys.Path(path), []byte("correct horse"), keys.Params{Time: 1, MemoryKiB: 64, Threads: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := keys.Store(id, key); err != nil {
		t.Fatal(err)
	}
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`CREATE TABLE tail(id INTEGER PRIMARY KEY, sha TEXT NOT NULL, body BLOB NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	var jm string
	st.DB().QueryRow(`PRAGMA journal_mode`).Scan(&jm)
	st.Close()
	if s, _ := Sniff(path); s != FileOpaque {
		t.Fatal("archive is not encrypted")
	}
	run := func(role string) *exec.Cmd {
		c := exec.Command(os.Args[0], "-test.run=^TestTailReadWorker$", "-test.count=1", "-test.timeout=0")
		c.Env = append(os.Environ(), "TAIL_ROLE="+role, "TAIL_PATH="+path, "TAIL_SECS="+strconv.Itoa(secs))
		return c
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	results := map[string]string{}
	failed := map[string]bool{}
	for _, role := range []string{"writer", "r1", "r2", "r3", "r4", "r5", "r6", "r7", "r8"} {
		wg.Add(1)
		go func(role string) {
			defer wg.Done()
			out, err := run(role).CombinedOutput()
			res := ""
			for _, l := range strings.Split(string(out), "\n") {
				if strings.HasPrefix(l, "RESULT ") {
					res = l
				}
			}
			mu.Lock()
			results[role] = fmt.Sprintf("exit=%v %s", err, res)
			if err != nil || res == "" {
				failed[role] = true
			}
			mu.Unlock()
		}(role)
	}
	wg.Wait()
	st, err = Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	var ic string
	var rows int
	st.DB().QueryRow(`PRAGMA integrity_check`).Scan(&ic)
	st.DB().QueryRow(`SELECT count(*) FROM tail`).Scan(&rows)
	bad := 0
	r, _ := st.DB().Query(`SELECT sha, body FROM tail`)
	for r.Next() {
		var sha string
		var b []byte
		r.Scan(&sha, &b)
		s := sha256.Sum256(b)
		if hex.EncodeToString(s[:]) != sha {
			bad++
		}
	}
	r.Close()
	st.Close()
	t.Logf("journal=%s secs=%d integrity=%s rows=%d bad_rows_at_verify=%d", jm, secs, ic, rows, bad)
	for _, role := range []string{"writer", "r1", "r2", "r3", "r4", "r5", "r6", "r7", "r8"} {
		t.Logf("%s: %s", role, results[role])
		if failed[role] {
			t.Errorf("%s failed: %s", role, results[role])
		}
	}
	if ic != "ok" || bad > 0 || rows == 0 {
		t.Errorf("after the run: integrity=%s rows=%d bad_rows=%d", ic, rows, bad)
	}
}

func TestTailReadWorker(t *testing.T) {
	role := os.Getenv("TAIL_ROLE")
	if role == "" {
		t.Skip()
	}
	path := os.Getenv("TAIL_PATH")
	secs, _ := strconv.Atoi(os.Getenv("TAIL_SECS"))
	deadline := time.Now().Add(time.Duration(secs) * time.Second)
	if role == "writer" {
		st, err := Open(path)
		if err != nil {
			fmt.Printf("RESULT open error %v\n", err)
			os.Exit(1)
		}
		n, errs := 0, map[string]int{}
		r := mrand.New(mrand.NewSource(time.Now().UnixNano()))
		for time.Now().Before(deadline) {
			b := make([]byte, 100+r.Intn(6000))
			rand.Read(b)
			s := sha256.Sum256(b)
			if _, err := st.DB().Exec(`INSERT INTO tail(sha, body) VALUES (?, ?)`, hex.EncodeToString(s[:]), b); err != nil {
				errs[err.Error()]++
				continue
			}
			n++
		}
		st.Close()
		fmt.Printf("RESULT writes=%d errors=%v\n", n, errs)
		for e := range errs {
			if isCorrupt(e) {
				os.Exit(2)
			}
		}
		if n == 0 {
			os.Exit(2)
		}
		return
	}
	st, err := OpenReadOnly(path)
	if err != nil {
		fmt.Printf("RESULT open error %v\n", err)
		os.Exit(1)
	}
	reads, rowsChecked, mism := 0, 0, 0
	errs := map[string]int{}
	corrupt := false
	for time.Now().Before(deadline) {
		rows, err := st.DB().Query(`SELECT sha, body FROM tail ORDER BY id DESC LIMIT 64`)
		if err != nil {
			errs[err.Error()]++
			if isCorrupt(err.Error()) {
				corrupt = true
			}
			continue
		}
		for rows.Next() {
			var sha string
			var b []byte
			if err := rows.Scan(&sha, &b); err != nil {
				errs[err.Error()]++
				corrupt = corrupt || isCorrupt(err.Error())
				break
			}
			s := sha256.Sum256(b)
			if hex.EncodeToString(s[:]) != sha {
				mism++
			}
			rowsChecked++
		}
		if err := rows.Err(); err != nil {
			errs[err.Error()]++
			if isCorrupt(err.Error()) {
				corrupt = true
			}
		}
		rows.Close()
		reads++
	}
	st.Close()
	fmt.Printf("RESULT reads=%d rows_checked=%d sha_mismatches=%d errors=%v\n", reads, rowsChecked, mism, errs)
	if corrupt || mism > 0 {
		os.Exit(2)
	}
}

func isCorrupt(msg string) bool {
	return strings.Contains(msg, "malformed") || strings.Contains(msg, "not a database")
}
