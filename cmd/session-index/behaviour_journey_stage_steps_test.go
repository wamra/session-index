package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/cucumber/godog"

	"github.com/wamra/session-index/internal/keys"
)

func stageSteps(sc *godog.ScenarioContext) {
	registerLockSteps(sc) // locked_archive.feature
	summarized := func(again bool) error {
		if err := sweepStep(true); err != nil {
			return err
		}
		if err := checkExit(bw.run("summarize"), 0); err != nil {
			return err
		}
		if again {
			return checkExit(bw.run("embed"), 0)
		}
		return nil
	}
	sc.Step(`^the archive is summarized$`, func() error { return summarized(false) })
	sc.Step(`^the archive is summarized and embedded again$`, func() error { return summarized(true) })
	sc.Step(`^the search finds (the session|nothing)$`, func(what string) error {
		var doc struct {
			Hits []struct {
				SessionID string `json:"session_id"`
			} `json:"hits"`
		}
		if err := json.Unmarshal([]byte(bw.last.out), &doc); err != nil {
			return fmt.Errorf("search printed no JSON (%v): %s %s", err, bw.last.out, bw.last.err)
		}
		found := false
		for _, h := range doc.Hits {
			found = found || h.SessionID == tsid
		}
		if found != (what == "the session") {
			return fmt.Errorf("the search found the session: %v, want %s: %s", found, what, bw.last.out)
		}
		return nil
	})

	// --- what status asks for ---
	sc.Step(`^three summaries the model refused$`, func() error {
		if err := sweepStep(true); err != nil {
			return err
		}
		bw.mu.Lock()
		bw.chatCode = 400
		bw.mu.Unlock()
		return checkExit(bw.run("summarize"), 0)
	})
	sc.Step(`^the model is retried and answers$`, func() error {
		bw.mu.Lock()
		bw.chatCode = 0
		bw.mu.Unlock()
		return checkExit(bw.run("summarize", "--retry-failed"), 0)
	})
	cheapKeys := func() {
		old := kdfParams
		kdfParams = keys.Params{Time: 1, MemoryKiB: 64, Threads: 1}
		bw.release = append(bw.release, func() { kdfParams = old })
	}
	encrypt := func() error {
		cheapKeys()
		stdin = strings.NewReader(testPass + "\n")
		return checkExit(bw.run("encrypt"), 0)
	}
	sc.Step(`^I encrypt the archive$`, encrypt)
	sc.Step(`^an encrypted archive whose key is locked$`, func() error {
		if err := sweepStep(false); err != nil {
			return err
		}
		if err := encrypt(); err != nil {
			return err
		}
		return checkExit(bw.run("lock"), 0)
	})
	sc.Step(`^I unlock the archive$`, func() error {
		stdin = strings.NewReader(testPass + "\n")
		return checkExit(bw.run("unlock"), 0)
	})
	sc.Step(`^an archive embedded with another embedding model$`, func() error {
		if err := sweepStep(true); err != nil {
			return err
		}
		bw.oll.set("nomic-embed-text:latest", true, true)
		return checkExit(bw.run("config", "set", "embed.model=nomic-embed-text:latest"), 0)
	})
	sc.Step(`^an archive whose last transcript came (two|four) days ago$`, func(days string) error {
		if err := sweepStep(false); err != nil {
			return err
		}
		ago := map[string]time.Duration{"two": 48 * time.Hour, "four": 96 * time.Hour}[days]
		return bw.exec(`UPDATE files SET last_seen=?`, time.Now().Add(-ago).UTC().Format(time.RFC3339))
	})
	sc.Step(`^a new transcript line is archived$`, func() error {
		if err := appendTo(transcriptPath(), wordLine(tsid, "pelican")+"\n"); err != nil {
			return err
		}
		return checkExit(bw.run("sweep"), 0)
	})
	sc.Step(`^the only attention item says "([^"]+)"$`, func(text string) error {
		ix, err := bw.statusIndex()
		if err != nil {
			return err
		}
		items, _ := ix["attention"].([]any)
		if len(items) != 1 || !strings.Contains(fmt.Sprint(items[0]), text) {
			return fmt.Errorf("attention items %v, want only %q", items, text)
		}
		return nil
	})
}

func upgradeSteps(sc *godog.ScenarioContext) {
	var applied string
	appliedAt := func() (string, error) {
		db, done, err := bw.readDB()
		if err != nil {
			return "", err
		}
		defer done()
		var s string
		err = db.QueryRow(`SELECT group_concat(id || '=' || applied_at, ',') FROM (SELECT id, applied_at FROM migrations ORDER BY id)`).Scan(&s)
		return s, err
	}
	sc.Step(`^I note when each upgrade was recorded$`, func() (err error) { applied, err = appliedAt(); return err })
	sc.Step(`^no upgrade was recorded again$`, func() error {
		now, err := appliedAt()
		if err == nil && now != applied {
			err = fmt.Errorf("the upgrades are recorded as %s, they were %s", now, applied)
		}
		return err
	})
	sc.Step(`^the archive records a migration from a newer version that is not breaking$`, func() error {
		return bw.exec(`INSERT INTO migrations(id,name,breaking,applied_at) VALUES(9003,'later, not breaking',0,'x')`)
	})
	sc.Step(`^the archive has forgotten every upgrade but the first$`, func() error {
		return bw.execAll(`DELETE FROM migrations WHERE id > 1`)
	})
	sc.Step(`^every upgrade is recorded once$`, func() error {
		db, done, err := bw.readDB()
		if err != nil {
			return err
		}
		defer done()
		var n, distinct, max int
		if err := db.QueryRow(`SELECT count(*), count(DISTINCT id), max(id) FROM migrations`).Scan(&n, &distinct, &max); err != nil {
			return err
		}
		if n != distinct || n != max || n < 2 {
			return fmt.Errorf("%d migration rows, %d distinct ids, highest %d: want each of 1..%d once", n, distinct, max, max)
		}
		return nil
	})
}

func registerLockSteps(sc *godog.ScenarioContext) {
	sc.Step(`^the archive is encrypted and its key is locked$`, func() error {
		cheapKeys := kdfParams
		kdfParams = keys.Params{Time: 1, MemoryKiB: 64, Threads: 1}
		bw.release = append(bw.release, func() { kdfParams = cheapKeys })
		stdin = strings.NewReader(testPass + "\n")
		if err := checkExit(bw.run("encrypt"), 0); err != nil {
			return err
		}
		return checkExit(bw.run("lock"), 0)
	})
}
