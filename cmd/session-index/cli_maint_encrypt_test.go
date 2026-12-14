package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wamra/session-index/internal/keys"
	"github.com/wamra/session-index/internal/store"
)

// thenLacksFile fails if p exists.
func thenLacksFile(t *testing.T, p string) {
	t.Helper()
	if _, err := os.Lstat(p); err == nil {
		t.Fatalf("%s exists", p)
	}
}

func TestKeyCommandsRejectUnknownFlags(t *testing.T) {
	for _, cmd := range []string{"encrypt", "decrypt", "unlock", "lock"} {
		t.Run(cmd, func(t *testing.T) {
			db := givenProtection(t, archiveAbsent, nil)
			r := whenRunWithInput(t, testPass+"\n", cmd, "--no-such-flag")
			thenExit(t, r, 2)
			thenStderrHas(t, r, "flag provided but not defined: -no-such-flag")
			thenNoArchive(t, db)
			thenLacksFile(t, keys.Path(db))
		})
	}
}

// --recover only repairs: it never asks for a passphrase and never converts.
func TestConvertRecover(t *testing.T) {
	seed := archiveCounts{1, 2, 2, 2}
	for _, cmd := range []string{"encrypt", "decrypt"} {
		t.Run(cmd+"/nothing interrupted", func(t *testing.T) {
			db := givenProtection(t, protPlain, nil)
			r := whenRunWithInput(t, "", cmd, "--recover")
			thenExit(t, r, 0)
			if r.out != "" || r.err != "" {
				t.Fatalf("output %q %q, want none", r.out, r.err)
			}
			thenProtection(t, db, protection{store.FilePlain, false, false})
		})
		t.Run(cmd+"/stopped while copying", func(t *testing.T) {
			db := givenProtection(t, protPlain, nil)
			// An empty marker and a half-built copy: the run stopped before the swap.
			for _, p := range []string{store.MarkerPath(db), db + ".converting"} {
				if err := os.WriteFile(p, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			r := whenRunWithInput(t, "", cmd, "--recover")
			thenExit(t, r, 0)
			thenStdoutHas(t, r, "repaired an interrupted run: "+db+" is as it was before it")
			thenLacksFile(t, store.MarkerPath(db))
			thenLacksFile(t, db+".converting")
			thenProtection(t, db, protection{store.FilePlain, false, false})
			thenArchiveCounts(t, db, seed)
		})
		t.Run(cmd+"/stopped after the old file was moved away", func(t *testing.T) {
			db := givenProtection(t, protPlain, nil)
			backup := filepath.Base(db) + ".plaintext-20260101T000000"
			if err := os.Rename(db, filepath.Join(filepath.Dir(db), backup)); err != nil {
				t.Fatal(err)
			}
			marker, _ := json.Marshal(map[string]any{"pid": 1, "started": "2026-01-01T00:00:00Z", "backup": backup})
			if err := os.WriteFile(store.MarkerPath(db), marker, 0o600); err != nil {
				t.Fatal(err)
			}
			r := whenRunWithInput(t, "", cmd, "--recover")
			thenExit(t, r, 0)
			thenStdoutHas(t, r, "repaired an interrupted run")
			thenLacksFile(t, store.MarkerPath(db))
			thenLacksFile(t, filepath.Join(filepath.Dir(db), backup))
			thenArchiveCounts(t, db, seed)
		})
		t.Run(cmd+"/no copy to put back", func(t *testing.T) {
			db := givenProtection(t, protPlain, nil)
			if err := os.Rename(db, db+".elsewhere"); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(store.MarkerPath(db), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			// Without --recover too: an interrupted run is handled before anything else.
			for _, args := range [][]string{{cmd, "--recover"}, {cmd}} {
				r := whenRunWithInput(t, testPass+"\n", args...)
				thenExit(t, r, 1)
				thenStderrHas(t, r, cmd+": interrupted run left no archive at "+db, "names no usable copy")
			}
			thenLacksFile(t, db)
			thenLacksFile(t, keys.Path(db))
		})
	}
}

// A file that is not a SQLite database and has no key file is never taken
// for an encrypted archive that could be opened.
func TestKeyCommandsOnUnknownFile(t *testing.T) {
	junk := bytes.Repeat([]byte{0xAB}, 4096)
	for _, c := range []struct {
		cmd            string
		code           int
		stdout, stderr string
	}{
		{"encrypt", 1, "", "is not a plaintext SQLite database and has no key file"},
		{"decrypt", 1, "", "decrypt: no key file"},
		{"unlock", 0, "nothing to unlock: no archive.key next to", ""},
		{"lock", 0, "nothing to lock", ""},
		{"doctor", 1, "is not a plaintext database and", ""},
	} {
		t.Run(c.cmd, func(t *testing.T) {
			db := givenProtection(t, archiveAbsent, nil)
			if err := os.MkdirAll(filepath.Dir(db), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(db, junk, 0o600); err != nil {
				t.Fatal(err)
			}
			r := whenRunWithInput(t, testPass+"\n", c.cmd)
			thenExit(t, r, c.code)
			if c.stdout != "" {
				thenStdoutHas(t, r, c.stdout)
			}
			if c.stderr != "" {
				thenStderrHas(t, r, c.stderr)
			}
			if got := fileBytes(t, db); !bytes.Equal(got, junk) {
				t.Fatal("the file was changed")
			}
			thenLacksFile(t, keys.Path(db))
		})
	}
}

func TestEncryptWithKeyFileButNoArchive(t *testing.T) {
	db := givenProtection(t, archiveAbsent, nil)
	thenExit(t, whenRunWithInput(t, testPass+"\n", "encrypt"), 0)
	// The second run has nothing to do and reads no passphrase.
	r := whenRunWithInput(t, "", "encrypt")
	thenExit(t, r, 0)
	thenStdoutHas(t, r, "no archive at "+db+" yet; its key file exists (key ", "so it will be created encrypted")
	thenProtection(t, db, protection{store.FileAbsent, true, true})
}

// An unreadable key file stops every key command; nothing guesses.
func TestKeyCommandsWithUnreadableKeyFile(t *testing.T) {
	for _, c := range []struct {
		cmd, stdout, stderr string
		code                int
	}{
		{"encrypt", "", "encrypt: ", 1},
		{"unlock", "", "unlock: ", 1},
		{"lock", "", "lock: ", 1},
		{"doctor", "encryption: cannot tell: ", "", 0},
	} {
		t.Run(c.cmd, func(t *testing.T) {
			db := givenProtection(t, protPlain, nil)
			givenHealthyInstall(t)
			if err := os.WriteFile(keys.Path(db), []byte("{not a key file"), 0o600); err != nil {
				t.Fatal(err)
			}
			r := whenRunWithInput(t, testPass+"\n", c.cmd)
			if c.cmd != "doctor" { // doctor's exit code is about the archive, which is fine
				thenExit(t, r, c.code)
			}
			if c.stdout != "" {
				thenStdoutHas(t, r, c.stdout)
			}
			if c.stderr != "" {
				thenStderrHas(t, r, c.stderr)
			}
			if fileState(t, db) != store.FilePlain {
				t.Fatal("the archive was converted with an unreadable key file")
			}
			if b := fileBytes(t, keys.Path(db)); string(b) != "{not a key file" {
				t.Fatal("the key file was rewritten")
			}
		})
	}
}

// After decrypt the key file stays: doctor says so, encrypt asks for its
// passphrase, and a marker left by a run is reported and blocks the archive.
func TestPlainArchiveWithKeyFile(t *testing.T) {
	tmpl := givenEncryptedTemplate(t)
	db := givenProtection(t, protUnlocked, tmpl)
	givenHealthyInstall(t)
	thenExit(t, whenRun(t, "decrypt"), 0)

	r := whenRun(t, "doctor")
	thenExit(t, r, 0)
	thenStdoutHas(t, r, "encryption: off (plaintext archive; a key file exists (key ", "`session-index encrypt` uses it")
	r = whenRun(t, "stats")
	thenExit(t, r, 0)
	thenStdoutHas(t, r, "a key file exists (key ")

	r = whenRunWithInput(t, "", "encrypt")
	thenExit(t, r, 1)
	thenStderrHas(t, r, "encrypt: no passphrase given")
	thenProtection(t, db, protection{store.FilePlain, true, true})

	// A marker held by a live run: commands refuse the archive, doctor warns.
	if err := os.WriteFile(store.MarkerPath(db), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r = whenRun(t, "doctor")
	thenExit(t, r, 1)
	thenStdoutHas(t, r, "WARNING: "+store.MarkerPath(db)+" exists: an encrypt or decrypt run is active or was interrupted")
	thenStderrHas(t, r, "open archive: ")
}

// What is cached under a key's id on this machine is not a key.
func TestKeyCommandsWithBrokenCachedKey(t *testing.T) {
	tmpl := givenEncryptedTemplate(t)
	setup := func(t *testing.T) (db, cached string) {
		db = givenProtection(t, protLocked, tmpl)
		id, err := keys.ID(keys.Path(db))
		if err != nil {
			t.Fatal(err)
		}
		dir, err := keys.Dir()
		if err != nil {
			t.Fatal(err)
		}
		return db, filepath.Join(dir, id+".key")
	}
	t.Run("unlock reports a malformed cached key", func(t *testing.T) {
		_, cached := setup(t)
		if err := os.MkdirAll(filepath.Dir(cached), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cached, []byte("not hex\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		r := whenRunWithInput(t, testPass+"\n", "unlock")
		thenExit(t, r, 1)
		thenStderrHas(t, r, "unlock: default: cached key ", "is malformed")
		thenStdoutLacks(t, r, "unlocked")
	})
	t.Run("lock reports a cached key it cannot remove", func(t *testing.T) {
		_, cached := setup(t)
		// A folder that is not empty cannot be removed like a key file.
		if err := os.MkdirAll(filepath.Join(cached, "inner"), 0o700); err != nil {
			t.Fatal(err)
		}
		r := whenRun(t, "lock")
		thenExit(t, r, 1)
		thenStderrHas(t, r, "lock: default: ")
		thenStdoutLacks(t, r, "locked")
	})
	t.Run("decrypt with a cached key that is not the archive's", func(t *testing.T) {
		db, _ := setup(t)
		id, _ := keys.ID(keys.Path(db))
		if err := keys.Store(id, bytes.Repeat([]byte{7}, keys.Size)); err != nil {
			t.Fatal(err)
		}
		r := whenRunWithInput(t, testPass+"\n", "decrypt")
		thenExit(t, r, 1)
		thenStderrHas(t, r, "decrypt: ", "The archive is unchanged (encrypted).")
		if fileState(t, db) != store.FileOpaque {
			t.Fatal("the archive changed")
		}
		thenLacksFile(t, store.MarkerPath(db))
	})
}

// unlock and lock cover the own archive, the peers and the own replica, each
// key file once.
func TestKeyCommandsCoverTheReplica(t *testing.T) {
	tmpl := givenEncryptedTemplate(t)
	t.Run("a replica folder with its own key", func(t *testing.T) {
		givenProtection(t, protLocked, tmpl)
		pub := filepath.Join(t.TempDir(), "replica")
		givenConfig(t, `{"paths": {"publish": "`+filepath.ToSlash(pub)+`"}}`)
		thenExit(t, whenRunWithInput(t, testPass+"\n", "publish", "init"), 0)

		r := whenRun(t, "lock")
		thenExit(t, r, 0)
		thenStdoutHas(t, r, "default: was already locked", "default replica: locked (key ")

		r = whenRunWithInput(t, testPass+"\n", "unlock")
		thenExit(t, r, 0)
		thenStdoutHas(t, r, "default: unlocked (key ", "default replica: unlocked (key ")
	})
	t.Run("a replica folder that is the archive's folder", func(t *testing.T) {
		db := givenProtection(t, protUnlocked, tmpl)
		givenConfig(t, `{"paths": {"publish": "`+filepath.ToSlash(filepath.Dir(db))+`"}}`)
		r := whenRun(t, "lock")
		thenExit(t, r, 0)
		if n := strings.Count(r.out, "\n"); n != 1 || !strings.Contains(r.out, "default: locked (key ") {
			t.Fatalf("lock printed %q, want one line for the one key file", r.out)
		}
	})
}
