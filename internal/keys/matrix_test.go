package keys

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wamra/session-index/internal/matrixtest"
)

// Reusable steps: a key file made with a known passphrase, an edited copy of
// it, and a private key folder.

const stepPass = "correct horse battery"

// givenKeyFile creates a key file in a temp folder and returns its path, its
// id and the archive key.
func givenKeyFile(t *testing.T) (path, id string, key []byte) {
	t.Helper()
	path = filepath.Join(t.TempDir(), FileName)
	id, key, err := Create(path, []byte(stepPass), cheap)
	if err != nil {
		t.Fatal(err)
	}
	return path, id, key
}

// givenEditedKeyFile rewrites the key file with edit applied to its fields.
func givenEditedKeyFile(t *testing.T, path string, edit func(m map[string]any)) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	edit(m)
	if b, err = json.Marshal(m); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// givenKeyDir points the folder of unlocked keys at a temp folder.
func givenKeyDir(t *testing.T) string {
	t.Helper()
	d := filepath.Join(t.TempDir(), "keys")
	t.Setenv("SESSION_INDEX_KEY_DIR", d)
	return d
}

// flipHex changes the first digit of a hex string, keeping it valid hex.
func flipHex(s string) string {
	if s[0] == '0' {
		return "1" + s[1:]
	}
	return "0" + s[1:]
}

// keyFileEdits is one damaged or altered key file per level: the edit and
// the kind of failure it must cause.
//
//	"invalid":   the file is refused as read (ID and Unwrap name the reason)
//	"malformed": the header reads, the wrapped key cannot be decoded
//	"wrong":     everything decodes but the key does not open, which is
//	             indistinguishable from a wrong passphrase
var keyFileEdits = map[string]struct {
	edit   func(m map[string]any)
	kind   string
	reason string
}{
	"version":         {func(m map[string]any) { m["version"] = 2 }, "invalid", "unsupported key file version 2"},
	"id-not-hex":      {func(m map[string]any) { m["id"] = "../../etc/passwd" }, "invalid", "invalid key id"},
	"kdf":             {func(m map[string]any) { m["kdf"] = "pbkdf2" }, "invalid", "unsupported key file algorithms"},
	"cipher":          {func(m map[string]any) { m["cipher"] = "aes-gcm" }, "invalid", "unsupported key file algorithms"},
	"time-zero":       {func(m map[string]any) { m["time"] = 0 }, "invalid", "cost settings out of range"},
	"time-huge":       {func(m map[string]any) { m["time"] = 17 }, "invalid", "cost settings out of range"},
	"memory-tiny":     {func(m map[string]any) { m["memory_kib"] = 7 }, "invalid", "cost settings out of range"},
	"memory-huge":     {func(m map[string]any) { m["memory_kib"] = 1<<20 + 1 }, "invalid", "cost settings out of range"},
	"threads-zero":    {func(m map[string]any) { m["threads"] = 0 }, "invalid", "cost settings out of range"},
	"threads-huge":    {func(m map[string]any) { m["threads"] = 17 }, "invalid", "cost settings out of range"},
	"salt-not-hex":    {func(m map[string]any) { m["salt"] = "zz" }, "malformed", ""},
	"salt-short":      {func(m map[string]any) { m["salt"] = "00ff" }, "malformed", ""},
	"nonce-short":     {func(m map[string]any) { m["nonce"] = "00ff" }, "malformed", ""},
	"wrapped-not-hex": {func(m map[string]any) { m["wrapped_key"] = "not hex" }, "malformed", ""},
	"salt-altered":    {func(m map[string]any) { m["salt"] = flipHex(m["salt"].(string)) }, "wrong", ""},
	"nonce-altered":   {func(m map[string]any) { m["nonce"] = flipHex(m["nonce"].(string)) }, "wrong", ""},
	"wrapped-altered": {func(m map[string]any) { m["wrapped_key"] = flipHex(m["wrapped_key"].(string)) }, "wrong", ""},
	"wrapped-cut":     {func(m map[string]any) { m["wrapped_key"] = m["wrapped_key"].(string)[:20] }, "wrong", ""},
	"cost-altered":    {func(m map[string]any) { m["time"] = 2 }, "wrong", ""},
	"id-altered":      {func(m map[string]any) { m["id"] = flipHex(m["id"].(string)) }, "wrong", ""},
	"unedited":        {func(m map[string]any) {}, "ok", ""},
	"unknown-field":   {func(m map[string]any) { m["comment"] = "kept by a sync tool" }, "ok", ""},
}

