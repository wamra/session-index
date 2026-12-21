package ingest

import (
	"encoding/json"
	"path"
	"regexp"
	"strings"
)

// Classes of a tool call, for the tool_calls table. A call has exactly one.
const (
	ClassIndex = "index" // a tool or a command of session-index, code-index or specs-index
	ClassGrep  = "grep"  // a text search: the Grep tool, grep, rg, ag
	ClassRead  = "read"  // reading a file: the Read tool, cat, sed, head, tail, less
	ClassFind  = "find"  // listing files: the Glob tool, find, ls, fd
	ClassOther = "other"
)

// classOrder is the order the classes win in when a Bash command holds
// several: `cat a | grep b` is a grep.
var classOrder = []string{ClassIndex, ClassGrep, ClassRead, ClassFind}

var shellWordClass = map[string]string{
	"session-index": ClassIndex, "code-index": ClassIndex, "specs-index": ClassIndex,
	"grep": ClassGrep, "rg": ClassGrep, "ag": ClassGrep,
	"cat": ClassRead, "sed": ClassRead, "head": ClassRead, "tail": ClassRead, "less": ClassRead,
	"find": ClassFind, "ls": ClassFind, "fd": ClassFind,
}

// segmentSplit cuts a shell command where one command ends and the next one
// starts. Quotes are not understood: a separator inside a quoted string also
// cuts, which at worst reads one word of the string as a command.
var segmentSplit = regexp.MustCompile(`&&|\|\||;|\|`)

var envAssign = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// indexServer matches the server part of an MCP tool name of the three
// indexes, as the plugin registers it (mcp__code-index__search) and as the
// host names a plugin's server (mcp__plugin_code-index_code-index__search).
var indexServer = regexp.MustCompile(`^mcp__(plugin_)?((session|code|specs)-index)(_(session|code|specs)-index)?__`)

// ToolClass says which class a tool call belongs to, from its name and the
// JSON of its input. Bash commands are split on &&, ||, ; and |; the first word
// of each segment counts (leading env assignments skipped, a segment starting
// with cd ignored, a path reduced to its last element); the class that comes
// first in classOrder among the segments wins.
func ToolClass(name string, input []byte) string {
	switch name {
	case "Grep":
		return ClassGrep
	case "Read":
		return ClassRead
	case "Glob":
		return ClassFind
	case "Bash":
		return bashClass(input)
	}
	if indexServer.MatchString(name) {
		return ClassIndex
	}
	return ClassOther
}

func bashClass(input []byte) string {
	var in struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(input, &in) != nil {
		return ClassOther
	}
	found := map[string]bool{}
	for _, seg := range segmentSplit.Split(in.Command, -1) {
		words := strings.Fields(seg)
		for len(words) > 0 && envAssign.MatchString(words[0]) {
			words = words[1:]
		}
		if len(words) == 0 || words[0] == "cd" {
			continue
		}
		if c, ok := shellWordClass[path.Base(strings.Trim(words[0], `"'`))]; ok {
			found[c] = true
		}
	}
	for _, c := range classOrder {
		if found[c] {
			return c
		}
	}
	return ClassOther
}
