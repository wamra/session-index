package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/wamra/session-index/internal/keys"
	"github.com/wamra/session-index/internal/matrixtest"
	"github.com/wamra/session-index/internal/store"
)

// Archive states of givenProtection, on top of archiveAbsent.
const (
	protPlain    = "plain"              // a populated plaintext archive, no key file
	protLocked   = "encrypted-locked"   // encrypted; the key is not on this machine
	protUnlocked = "encrypted-unlocked" // encrypted; the key is cached on this machine
)

// Passphrase levels: what the command reads from standard input.
var passInputs = map[string]string{
	"right":     testPass + "\n",
	"wrong":     "not the passphrase\n",
	"too-short": "short\n",
	"missing":   "",
}

// encryptedTemplate is a folder holding an encrypted archive of the seedRoot
// session and its key file, made once with the encrypt command. Converting
// takes about a second, so tests that need many encrypted archives copy it.
type encryptedTemplate struct{ dir, name string }

func givenEncryptedTemplate(t *testing.T) *encryptedTemplate {
	t.Helper()
	_, db := encEnv(t)
	thenExit(t, whenRun(t, "sweep"), 0)
	thenExit(t, whenRunWithInput(t, testPass+"\n", "encrypt"), 0)
	thenExit(t, whenRun(t, "lock"), 0)
	return &encryptedTemplate{filepath.Dir(db), filepath.Base(db)}
}