// What reading the id and opening the key make of a key file that was
// damaged or altered in one field. Full factorial: every edit is tried with
// both operations and both passphrases, because which check fires first
// depends on all three.
var keyFileMatrix = matrixtest.Matrix{
	Name: "key file integrity",
	Dims: []matrixtest.Dim{
		{Name: "edit", Levels: []string{"unedited", "unknown-field", "version", "id-not-hex", "kdf", "cipher", "time-zero", "time-huge", "memory-tiny", "memory-huge",
			"threads-zero", "threads-huge", "salt-not-hex", "salt-short", "nonce-short", "wrapped-not-hex", "salt-altered", "nonce-altered", "wrapped-altered",
			"wrapped-cut", "cost-altered", "id-altered"}},
		{Name: "operation", Levels: []string{"read-id", "unwrap"}},
		{Name: "passphrase", Levels: []string{"right", "wrong"}},
	},
	Strategy: matrixtest.Full,
	Exclude: []matrixtest.Exclusion{
		{Reason: "reading the id takes no passphrase", Match: func(c matrixtest.Combo) bool { return c.Is("operation", "read-id") && c.Is("passphrase", "wrong") }},
	},
}

func TestKeyFileIntegrityMatrix(t *testing.T) {
	matrixtest.Run(t, keyFileMatrix, func(t *testing.T, c matrixtest.Combo) {
		path, id, key := givenKeyFile(t)
		e := keyFileEdits[c.Get("edit")]
		givenEditedKeyFile(t, path, e.edit)
		wantID := id
		if c.Is("edit", "id-altered") {
			wantID = flipHex(id)
		}

		if c.Is("operation", "read-id") {
			got, err := ID(path)
			if e.kind == "invalid" {
				if err == nil || !strings.Contains(err.Error(), e.reason) || !strings.Contains(err.Error(), path) {
					t.Errorf("ID: %q, %v; want an error naming the file and %q", got, err, e.reason)
				}
				return
			}
			// The id is not secret and is read without opening the key.
			if err != nil || got != wantID {
				t.Errorf("ID: %q, %v; want %q", got, err, wantID)
			}
			return
		}

		pass := stepPass
		if c.Is("passphrase", "wrong") {
			pass = "incorrect horse battery"
		}
		gotID, gotKey, err := Unwrap(path, []byte(pass))
		kind := e.kind
		if kind == "ok" && c.Is("passphrase", "wrong") {
			kind = "wrong"
		}
		switch kind {
		case "ok":
			if err != nil || gotID != id || !bytes.Equal(gotKey, key) {
				t.Errorf("Unwrap: id %q, %v", gotID, err)
			}
			return
		case "invalid":
			if err == nil || !strings.Contains(err.Error(), e.reason) || errors.Is(err, ErrWrongPassphrase) {
				t.Errorf("Unwrap: %v; want an error containing %q", err, e.reason)
			}
		case "malformed":
			if err == nil || !strings.Contains(err.Error(), "malformed") || errors.Is(err, ErrWrongPassphrase) {
				t.Errorf("Unwrap: %v; want a malformed-file error", err)
			}
		case "wrong":
			if !errors.Is(err, ErrWrongPassphrase) {
				t.Errorf("Unwrap: %v; want ErrWrongPassphrase", err)
			}
		}
		if gotID != "" || gotKey != nil {
			t.Errorf("a failed Unwrap returned id %q and a key of %d bytes", gotID, len(gotKey))
		}
	})
}

// Where the unlocked keys live: the environment variable, else the folder
// the config file names, else the default below the home folder.
// Full factorial: 2 x 2.
var keyDirMatrix = matrixtest.Matrix{
	Name: "key folder resolution",
	Dims: []matrixtest.Dim{
		{Name: "environment", Levels: []string{"unset", "set"}},
		{Name: "config", Levels: []string{"unset", "set"}},
	},
	Strategy: matrixtest.Full,
}

