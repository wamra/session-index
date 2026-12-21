package ingest

import "testing"

func TestToolClass(t *testing.T) {
	cases := []struct {
		name, input, want string
	}{
		{"Grep", `{"pattern":"x"}`, ClassGrep},
		{"Read", `{"file_path":"/a"}`, ClassRead},
		{"Glob", `{"pattern":"**/*.go"}`, ClassFind},
		{"Edit", `{"file_path":"/a"}`, ClassOther},
		{"Bash", `{"command":"cd x && rg foo | head"}`, ClassGrep},
		{"Bash", `{"command":"FOO=1 /usr/bin/grep x"}`, ClassGrep},
		{"Bash", `{"command":"cat a | grep b"}`, ClassGrep},
		{"Bash", `{"command":"cat a | head -3"}`, ClassRead},
		{"Bash", `{"command":"sed -n 1,5p f"}`, ClassRead},
		{"Bash", `{"command":"ls -la; find . -name x"}`, ClassFind},
		{"Bash", `{"command":"cd /tmp && fd x"}`, ClassFind},
		{"Bash", `{"command":"session-index search x"}`, ClassIndex},
		{"Bash", `{"command":"cd r && /opt/bin/code-index callers Foo | head"}`, ClassIndex},
		{"Bash", `{"command":"specs-index trace BRD-1 || true"}`, ClassIndex},
		{"Bash", `{"command":"echo hi && go test ./..."}`, ClassOther},
		{"Bash", `{"command":"cd x"}`, ClassOther},
		{"Bash", `{"command":""}`, ClassOther},
		{"Bash", `not json`, ClassOther},
		{"mcp__code-index__search", `{}`, ClassIndex},
		{"mcp__plugin_code-index_code-index__search", `{}`, ClassIndex},
		{"mcp__session-index__show", `{}`, ClassIndex},
		{"mcp__specs-index__coverage", `{}`, ClassIndex},
		{"mcp__other-server__search", `{}`, ClassOther},
	}
	for _, c := range cases {
		if got := ToolClass(c.name, []byte(c.input)); got != c.want {
			t.Errorf("%s %s: got %q, want %q", c.name, c.input, got, c.want)
		}
	}
}
