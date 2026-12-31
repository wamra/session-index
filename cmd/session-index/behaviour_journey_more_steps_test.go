package main

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/cucumber/godog"
)

const sid2 = "44444444-4444-4444-4444-444444444444"

func secondPath() string { return filepath.Join(bw.root, "proj3", sid2+".jsonl") }

// badLine is the middle line of the second session, mentioning word.
func badLine(kind, word string) (string, error) {
	user := func(text string) string {
		return fmt.Sprintf(`{"type":"user","uuid":"d-2","sessionId":%q,"timestamp":"2026-03-06T00:00:02Z","message":{"role":"user","content":%s}}`, sid2, text)
	}
	switch kind {
	case "text that is not JSON":
		return "the " + word + " flew over and this is not JSON {", nil
	case "a JSON array":
		return `["` + word + `", 1, 2]`, nil
	case "a record of a type nobody knows":
		return fmt.Sprintf(`{"type":"telemetry","uuid":"d-2","sessionId":%q,"note":"%s sighting recorded by the client itself"}`, sid2, word), nil
	case "a user line with invalid UTF-8 bytes":
		return user(`"The ` + word + " stood in the shallows \xff\xfe of the river\""), nil
	case "a user line with a NUL character":
		return user(`"The ` + word + `\u0000stood in the shallows of the river"`), nil
	case "a user line ending in a carriage return":
		return user(`"The `+word+` stood in the shallows of the river"`) + "\r", nil
	}
	return "", fmt.Errorf("unknown kind of line %q", kind)
}