func TestKeyDirMatrix(t *testing.T) {
	matrixtest.Run(t, keyDirMatrix, func(t *testing.T, c matrixtest.Combo) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		envDir, cfgDir := filepath.Join(home, "from-env"), filepath.Join(home, "from-config")
		t.Setenv("SESSION_INDEX_KEY_DIR", "")
		if c.Is("environment", "set") {
			t.Setenv("SESSION_INDEX_KEY_DIR", envDir)
		}
		t.Cleanup(func() { SetDir("") })
		SetDir("")
		if c.Is("config", "set") {
			SetDir(cfgDir)
		}
		want := filepath.Join(home, ".config", "session-index", "keys")
		switch {
		case c.Is("environment", "set"):
			want = envDir
		case c.Is("config", "set"):
			want = cfgDir
		}
		got, err := Dir()
		if err != nil || got != want {
			t.Fatalf("Dir = %q, %v; want %q", got, err, want)
		}
		// A stored key lands in that folder and nowhere else, and is found again.
		const id = "0123456789abcdef"
		key := bytes.Repeat([]byte{7}, Size)
		if err := Store(id, key); err != nil {
			t.Fatal(err)
		}
		for _, d := range []string{envDir, cfgDir, filepath.Join(home, ".config", "session-index", "keys")} {
			_, err := os.Stat(filepath.Join(d, id+".key"))
			if (err == nil) != (d == want) {
				t.Errorf("key file in %s: %v (the folder in use is %s)", d, err, want)
			}
		}
		if got, err := Load(id); err != nil || !bytes.Equal(got, key) {
			t.Errorf("Load: %v", err)
		}
	})
}

func TestCreateRefusals(t *testing.T) {
	path, id, key := givenKeyFile(t)
	before, _ := os.ReadFile(path)
	// An existing key file is never replaced.
	if _, _, err := Create(path, []byte(stepPass), cheap); err == nil {
		t.Error("Create over an existing key file must fail")
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Error("the existing key file changed")
	}
	if gotID, got, err := Unwrap(path, []byte(stepPass)); err != nil || gotID != id || !bytes.Equal(got, key) {
		t.Errorf("the existing key no longer opens: %v", err)
	}
	// Cost settings out of range write nothing.
	fresh := filepath.Join(t.TempDir(), FileName)
	for _, p := range []Params{{Time: 0, MemoryKiB: 64, Threads: 1}, {Time: 1, MemoryKiB: 4, Threads: 1}, {Time: 1, MemoryKiB: 64, Threads: 0}} {
		if _, _, err := Create(fresh, []byte(stepPass), p); err == nil || !strings.Contains(err.Error(), "out of range") {
			t.Errorf("%+v: %v", p, err)
		}
		if _, err := os.Stat(fresh); err == nil {
			t.Fatalf("%+v: a key file was written", p)
		}
	}
	if _, _, err := Create(filepath.Join(t.TempDir(), "missing", FileName), []byte(stepPass), cheap); err == nil {
		t.Error("Create in a folder that does not exist must fail")
	}
}

