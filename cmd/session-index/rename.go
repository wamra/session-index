package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/wamra/session-index/internal/paths"
	"github.com/wamra/session-index/internal/store"
)

// renameDatabase moves a database that still has an old default name to
// sessions.db when nobody else has it open, and returns the path to open. It
// never fails: what cannot be done now is tried again by a later open. A path
// set by SESSION_INDEX_DB is left alone.
func renameDatabase(p string, notes io.Writer) string {
	if envOr("SESSION_INDEX_DB", "") != "" {
		return p
	}
	if moved := store.RenameToSessions(p); moved != p {
		if notes != nil {
			fmt.Fprintf(notes, "session-index: renamed the database to %s (%s stays as a link for older versions)\n", moved, filepath.Base(p))
		}
		p = moved
	}
	repinConfig(notes)
	return p
}

// repinConfig rewrites a paths.db of config.json that names a link left by the
// rename, keeping the previous file as a .bak.
func repinConfig(notes io.Writer) {
	cp := configPath()
	raw, err := os.ReadFile(cp)
	if err != nil {
		return
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return
	}
	sec, _ := doc["paths"].(map[string]any)
	pin, _ := sec["db"].(string)
	full := pin
	if strings.HasPrefix(pin, "~/") {
		full = filepath.Join(homeDir(), pin[2:])
	}
	if pin == "" || paths.Canonical(full) == full {
		return
	}
	sec["db"] = strings.TrimSuffix(pin, filepath.Base(full)) + paths.ArchiveName
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return
	}
	mode := os.FileMode(0o600)
	if fi, err := os.Stat(cp); err == nil {
		mode = fi.Mode().Perm()
	}
	bak := cp + ".bak"
	if _, err := os.Lstat(bak); err == nil {
		bak = cp + ".bak-" + time.Now().UTC().Format("20060102-150405")
	}
	if os.WriteFile(bak, raw, mode) != nil || writeFileAtomic(cp, append(b, '\n'), mode) != nil {
		return
	}
	if notes != nil {
		fmt.Fprintf(notes, "session-index: config.json paths.db now names %s; the previous file is %s\n", paths.ArchiveName, bak)
	}
}