// copyTo places the template's archive and key file at db.
func (e *encryptedTemplate) copyTo(t *testing.T, db string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(db), 0o700); err != nil {
		t.Fatal(err)
	}
	for from, to := range map[string]string{e.name: db, e.name + "-wal": db + "-wal", keys.FileName: keys.Path(db)} {
		b, err := os.ReadFile(filepath.Join(e.dir, from))
		if os.IsNotExist(err) && from != e.name && from != keys.FileName {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(to, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// givenProtection isolates the environment (encEnv) and brings the archive to
// one of the protection states. The encrypted states come from tmpl when one
// is given, else from running encrypt. It returns the archive path.
func givenProtection(t *testing.T, state string, tmpl *encryptedTemplate) (db string) {
	t.Helper()
	_, db = encEnv(t)
	switch state {
	case archiveAbsent:
		return db
	case protPlain:
		thenExit(t, whenRun(t, "sweep"), 0)
		return db
	}
	if tmpl == nil {
		thenExit(t, whenRun(t, "sweep"), 0)
		thenExit(t, whenRunWithInput(t, testPass+"\n", "encrypt"), 0)
		if state == protLocked {
			thenExit(t, whenRun(t, "lock"), 0)
		}
		return db
	}
	tmpl.copyTo(t, db)
	if state == protUnlocked {
		thenExit(t, whenRunWithInput(t, testPass+"\n", "unlock"), 0)
	}
	return db
}

// protection is what can be observed of an archive's protection.
type protection struct {
	file     store.FileState
	keyFile  bool // archive.key exists next to the archive
	unlocked bool // the key of that file is cached on this machine
}

func thenProtection(t *testing.T, db string, want protection) {
	t.Helper()
	got := protection{file: fileState(t, db)}
	if id, err := keys.ID(keys.Path(db)); err == nil {
		got.keyFile = true
		_, lerr := keys.Load(id)
		got.unlocked = lerr == nil
	}
	if got != want {
		t.Fatalf("archive protection %+v, want %+v", got, want)
	}
}

// encryptOutcome is the expected result of one combination.
type encryptOutcome struct {
	code           int
	after          protection
	stdout, stderr string // a text the stream must hold ("" = not checked)
}

// encryptOracle states, from the command descriptions (README "encrypted at
// rest", the doc comments of the keys package and the messages each command
// documents), what a key command does in each state.
func encryptOracle(c matrixtest.Combo) encryptOutcome {
	before := map[string]protection{
		archiveAbsent: {store.FileAbsent, false, false},
		protPlain:     {store.FilePlain, false, false},
		protLocked:    {store.FileOpaque, true, false},
		protUnlocked:  {store.FileOpaque, true, true},
	}[c.Get("archive")]
	same := func(code int, stdout, stderr string) encryptOutcome {
		return encryptOutcome{code, before, stdout, stderr}
	}
	arch, pass := c.Get("archive"), c.Get("passphrase")
	switch c.Get("command") {
	case "encrypt":
		switch arch {
		case protLocked, protUnlocked:
			// Nothing to convert, so the passphrase is never read.
			return same(0, "already encrypted", "")
		}
		// A new key: the passphrase must be given and long enough; nothing is
		// written before that is known.
		switch pass {
		case "missing":
			return same(1, "", "no passphrase given")
		case "too-short":
			return same(1, "", "at least 8 characters")
		}
		if arch == archiveAbsent {
			return encryptOutcome{0, protection{store.FileAbsent, true, true}, "will be created encrypted", ""}
		}
		return encryptOutcome{0, protection{store.FileOpaque, true, true}, "plaintext copy kept: ", ""}
	case "decrypt":
		switch arch {
		case archiveAbsent:
			return same(1, "", "no archive at")
		case protPlain:
			return same(0, "not encrypted", "")
		case protUnlocked:
			// The cached key opens it; the key file and the cached key stay.
			return encryptOutcome{0, protection{store.FilePlain, true, true}, "encrypted copy kept: ", ""}
		}
		switch pass {
		case "right":
			return encryptOutcome{0, protection{store.FilePlain, true, false}, "decrypted: ", ""}
		case "missing":
			return same(1, "", "no passphrase given")
		}
		return same(1, "", "wrong passphrase") // too short for a new key is simply wrong here
	case "unlock":
		switch arch {
		case archiveAbsent, protPlain:
			return same(0, "nothing to unlock", "")
		case protUnlocked:
			return same(0, "already unlocked", "")
		}
		switch pass {
		case "right":
			return encryptOutcome{0, protection{store.FileOpaque, true, true}, "default: unlocked (key ", ""}
		case "missing":
			return same(1, "", "no passphrase given")
		}
		return same(1, "wrong passphrase", "")
	case "lock":
		switch arch {
		case archiveAbsent, protPlain:
			return same(0, "nothing to lock", "")
		case protLocked:
			return same(0, "was already locked", "")
		}
		return encryptOutcome{0, protection{store.FileOpaque, true, false}, "locked (key ", ""}
	}
	panic("no oracle for " + c.String())
}

func TestEncryptionCommandMatrix(t *testing.T) {
	if testing.Short() {
		t.Skip("takes several seconds")
	}
	// Full: the outcome of a command depends on the archive state and the
	// passphrase together (a passphrase matters only in some states).
	m := matrixtest.Matrix{
		Name: "encryption commands",
		Dims: []matrixtest.Dim{
			{Name: "command", Levels: []string{"encrypt", "decrypt", "unlock", "lock"}},
			{Name: "archive", Levels: []string{archiveAbsent, protPlain, protLocked, protUnlocked}},
			{Name: "passphrase", Levels: []string{"right", "wrong", "too-short", "missing"}},
		},
		Strategy: matrixtest.Full,
		Exclude: []matrixtest.Exclusion{{
			Reason: "an absent or plaintext archive has no key file yet, so no passphrase can be the wrong one",
			Match: func(c matrixtest.Combo) bool {
				return c.Is("passphrase", "wrong") && (c.Is("archive", archiveAbsent) || c.Is("archive", protPlain))
			},
		}},
	}
	tmpl := givenEncryptedTemplate(t)
	matrixtest.Run(t, m, func(t *testing.T, c matrixtest.Combo) {
		db := givenProtection(t, c.Get("archive"), tmpl)
		want := encryptOracle(c)
		r := whenRunWithInput(t, passInputs[c.Get("passphrase")], c.Get("command"))
		thenExit(t, r, want.code)
		if want.stdout != "" {
			thenStdoutHas(t, r, want.stdout)
		}
		if want.stderr != "" {
			thenStderrHas(t, r, want.stderr)
		}
		thenProtection(t, db, want.after)
		thenStdoutLacks(t, r, testPass)
		// A conversion that ran leaves no marker and no half-written copy.
		for _, leftover := range []string{store.MarkerPath(db), db + ".converting"} {
			if _, err := os.Stat(leftover); err == nil {
				t.Fatalf("%s was left behind", leftover)
			}
		}
	})
}