func TestKeyFileThatIsNotJSONOrNotThere(t *testing.T) {
	p := filepath.Join(t.TempDir(), FileName)
	if _, err := ID(p); !errors.Is(err, ErrNoKeyFile) || !strings.Contains(err.Error(), p) {
		t.Errorf("missing file: %v", err)
	}
	if _, _, err := Unwrap(p, []byte(stepPass)); !errors.Is(err, ErrNoKeyFile) {
		t.Errorf("Unwrap of a missing file: %v", err)
	}
	if err := os.WriteFile(p, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ID(p); err == nil || errors.Is(err, ErrNoKeyFile) || !strings.Contains(err.Error(), p) {
		t.Errorf("not JSON: %v", err)
	}
	// A folder where the file should be is an error of its own.
	dir := filepath.Join(t.TempDir(), FileName)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := ID(dir); err == nil || errors.Is(err, ErrNoKeyFile) {
		t.Errorf("a folder: %v", err)
	}
}

func TestCacheRefusesBadIdsKeysAndFiles(t *testing.T) {
	dir := givenKeyDir(t)
	key := bytes.Repeat([]byte{1}, Size)
	// An id is 16 hex digits: anything else could name a file elsewhere.
	for _, id := range []string{"", "short", "0123456789ABCDEF", "../0123456789abcde", "0123456789abcdef0"} {
		if err := Store(id, key); err == nil || !strings.Contains(err.Error(), "invalid key id") {
			t.Errorf("Store(%q): %v", id, err)
		}
		if _, err := Load(id); err == nil || !strings.Contains(err.Error(), "invalid key id") {
			t.Errorf("Load(%q): %v", id, err)
		}
		if ok, err := Forget(id); ok || err == nil {
			t.Errorf("Forget(%q): %v %v", id, ok, err)
		}
	}
	if _, err := os.Stat(dir); err == nil {
		t.Error("a refused Store created the key folder")
	}
	const id = "0123456789abcdef"
	for _, k := range [][]byte{nil, key[:Size-1], append(key, 1)} {
		if err := Store(id, k); err == nil || !strings.Contains(err.Error(), "invalid key length") {
			t.Errorf("Store of %d bytes: %v", len(k), err)
		}
	}
	if _, err := Load(id); !errors.Is(err, ErrLocked) {
		t.Errorf("Load without a cached key: %v", err)
	}
	if ok, err := Forget(id); ok || err != nil {
		t.Errorf("Forget without a cached key: %v %v", ok, err)
	}

	// A cached file that is not a key is reported, not used.
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, content := range []string{"not hex\n", "00ff\n", ""} {
		if err := os.WriteFile(filepath.Join(dir, id+".key"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if k, err := Load(id); k != nil || err == nil || !strings.Contains(err.Error(), "malformed") || errors.Is(err, ErrLocked) {
			t.Errorf("cached %q: %v", content, err)
		}
	}
	// Storing replaces it, leaves no temp file behind, and Forget removes it.
	if err := Store(id, key); err != nil {
		t.Fatal(err)
	}
	if got, err := Load(id); err != nil || !bytes.Equal(got, key) {
		t.Errorf("Load after Store: %v", err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != id+".key" {
		t.Errorf("key folder holds %v", entries)
	}
	if ok, err := Forget(id); !ok || err != nil {
		t.Errorf("Forget: %v %v", ok, err)
	}
	if _, err := Load(id); !errors.Is(err, ErrLocked) {
		t.Errorf("Load after Forget: %v", err)
	}
}

func TestStoreReportsAKeyFolderItCannotCreate(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SESSION_INDEX_KEY_DIR", filepath.Join(blocker, "keys"))
	if err := Store("0123456789abcdef", bytes.Repeat([]byte{1}, Size)); err == nil {
		t.Error("a key folder below a file must be an error")
	}
}

func TestForArchiveStates(t *testing.T) {
	givenKeyDir(t)
	dir := t.TempDir()
	db := filepath.Join(dir, "archive.db")
	if key, id, err := ForArchive(db); !errors.Is(err, ErrNoKeyFile) || key != nil || id != "" {
		t.Errorf("no key file: %q %v", id, err)
	}
	id, key, err := Create(Path(db), []byte(stepPass), cheap)
	if err != nil {
		t.Fatal(err)
	}
	// Locked: the id comes back so the caller can say which key is missing.
	if got, gotID, err := ForArchive(db); !errors.Is(err, ErrLocked) || got != nil || gotID != id {
		t.Errorf("locked: %q %v", gotID, err)
	}
	if err := Store(id, key); err != nil {
		t.Fatal(err)
	}
	if got, gotID, err := ForArchive(db); err != nil || gotID != id || !bytes.Equal(got, key) {
		t.Errorf("unlocked: %q %v", gotID, err)
	}
}

// The cost settings a key file may carry, exactly on each bound and one
// outside it: 1 to 16 passes, 8 KiB to 1 GiB of memory, 1 to 16 threads.
// Reading the id checks the settings without deriving a key, so the large
// values cost nothing here.
func TestKeyFileCostBounds(t *testing.T) {
	for _, tc := range []struct {
		field string
		value int
		ok    bool
	}{
		{"time", 1, true}, {"time", 16, true}, {"time", 0, false}, {"time", 17, false},
		{"memory_kib", 8, true}, {"memory_kib", 1 << 20, true}, {"memory_kib", 7, false}, {"memory_kib", 1<<20 + 1, false},
		{"threads", 1, true}, {"threads", 16, true}, {"threads", 0, false}, {"threads", 17, false},
	} {
		path, id, _ := givenKeyFile(t)
		givenEditedKeyFile(t, path, func(m map[string]any) { m[tc.field] = tc.value })
		got, err := ID(path)
		if tc.ok && (err != nil || got != id) {
			t.Errorf("%s=%d: %q, %v; want the id", tc.field, tc.value, got, err)
		}
		if !tc.ok && (err == nil || !strings.Contains(err.Error(), "cost settings out of range")) {
			t.Errorf("%s=%d: %v; want it refused", tc.field, tc.value, err)
		}
	}
}