func damagedSteps(sc *godog.ScenarioContext) {
	sc.Step(`^a second session whose middle line is (.+) about "([^"]+)"$`, func(kind, word string) error {
		mid, err := badLine(kind, word)
		if err != nil {
			return err
		}
		first := fmt.Sprintf(`{"type":"user","uuid":"d-1","sessionId":%q,"timestamp":"2026-03-06T00:00:01Z","cwd":"/w3","message":{"role":"user","content":"Count the birds seen at the lake this morning please"}}`, sid2)
		last := fmt.Sprintf(`{"type":"assistant","uuid":"d-3","sessionId":%q,"timestamp":"2026-03-06T00:00:03Z","message":{"role":"assistant","content":[{"type":"text","text":"A kestrel was hovering above the reeds at the lake."}]}}`, sid2)
		if err := os.MkdirAll(filepath.Dir(secondPath()), 0o755); err != nil {
			return err
		}
		return os.WriteFile(secondPath(), []byte(first+"\n"+mid+"\n"+last+"\n"), 0o644)
	})
	sc.Step(`^the second session restores byte for byte$`, func() error {
		want, err := os.ReadFile(secondPath())
		if err != nil {
			return err
		}
		dir, err := os.MkdirTemp("", "bddrestore")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		if r := bw.run("restore", sid2, "--to", dir); r.code != 0 {
			return fmt.Errorf("restore exited %d: %s", r.code, r.err)
		}
		got, err := os.ReadFile(filepath.Join(dir, "proj3", sid2+".jsonl"))
		if err != nil {
			return err
		}
		if !bytes.Equal(got, want) {
			return fmt.Errorf("the restored transcript differs: %q, want %q", got, want)
		}
		return nil
	})
	sc.Step(`^the archive holds (\d+) live lines? of the second session$`, func(want int) error {
		n, err := bw.count(`SELECT count(*) FROM records r JOIN files f ON f.id=r.file_id WHERE f.path LIKE ? AND r.superseded=0`, "%"+sid2+".jsonl")
		if err == nil && n != want {
			err = fmt.Errorf("%d live lines, want %d", n, want)
		}
		return err
	})

	// --- the hook's input ---
	sc.Step(`^the hook is given (.+)$`, func(what string) error {
		var in string
		switch what {
		case "a JSON object without a transcript path":
			in = fmt.Sprintf(`{"session_id":%q,"hook_event_name":"Stop"}`, tsid)
		case "a transcript path that is a folder":
			in = fmt.Sprintf(`{"session_id":%q,"transcript_path":%q,"hook_event_name":"Stop"}`, tsid, filepath.Join(bw.root, "proj"))
		case "a transcript path of an empty file":
			p := filepath.Join(bw.root, "proj", "55555555-0000-0000-0000-000000000000.jsonl")
			if err := os.WriteFile(p, nil, 0o644); err != nil {
				return err
			}
			in = fmt.Sprintf(`{"session_id":"55555555-0000-0000-0000-000000000000","transcript_path":%q,"hook_event_name":"Stop"}`, p)
		case "a JSON array instead of an object":
			in = fmt.Sprintf(`[{"session_id":%q,"transcript_path":%q}]`, tsid, transcriptPath())
		default:
			return fmt.Errorf("unknown hook input %q", what)
		}
		stdin = strings.NewReader(in)
		bw.run("ingest", "--stdin-hook")
		return nil
	})
	sc.Step(`^standard error is empty$`, func() error {
		if bw.last.err != "" {
			return fmt.Errorf("standard error is %q", bw.last.err)
		}
		return nil
	})
	sc.Step(`^standard output is empty$`, func() error {
		if bw.last.out != "" {
			return fmt.Errorf("standard output is %q", bw.last.out)
		}
		return nil
	})

	// --- the archive file ---
	var kept []byte
	keep := func(b []byte) error {
		kept = b
		if err := os.MkdirAll(filepath.Dir(dbPath()), 0o755); err != nil {
			return err
		}
		return os.WriteFile(dbPath(), b, 0o644)
	}
	sc.Step(`^I note the bytes of the archive file$`, func() error {
		b, err := os.ReadFile(dbPath())
		kept = b
		return err
	})
	sc.Step(`^the archive file holds 8 KiB of random bytes$`, func() error {
		b := make([]byte, 8192)
		rand.Read(b)
		return keep(b)
	})
	sc.Step(`^the archive file holds a SQLite header and nothing else$`, func() error {
		return keep([]byte("SQLite format 3\x00"))
	})
	sc.Step(`^the archive file holds nothing$`, func() error { return keep(nil) })
	sc.Step(`^the archive file is byte for byte as it was$`, func() error {
		b, err := os.ReadFile(dbPath())
		if err != nil {
			return err
		}
		if !bytes.Equal(b, kept) {
			return fmt.Errorf("the archive file changed: %d bytes, it had %d", len(b), len(kept))
		}
		for _, side := range []string{"-wal", "-shm", "-journal"} {
			if fi, err := os.Stat(dbPath() + side); err == nil && fi.Size() > 0 {
				return fmt.Errorf("a %s file of %d bytes appeared beside it", side, fi.Size())
			}
		}
		return nil
	})
	sc.Step(`^the archive file is cut to half its size$`, func() error {
		b, err := os.ReadFile(dbPath())
		if err != nil {
			return err
		}
		return os.WriteFile(dbPath(), b[:len(b)/2], 0o644)
	})

	// --- files that cannot be read or written ---
	sc.Step(`^the transcript of the session cannot be read$`, func() error {
		if err := notWindowsOrRoot(); err != nil {
			return err
		}
		p := transcriptPath()
		bw.release = append(bw.release, func() { os.Chmod(p, 0o644) })
		return os.Chmod(p, 0)
	})
	sc.Step(`^the transcript of the session can be read again$`, func() error { return os.Chmod(transcriptPath(), 0o644) })
	sc.Step(`^its wait to be tried again is over$`, func() error {
		return bw.exec(`UPDATE files SET next_retry_at=? WHERE path=?`, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), transcriptPath())
	})
	sc.Step(`^the transcript of the session is (not )?waiting to be tried again$`, func(not string) error {
		n, err := bw.count(`SELECT count(*) FROM files WHERE path=? AND next_retry_at IS NOT NULL`, transcriptPath())
		if err != nil {
			return err
		}
		if (n == 1) == (not != "") {
			return fmt.Errorf("the transcript has %d files rows with a retry time, want it %swaiting", n, not)
		}
		return nil
	})
	sc.Step(`^the archive's folder can be written again$`, func() error { return os.Chmod(filepath.Dir(dbPath()), 0o755) })
	sc.Step(`^the archive's folder cannot be written$`, func() error {
		if err := notWindowsOrRoot(); err != nil {
			return err
		}
		dir := filepath.Dir(dbPath())
		bw.release = append(bw.release, func() { os.Chmod(dir, 0o755) })
		return os.Chmod(dir, 0o555)
	})
}

// notWindowsOrRoot skips a step that relies on file permissions: Windows does
// not keep the owner out by mode bits, and root reads and writes anything.
func notWindowsOrRoot() error {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		fmt.Fprintln(os.Stderr, "SKIP: file permissions do not keep this process out")
		return godog.ErrSkip
	}
	return nil
}
