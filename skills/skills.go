// Package skills embeds the Claude Code skill files installed by
// `session-index install-hooks --skill`.
package skills

import (
	"embed"
	"io/fs"
	"sort"
)

//go:embed */SKILL.md
var files embed.FS

// All returns every embedded skill: name -> SKILL.md content.
func All() map[string][]byte {
	out := map[string][]byte{}
	entries, _ := fs.ReadDir(files, ".")
	for _, e := range entries {
		if b, err := files.ReadFile(e.Name() + "/SKILL.md"); err == nil {
			out[e.Name()] = b
		}
	}
	return out
}

// Names lists the embedded skills in order.
func Names() []string {
	var names []string
	for n := range All() {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}
